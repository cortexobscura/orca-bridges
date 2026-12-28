package delta

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
	"github.com/cortexobscura/orca-bridges/peer/internal/engine/transporttest"
	"github.com/cortexobscura/orca-bridges/peer/internal/fakecore"
)

func rpc(format string, args ...any) error {
	return fmt.Errorf("get_message: %w", &deltachat.RPCError{Code: -1, Message: fmt.Sprintf(format, args...)})
}

// four makes a group of four accounts and a guest, and the group as account a sees it.
type four struct {
	*Group
	a, b, p, q, guest *fakecore.Account
	ca, cb, cp        *fakecore.Conn
	chat              uint32 // of p
	may               error
}

func newFour(t *testing.T) *four {
	t.Helper()
	f, ctx, net := &four{}, t.Context(), fakecore.New()
	f.a, f.ca = net.Person("a")
	f.b, f.cb = net.Person("b")
	f.p, f.cp = net.Person("p")
	f.q, _ = net.Person("q")
	f.guest, _ = net.Person("guest")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(f.ca.SetConfig(ctx, 1, "bot", "1"))
	var err error
	f.chat, err = f.cp.CreateGroup(ctx, 1, "x")
	check(err)
	_, err = f.cp.Send(ctx, 1, f.chat, "hello", 0)
	check(err)
	for _, one := range []*fakecore.Account{f.a, f.b, f.q} {
		check(f.cp.AddMember(ctx, 1, f.chat, f.p.Contact(one)))
	}
	f.Group, err = Open(ctx, f.ca, 1, f.a.Group(), f.a.Key, func() error { return f.may })
	check(err)
	return f
}

// TestContract: the group does what the engine needs, with the tests of the false network
// of the engine.
func TestContract(t *testing.T) {
	transporttest.Run(t, func(t *testing.T) transporttest.Group {
		f := newFour(t)
		ctx := t.Context()
		check := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		bad := map[uint32]bool{}
		f.a.Fail = func(method string, id uint32) error {
			if method == "Message" && bad[id] {
				return rpc("Failed to load message Msg#%d for account 1: Integer 99 out of range", id)
			}
			return nil
		}
		return transporttest.Group{
			Transport: f, Self: f.a.Key, Peer: f.b.Key, Guest: f.guest.Key,
			Write: func(key, text string, note bool) {
				t.Helper()
				if key != f.b.Key {
					t.Fatal("only b writes")
				}
				_, err := f.cb.Send(ctx, 1, f.b.Group(), text, 0)
				check(err)
				ids, err := f.Messages(ctx, 0)
				check(err)
				f.a.Change(uint32(slices.Max(ids)), func(m *deltachat.Message) { m.IsInfo = note })
			},
			Visit: func(in, note bool) {
				t.Helper()
				if in {
					check(f.cp.AddMember(ctx, 1, f.chat, f.p.Contact(f.guest)))
				} else {
					check(f.cp.RemoveMember(ctx, 1, f.chat, f.p.Contact(f.guest)))
				}
				if !note {
					f.cp.Unsay(f.chat)
				}
			},
			Delete: func(id uint64) { check(f.ca.Delete(ctx, 1, uint32(id))) },
			Spoil:  func(id uint64) { bad[uint32(id)] = true },
			End:    f.ca.Kill,
		}
	})
}

func TestOnlyABot(t *testing.T) {
	f := newFour(t)
	for _, value := range []string{"", "0"} {
		if err := f.ca.SetConfig(t.Context(), 1, "bot", value); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(t.Context(), f.ca, 1, f.a.Group(), f.a.Key, nil); !errors.Is(err, ErrNoBot) {
			t.Errorf("bot is %q: %v", value, err)
		}
	}
	f.a.Fail = func(string, uint32) error { return rpc("no SQL connection") }
	if _, err := Open(t.Context(), f.ca, 1, f.a.Group(), f.a.Key, nil); err == nil {
		t.Error("the setting was not read")
	}
}

// TestErrors: what each error of core means, by its text, by a new list of the messages,
// and by how often it comes.
func TestErrors(t *testing.T) {
	const none = "Message Msg#%d does not exist for account 1"
	noDatabase := rpc("no SQL connection")
	died, late := errors.New("core ended: signal: killed"), context.DeadlineExceeded
	for name, c := range map[string]struct {
		fail    func(call int, id uint32) error // of Message
		list    error                           // of MessageIDs
		deleted bool
		want    error // nil is a message, and errOther a broken connection
	}{
		"deleted":                            {nil, nil, true, engine.ErrGone},
		"says gone, but is in the list":      {func(_ int, id uint32) error { return rpc(none, id) }, nil, false, engine.ErrUnreadable},
		"says another one is gone":           {func(_ int, id uint32) error { return rpc(none, id+1) }, nil, true, engine.ErrUnreadable},
		"gone for another account":           {func(_ int, id uint32) error { return rpc("Message Msg#%d does not exist for account 2", id) }, nil, true, engine.ErrUnreadable},
		"deleted, and the list fails":        {nil, noDatabase, true, errOther},
		"never loads":                        {func(int, uint32) error { return rpc("Integer 99 out of range") }, nil, false, engine.ErrUnreadable},
		"never loads, and the list fails":    {func(int, uint32) error { return noDatabase }, noDatabase, false, errOther},
		"an answer that cannot be read":      {func(int, uint32) error { return deltachat.ErrAnswer }, nil, false, engine.ErrUnreadable},
		"fails two times":                    {func(call int, _ uint32) error { return errAt(call < 3, noDatabase) }, nil, false, nil},
		"core ended":                         {func(int, uint32) error { return died }, nil, false, errOther},
		"no answer in time":                  {func(int, uint32) error { return late }, nil, false, errOther},
		"core ends after the first error":    {func(call int, _ uint32) error { return map[bool]error{true: noDatabase, false: died}[call == 1] }, nil, false, errOther},
		"no answer in time for the list":     {func(int, uint32) error { return noDatabase }, late, false, errOther},
		"an error of the call, not of a row": {func(int, uint32) error { return &deltachat.RPCError{Code: -32601, Message: "x"} }, nil, false, errOther},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFour(t)
				if _, err := f.cb.Send(t.Context(), 1, f.b.Group(), "text", 0); err != nil {
					t.Fatal(err)
				}
				ids, err := f.Messages(t.Context(), 0)
				if err != nil {
					t.Fatal(err)
				}
				id := slices.Max(ids)
				if c.deleted {
					if err := f.ca.Delete(t.Context(), 1, uint32(id)); err != nil {
						t.Fatal(err)
					}
				}
				calls := 0
				f.a.Fail = func(method string, id uint32) error {
					switch method {
					case "Message":
						if calls++; c.fail != nil {
							return c.fail(calls, id)
						}
					case "MessageIDs":
						return c.list
					}
					return nil
				}
				m, err := f.Message(t.Context(), id)
				switch {
				case c.want == nil:
					if err != nil || m.Text != "text" {
						t.Errorf("%+v, %v", m, err)
					}
				case c.want == errOther:
					if err == nil || errors.Is(err, engine.ErrGone) || errors.Is(err, engine.ErrUnreadable) {
						t.Errorf("not a broken connection: %v", err)
					}
				case !errors.Is(err, c.want):
					t.Errorf("%v and not %v", err, c.want)
				}
				want := tries
				if c.fail != nil && errors.Is(c.fail(1, uint32(id)), deltachat.ErrAnswer) {
					want = 1 // it is the same each time
				}
				if errors.Is(err, engine.ErrUnreadable) && calls != want {
					t.Errorf("unreadable after %d tries", calls)
				}
			})
		})
	}
}

var errOther = errors.New("another error")

func errAt(yes bool, err error) error {
	if yes {
		return err
	}
	return nil
}

// TestNoGroup: an empty list of messages is a quiet chat only when it has members.
func TestNoGroup(t *testing.T) {
	f := newFour(t)
	ids, err := f.Messages(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := f.ca.Delete(t.Context(), 1, uint32(id)); err != nil {
			t.Fatal(err)
		}
	}
	if left, err := f.Messages(t.Context(), 0); err != nil || len(left) != 0 {
		t.Errorf("a quiet chat: %d, %v", left, err)
	}
	f.Group.chat = 999
	if _, err := f.Messages(t.Context(), 0); !errors.Is(err, ErrNoGroup) {
		t.Errorf("an unknown chat: %v", err)
	}
	if _, err := f.Message(t.Context(), ids[0]); !errors.Is(err, ErrNoGroup) {
		t.Errorf("a message of an unknown chat: %v", err)
	}
	if members, err := f.Members(t.Context()); err != nil || len(members) != 0 {
		t.Errorf("the members of an unknown chat: %q, %v", members, err)
	}
}

// TestKeys: a member whose key cannot be read is "", a failed call is an error, and an
// account with another key is not the paired one.
func TestKeys(t *testing.T) {
	f := newFour(t)
	b := f.a.Contact(f.b)
	f.a.Fail = func(method string, id uint32) error {
		return errAt(method == "Fingerprints" && id == b, fmt.Errorf("x: %w", deltachat.ErrAnswer))
	}
	if four, err := f.Members(t.Context()); err != nil || len(four) != 4 || !slices.Contains(four, "") {
		t.Errorf("%q, %v", four, err)
	}
	f.a.Fail = func(method string, _ uint32) error { return errAt(method == "Fingerprints", rpc("no SQL connection")) }
	if four, err := f.Members(t.Context()); err == nil {
		t.Errorf("a failed call gives %q", four)
	}
	f.a.Fail = nil
	f.self = f.guest.Key
	if four, err := f.Members(t.Context()); !errors.Is(err, ErrNotSelf) {
		t.Errorf("with another own key: %q, %v", four, err)
	}
}

// TestFields: what core says about a message, in the words of the engine.
func TestFields(t *testing.T) {
	f := newFour(t)
	own, err := f.Send(t.Context(), "own")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.cb.Send(t.Context(), 1, f.b.Group(), "theirs", 0); err != nil {
		t.Fatal(err)
	}
	theirs := own + 2
	for name, c := range map[string]struct {
		id     uint64
		change func(*deltachat.Message)
		want   func(*engine.Message)
	}{
		"waits":          {own, func(m *deltachat.Message) { m.State = deltachat.StatePending }, func(m *engine.Message) { m.Out = engine.Waiting }},
		"failed":         {own, func(m *deltachat.Message) { m.State = deltachat.StateFailed }, func(m *engine.Message) { m.Out = engine.Failed }},
		"delivered":      {own, func(m *deltachat.Message) { m.State = deltachat.StateDelivered }, func(m *engine.Message) { m.Out = engine.Delivered }},
		"read":           {own, func(m *deltachat.Message) { m.State = 28 }, func(m *engine.Message) { m.Out = engine.Delivered }},
		"own, not whole": {own, func(m *deltachat.Message) { m.DownloadState = "Available"; m.State = 26 }, func(m *engine.Message) { m.Out = engine.Delivered }},
		"edited":         {theirs, func(m *deltachat.Message) { m.IsEdited = true }, func(m *engine.Message) { m.Altered = true }},
		"forwarded":      {theirs, func(m *deltachat.Message) { m.IsForwarded = true }, func(m *engine.Message) { m.Altered = true }},
		"a note":         {theirs, func(m *deltachat.Message) { m.IsInfo = true }, func(m *engine.Message) { m.Change = true }},
		"a note of core": {theirs, func(m *deltachat.Message) { m.FromID, m.IsInfo = deltachat.InfoID, true }, func(m *engine.Message) { m.Key, m.Change = "", true }},
		"not whole":      {theirs, func(m *deltachat.Message) { m.DownloadState = "Available" }, func(m *engine.Message) { m.Ready = false }},
		"not decrypted":  {theirs, func(m *deltachat.Message) { m.DownloadState = "Undecipherable" }, func(m *engine.Message) { m.Ready = false }},
	} {
		var before deltachat.Message
		f.a.Change(uint32(c.id), func(m *deltachat.Message) { before = *m; c.change(m) })
		want := engine.Message{Key: f.a.Key, Text: "own", Ready: true}
		if c.id == theirs {
			want.Key, want.Text = f.b.Key, "theirs"
		}
		c.want(&want)
		if got, err := f.Message(t.Context(), c.id); err != nil || got != want {
			t.Errorf("%s: %+v and not %+v, %v", name, got, want, err)
		}
		f.a.Change(uint32(c.id), func(m *deltachat.Message) { *m = before })
	}
	// Only core itself writes such notes, and all of them are notes.
	for _, from := range []uint32{0, deltachat.InfoID, 5, 9, 99} {
		f.a.Change(uint32(theirs), func(m *deltachat.Message) { m.FromID, m.IsInfo = from, from != deltachat.InfoID })
		if got, err := f.Message(t.Context(), theirs); !errors.Is(err, engine.ErrUnreadable) {
			t.Errorf("a message of the unknown sender %d: %+v, %v", from, got, err)
		}
	}
	if _, err := f.Message(t.Context(), 1<<32+own); !errors.Is(err, engine.ErrGone) {
		t.Errorf("an id that core cannot have: %v", err)
	}
}

// TestMay: nothing goes out against the last word of the program.
func TestMay(t *testing.T) {
	f := newFour(t)
	id, err := f.Send(t.Context(), "one")
	if err != nil {
		t.Fatal(err)
	}
	f.may = errOther
	_, sendErr := f.Send(t.Context(), "two")
	if resendErr := f.Resend(t.Context(), id); sendErr != errOther || resendErr != errOther {
		t.Errorf("%v, %v", sendErr, resendErr)
	}
	if got := strings.Join(f.b.Texts(f.a), " "); got != "one" {
		t.Errorf("b has %q", got)
	}
}
