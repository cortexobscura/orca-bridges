package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
)

// database is what a fake core keeps when its process ends.
type database struct {
	accounts   []uint32
	configured bool
	config     []string // the order of the settings, with the transport
	invites    int      // the links that work now
	key        string
	contacts   []uint32   // the ones that the database has
	mu         sync.Mutex // for messages
	messages   map[uint32]deltachat.Message
	world      // see fake_test.go
}

// fakeCore has the 1:1 chat of a contact at its id plus 100.
type fakeCore struct {
	Core // a call that the fake does not have is a nil pointer
	t    *testing.T
	db   *database
	// afterLink runs when the invite link was made.
	afterLink func(f *fakeCore)
	events    chan deltachat.Event
	fail      map[string]error // by method, one time
	online    bool
	stopped   bool
	done      chan struct{}
}

const link = "https://i.example.org/#FINGERPRINT0123456789&i=INVITENUMBER12&s=AUTHTOKEN1234"

func (f *fakeCore) err(method string) error {
	err := f.fail[method]
	delete(f.fail, method)
	return err
}

func (f *fakeCore) AccountIDs(context.Context) ([]uint32, error) { return f.db.accounts, nil }

func (f *fakeCore) AddAccount(context.Context) (uint32, error) {
	f.db.accounts = append(f.db.accounts, uint32(len(f.db.accounts)+1))
	return f.db.accounts[len(f.db.accounts)-1], f.err("AddAccount")
}

func (f *fakeCore) IsConfigured(context.Context, uint32) (bool, error) { return f.db.configured, nil }

func (f *fakeCore) SetConfig(_ context.Context, _ uint32, key, value string) error {
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	f.db.config = append(f.db.config, key+"="+value)
	if err := f.err("SetConfig"); err != nil {
		return err
	}
	if f.db.values == nil {
		f.db.values = map[string]string{}
	}
	if f.db.values[key] = value; key == "selfavatar" {
		f.db.values[key] = "/blobs/copy-of-" + filepath.Base(value)
	}
	return nil
}

func (f *fakeCore) AddTransport(_ context.Context, _ uint32, link string) error {
	if err := f.err("AddTransport"); err != nil {
		return err
	}
	f.db.config = append(f.db.config, link)
	f.db.configured = true
	return nil
}

func (f *fakeCore) StartIO(context.Context, uint32) error {
	if f.db.invites != 0 {
		f.t.Error("the bot went online with an open invite from before")
	}
	f.online = true
	if err := f.err("StartIO"); err != nil {
		return nil // there is no network, and core says nothing about it
	}
	f.events <- deltachat.Event{Kind: deltachat.ImapInboxIdle}
	return nil
}

func (f *fakeCore) Events(ctx context.Context, _ uint32) ([]deltachat.Event, error) {
	select {
	case e := <-f.events:
		return []deltachat.Event{e}, nil
	case <-f.done:
		return nil, errDead
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f *fakeCore) Message(ctx context.Context, _, id uint32) (deltachat.Message, error) {
	if err := f.enter(ctx, "Message"); err != nil {
		return deltachat.Message{}, err
	}
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	if err := f.db.broken[id]; err != nil {
		return deltachat.Message{}, err
	}
	m, ok := f.db.messages[id]
	if !ok {
		return m, &deltachat.RPCError{Code: -1, Message: "does not exist"}
	}
	return m, nil
}

func (f *fakeCore) Chat(_ context.Context, _, contact uint32) (uint32, error) {
	return contact + 100, nil
}

func (f *fakeCore) Fingerprints(_ context.Context, _, contact uint32) ([2]string, error) {
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	if f.db.noKeys > 0 {
		f.db.noKeys--
		return [2]string{}, &deltachat.RPCError{Code: -1, Message: "disk I/O error"}
	}
	if !slices.Contains(f.db.contacts, contact) {
		return [2]string{}, &deltachat.RPCError{Code: -1, Message: "no contact"}
	}
	return [2]string{"BOT", fmt.Sprintf("%s%d", f.db.key, contact)}, nil
}

func (f *fakeCore) InviteLink(context.Context, uint32) (string, error) {
	if len(f.events) > 0 || !f.online {
		f.t.Error("the link was made before the first look at the inbox")
	}
	f.db.invites++
	if f.afterLink != nil {
		go f.afterLink(f)
	}
	return link, nil
}

func (f *fakeCore) WithdrawInvites(ctx context.Context, _ uint32) error {
	if err := errors.Join(ctx.Err(), f.err("WithdrawInvites")); err != nil {
		return err
	}
	f.db.invites = 0
	return nil
}

func (f *fakeCore) Stop() {
	f.stopped = true
	f.Kill()
}

// receive gives the bot a message with the id.
func (f *fakeCore) receive(id, chat, from uint32, text string) {
	f.db.mu.Lock()
	f.db.messages[id] = deltachat.Message{ChatID: chat, FromID: from, Text: text}
	f.db.mu.Unlock()
	f.events <- deltachat.Event{Kind: deltachat.IncomingMsg, ChatID: chat, MsgID: id}
}

// screen is a terminal that a test can read while a pairing writes.
type screen struct {
	mu   sync.Mutex
	text string
}

func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.text += string(p)
	return len(p), nil
}

func (s *screen) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text
}

func (s *screen) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.text = ""
}

// fixture is a data folder with a fake core. Each open starts a new core on the
// same database.
type fixture struct {
	*Folder
	core     *fakeCore
	db       *database
	mu       sync.Mutex // for core
	terminal screen
	out      bytes.Buffer
	log      safeLog
	stop     func() // ends the running bridge
	orca     *fakeOrca
}

const configJSON = `{"relay": "relay.example.org", "display_name": "test bot"}`

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(configJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	x := &fixture{Folder: f, core: &fakeCore{t: t, fail: map[string]error{},
		db: &database{key: "KEY", contacts: []uint32{11, 12}, messages: map[uint32]deltachat.Message{}}}}
	x.db, f.shared = x.core.db, t.TempDir()
	f.sync = func(*os.File) error { return nil }
	f.fetch = func(_ context.Context, dir string) (string, error) {
		path, err := deltachat.Path(dir)
		if err == nil {
			err = os.WriteFile(path, nil, 0o600)
		}
		return path, err
	}
	f.start = func(string, string) (Core, error) {
		x.mu.Lock()
		defer x.mu.Unlock()
		next := *x.core
		next.events, next.online, next.stopped, next.done = make(chan deltachat.Event, 100), false, false, make(chan struct{})
		x.core = &next
		return x.core, nil
	}
	return x
}

func (x *fixture) setup(t *testing.T) {
	t.Helper()
	if err := x.Setup(t.Context(), &x.out); err != nil {
		t.Fatal(err)
	}
}

// pair runs a pairing in which messages come after the link was shown. Each
// text "CODE" becomes the code of this run.
func (x *fixture) pair(ctx context.Context, messages ...deltachat.Message) error {
	x.terminal.Reset()
	x.core.afterLink = func(f *fakeCore) {
		synctest.Wait() // the link is on the terminal now
		code := x.code()
		for i, m := range messages {
			f.receive(uint32(20+i), m.ChatID, m.FromID, strings.ReplaceAll(m.Text, "CODE", code))
		}
	}
	return x.Pair(ctx, &x.terminal, &x.out)
}

func (x *fixture) code() string {
	return regexp.MustCompile(`code: (\S+)`).FindStringSubmatch(x.terminal.String())[1]
}

func text(chat, from uint32, text string) deltachat.Message {
	return deltachat.Message{ChatID: chat, FromID: from, Text: text}
}

func (x *fixture) owner(t *testing.T) *Owner {
	t.Helper()
	s, err := x.loadState()
	if err != nil {
		t.Fatal(err)
	}
	return s.Owner
}

// clean checks what must be true after each pairing.
func (x *fixture) clean(t *testing.T, err error) {
	t.Helper()
	if x.core.db.invites != 0 {
		t.Error("an invite is open")
	}
	if !x.core.stopped {
		t.Error("core still runs")
	}
	all := x.out.String() + fmt.Sprint(err)
	e := filepath.WalkDir(x.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		all += string(b)
		if info, e := d.Info(); e != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", d.Name(), info.Mode(), e)
		}
		return err
	})
	if e != nil {
		t.Fatal(e)
	}
	for _, secret := range []string{"AUTHTOKEN1234", "INVITENUMBER12", "i.example.org", x.code()} {
		if strings.Contains(strings.ToUpper(all), strings.ToUpper(secret)) {
			t.Errorf("%s is not only on the terminal: %s", secret, all)
		}
	}
}

func TestPair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newFixture(t)
		x.setup(t)
		err := x.pair(t.Context(),
			text(112, 12, "I am the owner"), // a stranger with the link
			text(112, 12, "AAAAAAAA"),       // a wrong code
			text(50, 12, "CODE"),            // in a group
			text(111, 1, "CODE"),            // of the bot itself
			text(111, 11, " code\n"),        // no code at all
			text(111, 11, " CODE\n"),
			text(112, 12, "CODE")) // too late
		if err != nil {
			t.Fatal(err)
		}
		x.clean(t, err)
		want := Owner{Contact: 11, Chat: 111, Floor: 25, Fingerprints: [2]string{"BOT", "KEY11"}}
		if got := x.owner(t); got == nil || *got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
		if n := strings.Count(x.out.String(), "a message came that is not the code"); n != 3 {
			t.Errorf("the operator saw %d wrong codes", n)
		}
	})
}

// Somebody with the link cannot end the pairing with a message that is too long.
func TestPairWithALongMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newFixture(t)
		x.setup(t)
		x.core.db.broken = map[uint32]error{20: errLong}
		if err := x.pair(t.Context(), text(112, 12, "far too long"), text(111, 11, "CODE")); err != nil {
			t.Fatal(err)
		}
		if got := x.owner(t); got == nil || got.Contact != 11 {
			t.Errorf("got %+v", got)
		}
	})
}

func TestPairEnds(t *testing.T) {
	for name, c := range map[string]struct {
		want string
		run  func(t *testing.T, x *fixture) error
	}{
		"nobody comes": {"in time", func(t *testing.T, x *fixture) error { return x.pair(t.Context()) }},
		"only a stranger comes": {"in time", func(t *testing.T, x *fixture) error {
			return x.pair(t.Context(), text(112, 12, "hello"), text(112, 12, "ABCDEFGH"))
		}},
		"the code is late": {"in time", func(t *testing.T, x *fixture) error {
			x.core.afterLink = func(f *fakeCore) {
				synctest.Wait()
				code := x.code() // the next pairing clears the terminal
				time.Sleep(inviteTime)
				f.receive(20, 111, 11, code)
			}
			x.terminal.Reset()
			return x.Pair(t.Context(), &x.terminal, &x.out)
		}},
		"ctrl-c": {"stopped", func(t *testing.T, x *fixture) error {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			return x.pair(ctx)
		}},
		"a secret in an error": {"[hidden]", func(t *testing.T, x *fixture) error {
			x.core.afterLink = func(f *fakeCore) {
				synctest.Wait()
				f.fail["WithdrawInvites"] = errors.New("bad link " + link + " with AUTHTOKEN1234 and " + x.code())
				f.receive(20, 111, 11, x.code())
			}
			x.terminal.Reset()
			err := x.Pair(t.Context(), &x.terminal, &x.out)
			x.core.db.invites = 0 // it stays open here, and the next start removes it
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := newFixture(t)
				x.setup(t)
				old := Owner{Contact: 12, Chat: 112, Floor: 5, Fingerprints: [2]string{"BOT", "KEY12"}}
				if err := x.saveState(state{Owner: &old}); err != nil {
					t.Fatal(err)
				}
				begin := time.Now()
				err := c.run(t, x)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("got %v", err)
				}
				if d := time.Since(begin); d > inviteTime+2*time.Second {
					t.Errorf("it took %s", d)
				}
				x.clean(t, err)
				if got := x.owner(t); got == nil || *got != old {
					t.Errorf("the old owner became %+v", got)
				}
				// Only a right code replaces it.
				if err := x.pair(t.Context(), text(111, 11, "CODE")); err != nil {
					t.Fatal(err)
				}
				if got := x.owner(t); got.Contact != 11 {
					t.Errorf("the new owner is %+v", got)
				}
			})
		})
	}
}

// The machine slept, and the right code is there when it wakes up.
func TestLateCodeThatIsThereAlready(t *testing.T) {
	x := newFixture(t)
	x.core.events = make(chan deltachat.Event, 1)
	x.core.receive(20, 111, 11, "ABCD2345")
	_, err := pair(t.Context(), x.core, 1, "ABCD2345", time.Now(), x.core.events, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "in time") {
		t.Errorf("got %v", err)
	}
}

func TestPairWithNoConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newFixture(t)
		x.setup(t)
		x.core.fail["StartIO"] = errors.New("no network")
		if err := x.pair(t.Context()); err == nil || !strings.Contains(err.Error(), "no connection to the relay") {
			t.Errorf("got %v", err)
		}
		if x.terminal.String() != "" || !x.core.stopped {
			t.Error("a link was shown, or core still runs")
		}
	})
}

// The crash is a core that stops with an open invite, because nothing after it
// ran. fakeCore.StartIO fails the test when the invite is still open then.
func TestCrashInPairLeavesNoInvite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newFixture(t)
		x.setup(t)
		for name, next := range map[string]func() error{
			"pair":   func() error { return x.pair(t.Context(), text(111, 11, "CODE")) },
			"status": func() error { _, err := x.Status(t.Context(), &x.out); return err },
			"setup":  func() error { return x.Setup(t.Context(), &x.out) },
		} {
			x.core.db.invites = 2
			if err := next(); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if x.core.db.invites != 0 {
				t.Errorf("%s left the invite open", name)
			}
		}
	})
}

func TestSetup(t *testing.T) {
	x := newFixture(t)
	want := []string{"bot=1", "displayname=test bot", "dcaccount:relay.example.org"}

	// It stops at each step, and goes on with the same account.
	for _, method := range []string{"AddAccount", "SetConfig", "AddTransport"} {
		x.core.fail[method] = errors.New("a crash")
		if err := x.Setup(t.Context(), &x.out); err == nil {
			t.Errorf("%s: no error", method)
		}
		if ready, err := x.Status(t.Context(), &x.out); ready || err != nil {
			t.Errorf("after a stop at %s: %v, %v", method, ready, err)
		}
	}
	x.core.db.config = nil
	x.setup(t)
	if db := x.core.db; len(db.accounts) != 1 || !slices.Equal(db.config, want) {
		t.Errorf("got the accounts %v with %q", db.accounts, db.config)
	}

	x.out.Reset()
	x.setup(t)
	if db := x.core.db; len(db.accounts) != 1 || !slices.Equal(db.config, want) || !strings.Contains(x.out.String(), "nothing was changed") {
		t.Errorf("the second time: %v, %q, %s", db.accounts, db.config, x.out.String())
	}

	x.core.db.accounts = []uint32{1, 2}
	if err := x.Setup(t.Context(), &x.out); err == nil {
		t.Error("two accounts were accepted")
	}
}

func TestStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newFixture(t)
		check := func(ready bool, want string) {
			t.Helper()
			x.out.Reset()
			got, err := x.Status(t.Context(), &x.out)
			if err != nil || got != ready || !strings.Contains(x.out.String(), want) {
				t.Errorf("want %v %q, got %v, %v: %s", ready, want, got, err, x.out.String())
			}
			for _, secret := range []string{"KEY", "BOT", "11", x.dir} {
				if strings.Contains(x.out.String(), secret) {
					t.Errorf("%q is in %s", secret, x.out.String())
				}
			}
		}
		check(false, "run kali-delta setup")
		x.setup(t)
		check(false, "run kali-delta pair")
		if err := x.pair(t.Context(), text(111, 11, "CODE")); err != nil {
			t.Fatal(err)
		}
		check(true, "paired, and")

		unlock, err := x.lock("")
		if err != nil {
			t.Fatal(err)
		}
		check(false, "another kali-delta works")
		if err := x.Pair(t.Context(), &x.terminal, &x.out); !errors.Is(err, errRunning) {
			t.Errorf("a second pair: %v", err)
		}
		unlock()

		x.core.db.key = "OTHER"
		check(false, "another key")
		x.core.db.key, x.core.db.contacts = "KEY", nil
		check(false, "another one") // a new database has no such contact

		if err := os.WriteFile(x.statePath(), []byte(`{"owner":{"contact":11}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := x.Status(t.Context(), &x.out); err == nil {
			t.Error("a pairing with no fingerprint was accepted")
		}
	})
}

// A new database starts to count again, so the saved id can be a stranger.
func TestNewDatabaseWithTheSameID(t *testing.T) {
	x := newFixture(t)
	o := Owner{Contact: 11, Chat: 111, Floor: 5, Fingerprints: [2]string{"OLDBOT", "KEY11"}}
	if err := o.Check(t.Context(), x.core, 1); !errors.Is(err, errOtherOwner) {
		t.Errorf("got %v", err)
	}
	o.Fingerprints[0] = "BOT"
	if err := o.Check(t.Context(), x.core, 1); err != nil {
		t.Error(err)
	}
}

func TestOpenRefuses(t *testing.T) {
	for _, mode := range []os.FileMode{0o755, 0o750, 0o701} {
		x := newFixture(t)
		if err := os.Chmod(x.dir, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(x.dir); err == nil || !strings.Contains(err.Error(), "chmod 700") {
			t.Errorf("%o: %v", mode, err)
		}
	}
	x := newFixture(t)
	for content, want := range map[string]string{
		`{"display_name": "x"}`:                                                                        `"relay" must be`,
		`{"relay": "", "display_name": "x"}`:                                                           `"relay" must be`,
		`{"relay": "https://a.example.org", "display_name": "x"}`:                                      `"relay" must be`,
		`{"relay": "a.example.org/x?y", "display_name": "x"}`:                                          `"relay" must be`,
		`{"relay": "a.example.org"}`:                                                                   `"display_name" must be`,
		`{"relay": "a.example.org", "display_name": "x\ny"}`:                                           `"display_name" must be`,
		`{"relay": "a.example.org", "display_name": "x", "bot_id": "bot:1"}`:                           `"bot_id" must be`,
		`{"relay": "a.example.org", "display_name": "x", "bio": " x"}`:                                 `"bio" must be`,
		`{"relay": "a.example.org", "display_name": "x", "bio": "a\tb"}`:                               `"bio" must be`,
		`{"relay": "a.example.org", "display_name": "x", "bio": "` + strings.Repeat("ü", 501) + `"}`:   `"bio" must be`,
		`{"relay": "a.example.org", "display_name": "x", "bio": "a` + strings.Repeat(`\n`, 10) + `b"}`: `"bio" must be`,
		`{"relay": "a.example.org", "display_name": "x", "relais": ""}`:                                "unknown field",
		`{"relay": "a.example.org", "Relay": "b.example.org"}`:                                         "more than one time",
		`{"relay": "a.example.org", "display_name": "x"} {}`:                                           "text after",
	} {
		if err := os.WriteFile(filepath.Join(x.dir, "config.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(x.dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", content, err)
		}
	}
	good := map[string]string{"relay": "a.example.org", "display_name": "𝚝𝚎𝚜𝚝", "bio": "erste zeile ü\n\n👨\u200d👩 𝚣𝚠𝚎𝚒", "avatar": "a.gif", "bot_id": "01234567-89ab-cdef-0123-456789abcdef"}
	b, err := json.Marshal(good)
	if err == nil {
		err = os.WriteFile(filepath.Join(x.dir, "config.json"), b, 0o600)
	}
	if err == nil {
		_, err = Open(x.dir)
	}
	if err != nil {
		t.Error(err)
	}
}

// The error for a file that is too large has its name, and not its path.
func TestTooLargeConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), make([]byte, 64<<10+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(dir); err == nil || err.Error() != "config: config.json is too large" {
		t.Errorf("got %v", err)
	}
}
