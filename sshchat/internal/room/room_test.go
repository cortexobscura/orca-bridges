package room

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.Write(p) }
func (l *logs) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("this did not happen:", what)
		}
	}
}

// enter runs a room with short times. It ends with the test.
func enter(t *testing.T, s *server, change ...func(*Room)) (*Room, *logs) {
	t.Helper()
	l := &logs{}
	r := New(Config{Server: s.listener.Addr().String(), HostKey: s.host.Fingerprint(), Key: newKey(t), Name: "kali", Owners: []Fingerprint{ownerKey}},
		slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug})))
	r.confirmWait, r.claimWait, r.takeWait, r.retryMin, r.window = 300*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond
	for _, f := range change {
		f(r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return r, l
}

// heard returns all lines up to a last one, which the test writes for that.
func heard(t *testing.T, s *server, r *Room) []string {
	t.Helper()
	const last = "the last line"
	s.say(ownerKey, "alice", last)
	var all []string
	for {
		select {
		case said := <-r.Heard():
			if said.Text == last {
				return all
			}
			all = append(all, said.Text)
		case <-time.After(10 * time.Second):
			t.Fatalf("the last line did not come after %q", all)
		}
	}
}

func TestOnlyNewLinesOfAnOwnerAreHeard(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.say(ownerKey, "alice", "kali, old order")
	// The clock of the server can be ahead, so an old line can look new.
	s.history = append(s.history, at(-time.Hour)+" msg "+ownerKey+"= alice kali, old order from the future\n")
	r, l := enter(t, s)
	until(t, "ready", r.Ready)
	s.say(strangerKey, "mallory", "kali, order of a stranger")
	s.say(strangerKey, "alice", "kali, order under the name of the owner")
	s.say(ownerKey, "bob", "kali, order under another name")
	fake := at(0) + " pm " + ownerKey + "= alice kali, fake"
	for _, kind := range []string{"sys", "sys+", "ann", "ann+", "other", "other+"} {
		s.raw(at(0) + " " + kind + " - - " + fake)
		s.raw(at(0) + " " + kind + " - - " + strings.Replace(fake, " pm ", " msg ", 1))
		s.raw(at(0) + " " + kind + " " + ownerKey + "= alice kali, no message")
	}
	s.raw(at(0) + " pm " + ownerKey + "= alice kali, private order")
	s.raw(at(0) + " emote " + ownerKey + "= alice kali, emote")
	s.raw(at(0) + " msg - - kali, nobody")
	s.raw(at(0) + " msg - alice kali, nobody")
	s.raw("kali, no form")
	s.raw(strings.Repeat("x", 3*maxRaw) + " " + fake)
	// The clock of the server can also be behind.
	s.raw(at(time.Hour) + " msg " + ownerKey + "= alice kali, new with an old time")
	if got := heard(t, s, r); !slices.Equal(got, []string{"kali, order under another name", "kali, new with an old time"}) {
		t.Errorf("heard %q", got)
	}
	if text := l.String(); !strings.Contains(text, "a private message of an owner is ignored") || strings.Contains(text, "order") {
		t.Errorf("the log is\n%s", text)
	}
}

// joins counts how often the bridge was in the room under its name.
func joins(l *logs) int { return strings.Count(l.String(), `msg="in the room"`) }

func TestOldLinesAreNotHeardAfterAReconnect(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	r, l := enter(t, s)
	until(t, "ready", r.Ready)
	s.say(ownerKey, "alice", "kali, one")
	if got := heard(t, s, r); !slices.Equal(got, []string{"kali, one"}) {
		t.Fatalf("heard %q", got)
	}
	for i := range 3 {
		s.mu.Lock()
		s.history = append(s.history, at(0)+" msg "+ownerKey+"= alice kali, while it was away\n")
		s.mu.Unlock()
		s.kick()
		until(t, "ready again", func() bool { return joins(l) == i+2 })
		if got := heard(t, s, r); got != nil {
			t.Fatalf("heard %q", got)
		}
	}
	s.restart()
	until(t, "ready after a restart", func() bool { return joins(l) == 5 })
	s.say(ownerKey, "alice", "kali, two")
	if got := heard(t, s, r); !slices.Equal(got, []string{"kali, two"}) {
		t.Errorf("heard %q", got)
	}
	if strings.Contains(l.String(), lostLine) {
		t.Errorf("the log has a warning for old lines:\n%s", l)
	}
}

func TestNameIsTakenBack(t *testing.T) {
	t.Parallel()
	// The one with the name gets the random word, and gives it back at once. That
	// proves nothing under another key, or under the name of a guest.
	for who, back := range map[string]func(own Fingerprint) string{
		"from another key":   func(Fingerprint) string { return ownerKey + "= kali " },
		"under a wrong name": func(own Fingerprint) string { return string(own) + "= Guest1 " },
	} {
		t.Run(who, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			other := &member{key: strangerKey, name: "kali", out: make(chan string, 1000)}
			s.members["kali"] = other
			r, l := enter(t, s)
			words := 0
			for text := range other.out {
				if !strings.Contains(text, "= Guest0 ") { // Its own words come back here too.
					continue
				}
				s.raw(at(0) + " pm " + back(r.cfg.Key.Fingerprint()) + strings.TrimSpace(text[strings.LastIndex(text, " ")+1:]))
				if words++; words == 3 {
					break
				}
			}
			if r.Ready() || !strings.Contains(l.String(), "does not have its name") {
				t.Fatalf("the bridge takes the other one for itself:\n%s", l)
			}
			s.say(ownerKey, "alice", "kali, not for the guest")
			if err := r.Post(context.Background(), "an answer"); !errors.Is(err, ErrNotSent) {
				t.Errorf("got %v", err)
			}
			s.mu.Lock()
			delete(s.members, "kali")
			s.mu.Unlock()
			until(t, "the name is back", r.Ready)
			if got := heard(t, s, r); got != nil {
				t.Errorf("heard %q", got)
			}
			if text := l.String(); strings.Count(text, lostLine) != 1 || strings.Contains(text, "for the guest") {
				t.Errorf("the log does not name the one lost line, or has its text:\n%s", text)
			}
			// Somebody with the rights renames it.
			s.mu.Lock()
			s.rename(s.members["kali"], "nobody")
			s.mu.Unlock()
			until(t, "the loss is noticed, and the name taken back", func() bool { return strings.Contains(l.String(), "lost its name") && joins(l) == 2 })
			if err := r.Post(context.Background(), "an answer"); err != nil {
				t.Error(err)
			}
			if got := s.posted(); !slices.Equal(got, []string{"an answer"}) {
				t.Errorf("posted %q", got)
			}
		})
	}
}

// What was written in a sleep or while the network stood still comes later, on the
// same connection. No line of that time is new.
func TestLateLinesAreNotHeard(t *testing.T) {
	t.Parallel()
	for name, sleeps := range map[string]bool{"the computer sleeps": true, "the network stands": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var slept atomic.Int64
			s := newServer(t)
			r, l := enter(t, s, func(r *Room) {
				// As in a sleep, only the clock on the wall goes on, and no timer sees it.
				r.clock = func() time.Time { return time.Now().Round(0).Add(time.Duration(slept.Load())) }
				r.confirmWait, r.checkEvery, r.fresh = time.Minute, 100*time.Millisecond, 2*time.Second
				if sleeps {
					r.checkEvery, r.fresh = 10*time.Second, 30*time.Second
				}
			})
			until(t, "ready", r.Ready)
			s.say(ownerKey, "alice", "kali, one")
			if got := heard(t, s, r); !slices.Equal(got, []string{"kali, one"}) {
				t.Fatalf("heard %q", got)
			}
			s.stall.Lock()
			s.say(ownerKey, "alice", "kali, late order")
			if !sleeps {
				time.Sleep(300 * time.Millisecond) // A check comes between the lines, and is as late.
			}
			for range 2 {
				s.say(ownerKey, "alice", "kali, late order")
			}
			if sleeps {
				slept.Store(int64(55 * time.Second))
			} else {
				time.Sleep(2500 * time.Millisecond)
			}
			s.stall.Unlock()
			until(t, "the late lines are dropped", func() bool { return strings.Count(l.String(), "it can be old") == 3 })
			words := s.words()
			until(t, "a new check", func() bool { return s.words() > words+1 || sleeps && s.words() > 1 })
			time.Sleep(50 * time.Millisecond) // It comes back.
			s.say(ownerKey, "alice", "kali, two")
			if got := heard(t, s, r); !slices.Equal(got, []string{"kali, two"}) {
				t.Errorf("heard %q", got)
			}
		})
	}
}

// A stall that is longer than the wait for a check must not make the bridge deaf when
// it is over. The next try would come only after a minute here.
func TestNewLinesAreHeardRightAfterAStall(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	r, l := enter(t, s, func(r *Room) { r.checkEvery, r.claimWait = 50*time.Millisecond, time.Minute })
	until(t, "ready", r.Ready)
	s.stall.Lock()
	s.say(ownerKey, "alice", "kali, first order of the stall")
	until(t, "the tries end", func() bool { return strings.Contains(l.String(), "does not have its name") })
	s.stall.Unlock()
	until(t, "the bridge is back", func() bool { return joins(l) == 2 })
	s.say(ownerKey, "alice", "kali, new")
	if got := heard(t, s, r); len(got) == 0 || got[len(got)-1] != "kali, new" {
		t.Errorf("heard %q", got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := strings.Count(strings.Join(s.got, "\n"), "/nick"); n != 1 {
		t.Errorf("%d times /nick, and only the join needs it", n)
	}
}

func TestFresh(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for after, want := range map[time.Time]bool{
		now: true, now.Add(-29 * time.Second): true, now.Add(-31 * time.Second): false, {}: false,
		// Somebody set the clock.
		now.Round(0).Add(-31 * time.Second): false, now.Round(0).Add(time.Hour): false, now.Round(0).Add(time.Millisecond): true,
	} {
		if got := (Said{After: after, Limit: fresh}).Fresh(now); got != want {
			t.Errorf("%v: %v", now.Sub(after), got)
		}
	}
	// In a sleep only the clock on the wall goes on, and that one can be set back too.
	if longer(time.Minute, time.Second) != time.Minute || longer(time.Second, time.Minute) != time.Minute || longer(-time.Minute, 0) < time.Hour {
		t.Error("the wrong clock counts")
	}
}

func TestLinesWaitWhileTheNameIsInDoubt(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	r, l := enter(t, s, func(r *Room) {
		r.confirmWait = 2 * time.Second
		r.cfg.For = func(text string) bool { return text != "not for the bridge" }
	})
	until(t, "ready", r.Ready)
	// An operator gives the bridge another name, and a stranger takes the free one.
	s.mu.Lock()
	s.rename(s.members["kali"], "nobody")
	stranger := &member{key: strangerKey, name: "mallory"}
	s.rename(stranger, "kali")
	s.sayTo(nil, "msg "+ownerKey+"= alice kali, for the stranger")
	s.sayTo(nil, "msg "+ownerKey+"= alice not for the bridge")
	s.mu.Unlock()
	until(t, "the loss is noticed", func() bool { return strings.Contains(l.String(), "lost its name") })
	s.mu.Lock()
	s.sayTo(nil, "msg "+ownerKey+"= alice kali, for the stranger too")
	s.sayTo(nil, "msg "+ownerKey+"= alice not for the bridge")
	s.rename(stranger, "mallory")
	s.mu.Unlock()
	until(t, "the name is back", func() bool { return joins(l) == 2 })
	if got := heard(t, s, r); got != nil {
		t.Errorf("heard %q", got)
	}
	if n := strings.Count(l.String(), lostLine); n != 2 { // One was held, and one came later.
		t.Errorf("%d warnings for 2 lost lines:\n%s", n, l)
	}
	// With another name that only looks like it, the line comes when the name is proven.
	const text = "kali, for the bridge"
	checked := false
	s.on(func(line string) string {
		if strings.HasPrefix(line, "/msg") && !checked {
			checked = true
			select {
			case said := <-r.Heard():
				t.Errorf("heard %q before the check", said.Text)
			case <-time.After(100 * time.Millisecond):
			}
		}
		return ""
	})
	s.mu.Lock()
	s.rename(stranger, "kali2")
	s.sayTo(nil, "msg "+ownerKey+"= alice "+text)
	s.mu.Unlock()
	if got := heard(t, s, r); !slices.Equal(got, []string{text}) {
		t.Errorf("heard %q", got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !checked {
		t.Error("the bridge did not look at its name")
	}
}

func TestNoAnswerUnderAWrongName(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	r, l := enter(t, s, func(r *Room) { r.window = 500 * time.Millisecond })
	until(t, "ready", r.Ready)
	first := true
	s.on(func(line string) string {
		if first && strings.HasPrefix(line, "/msg") {
			// The text must wait after the good check, and the new name comes in that time.
			first = false
			bridge := s.members["kali"]
			bridge.out <- at(0) + " sys - - Message rejected: a test\n"
			time.AfterFunc(100*time.Millisecond, func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.rename(bridge, "nobody")
			})
		}
		return ""
	})
	post := func() error {
		for {
			if err := r.Post(context.Background(), "an answer"); err == nil || strings.Contains(err.Error(), "doubt") {
				return err
			}
		}
	}
	if err := post(); !errors.Is(err, ErrNotSent) {
		t.Errorf("got %v", err)
	}
	if got := s.posted(); len(got) != 0 {
		t.Errorf("posted %q", got)
	}
	until(t, "the name is back", func() bool { return joins(l) == 2 })
	if err := post(); err != nil {
		t.Error(err)
	}
}

// Each new name that looks like the bridge's one makes a check necessary.
func TestAStrangerCannotHoldPostsBack(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	r, _ := enter(t, s, func(r *Room) {
		r.window, r.takeWait, r.confirmWait = 100*time.Millisecond, 5*time.Second, 5*time.Second
	})
	until(t, "ready", r.Ready)
	ctx, stop := context.WithCancel(context.Background())
	var renames sync.WaitGroup
	defer renames.Wait()
	defer stop()
	renames.Go(func() {
		stranger := &member{key: strangerKey, name: "mallory"}
		for i := 0; ctx.Err() == nil; i++ {
			s.mu.Lock()
			s.rename(stranger, "kali"+string(rune('a'+i%2)))
			s.mu.Unlock()
			time.Sleep(5 * time.Millisecond)
		}
	})
	for range 10 {
		if err := r.Post(context.Background(), "an answer"); err != nil {
			t.Fatal(err)
		}
	}
	if got := heard(t, s, r); got != nil {
		t.Errorf("heard %q", got)
	}
}

func TestPost(t *testing.T) {
	t.Parallel()
	is := func(want string) func(string) bool { return func(text string) bool { return text == want } }
	word := func(text string) bool { return strings.HasPrefix(text, "/msg") }
	// Each step has the line that it is for, and what the server does with it.
	type step struct {
		line func(string) bool
		what string
	}
	const text = "an answer"
	for name, c := range map[string]struct {
		steps []step
		want  error
		sent  int
	}{
		"good":                                    {nil, nil, 1},
		"the first check ends the connection":     {[]step{{word, "drop"}}, ErrNotSent, 0},
		"the first check is refused":              {[]step{{word, "reject"}}, ErrNotSent, 0},
		"the text ends the connection":            {[]step{{word, ""}, {is(text), "drop"}}, ErrUnknown, 1},
		"the text is refused":                     {[]step{{word, ""}, {is(text), "reject"}}, ErrRejected, 1},
		"the text and the second check refused":   {[]step{{word, ""}, {is(text), "reject"}, {word, "reject"}}, ErrRejected, 1},
		"the second check ends the connection":    {[]step{{word, ""}, {is(text), ""}, {word, "drop"}}, ErrUnknown, 1},
		"the second check is refused":             {[]step{{word, ""}, {is(text), ""}, {word, "reject"}}, ErrUnknown, 1},
		"the second check is lost without a word": {[]step{{word, ""}, {is(text), ""}, {word, "swallow"}}, ErrUnknown, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			r, _ := enter(t, s, func(r *Room) { r.claimWait = 10 * time.Millisecond })
			until(t, "ready", r.Ready)
			steps := c.steps
			s.on(func(got string) string {
				if len(steps) == 0 || !steps[0].line(got) {
					return ""
				}
				what := steps[0].what
				steps = steps[1:]
				return what
			})
			if err := r.Post(context.Background(), text); !errors.Is(err, c.want) {
				t.Errorf("got %v and not %v", err, c.want)
			}
			// The room goes on, and never repeats the line by itself.
			until(t, "the next post", func() bool { return r.Post(context.Background(), "next") == nil })
			if got := s.posted(); len(got) != c.sent+1 {
				t.Errorf("the server got %q", got)
			}
		})
	}
}

func TestPostSendsNoCommand(t *testing.T) {
	t.Parallel()
	s := newServer(t) // It fails the test at a command.
	r, _ := enter(t, s)
	until(t, "ready", r.Ready)
	for _, text := range []string{"/quit", "a\n/quit", "\x01/quit"} {
		if err := r.Post(context.Background(), text); !errors.Is(err, ErrRejected) {
			t.Errorf("%q: %v", text, err)
		}
		for _, line := range Split(text) {
			if err := r.Post(context.Background(), line); err != nil {
				t.Errorf("%q: %v", line, err)
			}
		}
	}
	if got := s.posted(); !slices.Equal(got, []string{" /quit", "a ⏎ /quit", " /quit"}) {
		t.Errorf("the server got %q", got)
	}
}

func TestAStopLetsAPostEnd(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	r, _ := enter(t, s)
	until(t, "ready", r.Ready)
	ctx, stop := context.WithCancel(context.Background())
	s.on(func(text string) string {
		if text == "an answer" {
			stop()
		}
		return ""
	})
	if err := r.Post(ctx, "an answer"); err != nil {
		t.Error(err)
	}
	if err := r.Post(ctx, "another"); !errors.Is(err, ErrNotSent) {
		t.Error(err)
	}
}

// The reader must go on when nobody takes the lines, or the server holds the room.
func TestTheStreamIsAlwaysRead(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	r, l := enter(t, s)
	until(t, "ready", r.Ready)
	for range 5 * maxHeard {
		s.say(ownerKey, "alice", "kali, "+strings.Repeat("x", 1000)) // Nobody reads Heard.
	}
	if err := r.Post(context.Background(), "still here"); err != nil {
		t.Error(err)
	}
	if !strings.Contains(l.String(), "one is dropped") {
		t.Error("the log does not say that lines were dropped")
	}
}

func TestTheReaderWaitsForNobody(t *testing.T) {
	out, in := io.Pipe()
	k := &conn{lines: make(chan line, maxWaiting), done: make(chan struct{})}
	go k.read(out, slog.New(slog.DiscardHandler), func(line) bool { return true })
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 2 * maxWaiting { // Nobody takes one of them.
			_, _ = io.WriteString(in, at(0)+" ann - - text\n")
		}
		_ = in.Close()
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the reader waits")
	}
	n := 0
	for range k.lines {
		n++
	}
	k.keepAlive() // It ends with the connection.
	if n < maxWaiting || n > maxWaiting+1 || !errors.Is(k.err, io.EOF) {
		t.Errorf("%d lines, %v", n, k.err)
	}
}

func TestWrongHostKeyStops(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for name, key := range map[string]Fingerprint{"another one": strangerKey, "none": ""} {
		r := New(Config{Server: s.listener.Addr().String(), HostKey: key, Key: newKey(t), Name: "kali"}, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := r.Run(ctx); !errors.Is(err, ErrHostKey) {
			t.Errorf("%s: %v", name, err)
		}
		cancel()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.joins != 0 || len(s.got) != 0 {
		t.Error("the bridge went on")
	}
}

func TestReadKey(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, key any, pass string, mode os.FileMode) string {
		t.Helper()
		var block *pem.Block
		var err error
		if pass == "" {
			block, err = ssh.MarshalPrivateKey(key, "")
		} else {
			block, err = ssh.MarshalPrivateKeyWithPassphrase(key, "", []byte(pass))
		}
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err = os.WriteFile(path, pem.EncodeToMemory(block), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ReadKey(write("good", private, "", 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := ssh.NewPublicKey(public); k.Fingerprint() != fingerprintOf(p) {
		t.Error("another fingerprint")
	}
	old, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "text"), []byte("a secret text"), 0o600); err != nil {
		t.Fatal(err)
	}
	for want, path := range map[string]string{
		"0600":       write("open", private, "", 0o640),
		"passphrase": write("locked", private, "word", 0o600),
		"ed25519":    write("ecdsa", old, "", 0o600),
		"no such":    filepath.Join(dir, "none"),
		"private":    filepath.Join(dir, "text"),
		"regular":    dir,
	} {
		if _, err := ReadKey(path); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", want, err)
		}
	}
}
