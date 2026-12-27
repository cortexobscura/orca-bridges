package mailbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
)

const (
	chatA = "00000000-0000-4000-8000-00000000000a"
	chatB = "00000000-0000-4000-8000-00000000000b"
)

var errFault = errors.New("a fault")

// fake is an Orca with one good terminal.
type fake struct {
	good   string
	create error
	chats  []orca.Chat
	calls  []string

	mail  map[string]error
	turns map[string]map[string]orca.Turn
	hang  string
}

func (f *fake) CheckTerminal(_ context.Context, terminal string) error {
	f.calls = append(f.calls, "check "+terminal)
	if terminal != f.good {
		return orca.ErrClosed
	}
	return nil
}

func (f *fake) CreateTerminal(_ context.Context, workspace, title string) (string, error) {
	f.calls = append(f.calls, "create "+workspace+" "+title)
	return "made", f.create
}

func (f *fake) Chats(_ context.Context, bot string) ([]orca.Chat, error) {
	f.calls = append(f.calls, "chats "+bot)
	return f.chats, nil
}

func (f *fake) All(_ context.Context, terminal string) ([]orca.Message, error) {
	f.calls = append(f.calls, "all "+terminal)
	return []orca.Message{{ID: "mail of " + terminal}}, f.mail[terminal]
}

func (f *fake) Turns(ctx context.Context, chat string, questions ...string) (map[string]orca.Turn, error) {
	f.calls = append(f.calls, fmt.Sprint("turns ", chat, questions))
	if chat == f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.turns[chat], nil
}

func TestFindMailbox(t *testing.T) {
	t.Parallel()
	ok := func(context.Context) error { return nil }
	bad := func(context.Context) error { return errFault }
	for name, c := range map[string]struct {
		target Target
		create error
		want   Place
		err    error
		calls  []string
	}{
		"good":            {target: Target{Mailbox: "good", MayMake: true, Instead: bad}, want: Place{Mailbox: "good"}, calls: []string{"check good", "chats bot"}},
		"none":            {target: Target{}, err: orca.ErrClosed},
		"gone":            {target: Target{Mailbox: "old"}, want: Place{Mailbox: "old"}, err: orca.ErrClosed, calls: []string{"check old"}},
		"gone, last try":  {target: Target{Mailbox: "old", MakeErr: errFault}, want: Place{Mailbox: "old"}, err: errFault, calls: []string{"check old"}},
		"makes one":       {target: Target{Mailbox: "old", MayMake: true, MakeErr: errFault}, want: Place{Mailbox: "made", Tried: true}, calls: []string{"check old", "create space title", "chats bot"}},
		"makes the first": {target: Target{MayMake: true}, want: Place{Mailbox: "made", Tried: true}, calls: []string{"create space title", "chats bot"}},
		"cannot make one": {target: Target{Mailbox: "old", MayMake: true}, create: errFault, want: Place{Mailbox: "old", Tried: true, MakeErr: errFault}, err: errFault, calls: []string{"check old", "create space title"}},
		"instead":         {target: Target{Mailbox: "old", MayMake: true, Instead: ok}, want: Place{Mailbox: "old", Skipped: true}, calls: []string{"check old", "chats bot"}},
		"instead, fault":  {target: Target{Mailbox: "old", MayMake: true, Instead: bad}, want: Place{Mailbox: "old"}, err: errFault, calls: []string{"check old"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &fake{good: "good", create: c.create}
			c.target.Bot, c.target.Chat, c.target.Workspace, c.target.Title = "bot", orca.NewChat, "space", "title"
			if c.err == nil {
				c.want.Chat = orca.NewChat
			}
			got, err := c.target.Find(t.Context(), f)
			if got != c.want || !errors.Is(err, c.err) || !slices.Equal(f.calls, c.calls) {
				t.Errorf("got %+v, %v after %q", got, err, f.calls)
			}
		})
	}
}

func TestFindChat(t *testing.T) {
	t.Parallel()
	open := []orca.Chat{{ID: chatA}}
	for name, c := range map[string]struct {
		chat, lastBot, lastChat, want string
		fails                         bool
	}{
		"first":              {chat: orca.NewChat, want: orca.NewChat},
		"again":              {chat: orca.NewChat, lastBot: "bot", lastChat: chatA, want: chatA},
		"closed":             {chat: orca.NewChat, lastBot: "bot", lastChat: chatB, want: orca.NewChat},
		"another bot":        {chat: orca.NewChat, lastBot: "other", lastChat: chatA, want: orca.NewChat},
		"configured":         {chat: chatA, want: chatA},
		"configured, closed": {chat: chatB, lastBot: "bot", lastChat: chatA, want: chatB, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := Target{Mailbox: "good", Bot: "bot", Chat: c.chat, LastBot: c.lastBot, LastChat: c.lastChat}.Find(t.Context(), &fake{good: "good", chats: open})
			if got.Chat != c.want || (err != nil) != c.fails {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

// One fault and one read that hangs do not hide the other results.
func TestReadLost(t *testing.T) {
	t.Parallel()
	f := &fake{
		mail:  map[string]error{"one": errFault, "two": orca.ErrClosed},
		turns: map[string]map[string]orca.Turn{chatB: {"3": {Done: true, Text: "text"}}},
		hang:  chatA,
	}
	mail, turns, err := ReadLost(t.Context(), f, 20*time.Millisecond, []string{"one", "two"}, []Asked{{"1", chatA}, {"3", chatB}, {"2", chatA}})
	if len(mail) != 2 || !errors.Is(err, context.DeadlineExceeded) || !maps.Equal(turns, f.turns[chatB]) {
		t.Errorf("got %+v, %+v, %v", mail, turns, err)
	}
	want := []string{"all one", "all two", "turns " + chatA + "[1 2]", "turns " + chatB + "[3]"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("the calls are %q", f.calls)
	}
	if _, _, err = ReadLost(t.Context(), f, time.Second, []string{"two"}, nil); err != nil {
		t.Errorf("a mailbox that is gone is an error: %v", err)
	}
}

func TestLook(t *testing.T) {
	t.Parallel()
	const pause = 5 * time.Second
	backoff := func(fails int) time.Duration { return time.Duration(fails+1) * time.Second }
	now := time.Unix(1000, 0)
	var l Look
	step := func(turn orca.Turn, err error, ended bool, retry time.Duration) {
		t.Helper()
		if !l.Begin(now) {
			t.Fatal("no look at its time")
		}
		if l.Begin(now.Add(time.Hour)) {
			t.Fatal("two looks at the same time")
		}
		gotEnded, gotRetry := l.End(turn, err, now, pause, backoff)
		if gotEnded != ended || gotRetry != retry {
			t.Fatalf("got %v, %v", gotEnded, gotRetry)
		}
		wait := pause
		if err != nil {
			wait = retry
		}
		if l.Begin(now.Add(wait - 1)) {
			t.Fatal("a look before its time")
		}
		now = now.Add(wait)
	}
	idle, working := orca.Turn{}, orca.Turn{Working: true}
	step(idle, nil, false, 0)
	step(working, nil, false, 0)
	step(idle, nil, false, 0)
	step(idle, errFault, false, time.Second)
	step(idle, errFault, false, 2*time.Second)
	step(idle, nil, false, 0) // an error is no proof of an end
	step(idle, nil, true, 0)
	step(idle, errFault, false, time.Second) // the count began again
}

func TestUnread(t *testing.T) {
	t.Parallel()
	u, now := Unread{}, time.Unix(1000, 0)
	look := func(after time.Duration, want bool) {
		t.Helper()
		if got := u.Stays("a", now.Add(after), time.Minute); got != want {
			t.Fatalf("after %v: %v", after, got)
		}
	}
	look(0, false)
	look(time.Minute-1, false)
	u.Keep([]string{"a", "b"})
	look(time.Minute, true)
	look(time.Hour, false) // it was forgotten
	u.Keep([]string{"b"})
	look(3*time.Hour, false)
}

func TestAnswered(t *testing.T) {
	t.Parallel()
	mail := func(id, question, chat string) orca.Message {
		return orca.Message{ID: id, ThreadID: question, From: "orca_session_id:" + chat, Payload: `{"requestId":"` + question + `","botAnswer":{}}`}
	}
	if !orca.AnswerFor(mail("m", "q", chatA), "q", chatA) {
		t.Fatal("the mail of this test is no answer")
	}
	var a Answered[int]
	check := func(m orca.Message, message int, repeated, warn bool) {
		t.Helper()
		if gotMessage, gotRepeated, gotWarn := a.Repeated(m); gotMessage != message || gotRepeated != repeated || gotWarn != warn {
			t.Errorf("%s: got %v, %v, %v", m.ID, gotMessage, gotRepeated, gotWarn)
		}
	}
	a.Add(7, "m1", Asked{"q2", chatB}, Asked{"q1", chatA})
	check(mail("m1", "q1", chatA), 7, true, false) // the answer itself, read again
	check(mail("m2", "q1", chatB), 0, false, false)
	check(mail("m2", "q1", chatA), 7, true, true)
	check(mail("m3", "q2", chatB), 7, true, false) // one warning for each question
	for i := range maxAnswered - 1 {
		a.Add(100+i, "")
	}
	check(mail("m2", "q1", chatA), 7, true, false)
	a.Add(1, "")
	check(mail("m2", "q1", chatA), 0, false, false)
}
