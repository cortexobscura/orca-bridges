package bridge

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
	"github.com/cortexobscura/orca-bridges/peer/internal/delta"
	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
)

var codeForm = regexp.MustCompile(`\d{5}( \d{5}){5}`)

// TestCode: the same four give the same code from both sides, and each other order of the
// four another one.
func TestCode(t *testing.T) {
	a := engine.Keys{Self: "A", Peer: "B", People: [2]string{"P", "Q"}}
	b := engine.Keys{Self: "B", Peer: "A", People: [2]string{"Q", "P"}}
	if code(a, 10) != code(b, 10) || !codeForm.MatchString(code(a, 10)) || len(code(a, 10)) != 35 {
		t.Errorf("%s and %s", code(a, 10), code(b, 10))
	}
	seen := map[string]bool{code(a, 10): true, code(a, 11): true}
	for _, k := range []engine.Keys{
		{Self: "A", Peer: "B", People: [2]string{"Q", "P"}},
		{Self: "A", Peer: "Q", People: [2]string{"P", "B"}},
		{Self: "P", Peer: "B", People: [2]string{"A", "Q"}},
		{Self: "A", Peer: "B", People: [2]string{"P", "R"}},
		{Self: "A", Peer: "C", People: [2]string{"P", "Q"}},
	} {
		seen[code(k, 10)] = true
	}
	if len(seen) != 7 {
		t.Errorf("%d codes", len(seen))
	}
	// A new version must show the same code as the program of the other owner.
	if got := code(a, codeRounds); got != "73802 64462 07868 45638 47602 89447" {
		t.Errorf("the code is now %s", got)
	}
}

// TestGuest: each way in which a guest can come stops both, and only the yes for this stop
// goes on. The last one has no note and nobody in the list: only the former members say it.
func TestGuest(t *testing.T) {
	for name, c := range map[string]struct{ leaves, silent bool }{
		"stays": {}, "left": {leaves: true}, "left with no note": {leaves: true, silent: true},
	} {
		inBubble(t, name, func(t *testing.T) {
			w := paired(t)
			guest, _ := w.net.Person("guest")
			group := w.a.person.Group()
			do := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			leave := func() { do(w.a.app.RemoveMember(t.Context(), 1, group, w.a.person.Contact(guest))) }
			do(w.a.app.AddMember(t.Context(), 1, group, w.a.person.Contact(guest)))
			if c.leaves {
				leave()
			}
			if c.silent {
				w.a.app.Unsay(group)
			}
			one, two := w.a.order(), w.b.order()
			w.both(t, time.Minute)
			if one() || two() || w.a.reads.Load()+w.b.reads.Load() != 0 || len(w.b.person.Texts(w.a.bot)) != 0 {
				t.Fatal("they went on")
			}
			if !c.leaves {
				leave()
				w.both(t, time.Minute)
			}
			for _, s := range []*side{w.a, w.b} {
				_, stop, err := engine.Stopped(s.f.dir)
				if err != nil || stop == "" || !s.logged("stopped") {
					t.Fatalf("no stop: %v", err)
				}
				if ok, err := s.f.Status(); ok || err != nil || !strings.Contains(s.out.String(), "allow "+stop) {
					t.Errorf("status: %v, %v", ok, err)
				}
				if s.f.Allow("AAAAAAAAAAAAAAAAAAAAAAAAAA") == nil {
					t.Error("a yes for another stop")
				}
				do(s.f.Allow(stop))
			}
			w.both(t, 2*time.Minute)
			if !one() || !two() {
				t.Errorf("they do not go on:\n%s", &w.a.log)
			}
		})
	}
}

// TestBlock: a block ends the running program and core at once, also in a job and with no
// network. What core still had for the peer never goes out, and the way back is the code.
func TestBlock(t *testing.T) {
	for _, c := range []string{"idle", "in a job", "no network", "not running"} {
		inBubble(t, c, func(t *testing.T) {
			w := paired(t)
			switch c {
			case "in a job":
				w.a.order()
				w.b.during = func(ctx context.Context) { <-ctx.Done() }
				if err := w.a.run(time.Minute); err != nil {
					t.Fatal(err)
				}
			case "no network":
				w.b.order()
			}
			ended := make(chan error, 1)
			if c == "not running" {
				ended <- errBlocked
			} else {
				if c == "no network" {
					// The relay goes away while the program runs.
					w.b.bot.Fail = func(method string, _ uint32) error {
						if method == "Send" {
							w.b.bot.Cut()
						}
						return nil
					}
				}
				go func() { ended <- w.b.f.Run(t.Context()) }()
				time.Sleep(20 * time.Second)
				if !w.b.bot.Running() {
					t.Fatal("it does not run")
				}
			}
			if c == "in a job" && w.b.reads.Load() != 1 {
				t.Fatal("there is no job")
			}
			begin := time.Now()
			if err := w.b.f.Block(t.Context()); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(begin); took > time.Second {
				t.Errorf("it took %s", took)
			}
			if err := <-ended; !errors.Is(err, errBlocked) || w.b.bot.Running() {
				t.Errorf("run ended with %v, core runs: %v", err, w.b.bot.Running())
			}
			w.b.bot.Fail, w.b.during = nil, nil
			sent, reads := len(w.b.bot.Sent), w.b.reads.Load()
			if err := w.b.run(time.Minute); !errors.Is(err, errBlocked) {
				t.Errorf("run after the block: %v", err)
			}
			if err := w.b.f.Ask("release-notes", []byte(`{"repo":"example/tool"}`)); !errors.Is(err, errBlocked) {
				t.Errorf("ask after the block: %v", err)
			}
			w.b.bot.SetDown(false)
			during := w.a.order()
			if err := w.a.run(time.Minute); err != nil {
				t.Fatal(err)
			}

			// The way back: no other word than yes counts.
			w.b.say = "y"
			if w.b.pair(How{}) == nil || w.b.run(time.Second) == nil {
				t.Error("it goes on with no yes")
			}
			w.b.say = "yes"
			if err := w.b.pair(How{}); err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(w.b.shown.String(), code(w.b.pairing().keys(), fewRounds)); n != 3 {
				t.Errorf("the code was shown %d times", n)
			}
			w.b.f.log.Info("back")
			w.both(t, time.Minute)
			if len(w.b.bot.Sent) != sent || w.b.reads.Load() != reads || during() {
				t.Errorf("something from before the yes went on: %q", w.b.bot.Sent)
			}
			one, two := w.a.order(), w.b.order()
			w.both(t, time.Minute)
			if !one() || !two() {
				t.Error("they do not work together again")
			}
		})
	}
}

// TestBlockedPairing: a block during a pairing ends it, and it is still there after.
func TestBlockedPairing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		if err := w.b.f.Block(t.Context()); err != nil {
			t.Fatal(err)
		}
		w.b.before = func() {
			w.b.before = nil
			if _, err := w.b.f.setBlock(); err != nil {
				t.Error(err)
			}
		}
		if err := w.b.pair(How{}); !errors.Is(err, errBlocked) || w.b.f.blocked().ID == "" {
			t.Errorf("a new block was lifted by a yes from before: %v", err)
		}
		if err := w.b.pair(How{}); err != nil {
			t.Error(err)
		}
		for _, text := range []string{"", "{", `{"id":""}`} {
			w.b.write(blockedFile, text)
			if err := w.b.run(time.Second); !errors.Is(err, errBlocked) {
				t.Errorf("the file %q is no block: %v", text, err)
			}
		}
	})
}

// TestBlockAtTheStart: a block between the first look for one and the start of core.
func TestBlockAtTheStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		w.a.order()
		if err := w.a.run(time.Minute); err != nil {
			t.Fatal(err)
		}
		w.b.f.start = func(string, string) (Core, error) {
			if _, err := w.b.f.setBlock(); err != nil {
				t.Error(err)
			}
			return w.b.bot.Start(), nil
		}
		if err := w.b.run(time.Minute); !errors.Is(err, errBlocked) || w.b.reads.Load() != 0 {
			t.Errorf("%v, %d jobs", err, w.b.reads.Load())
		}
	})
}

// TestBlockWithAGuest: the way back is closed while somebody else is in the group.
func TestBlockWithAGuest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		if err := w.b.f.Block(t.Context()); err != nil {
			t.Fatal(err)
		}
		guest, _ := w.net.Person("guest")
		if err := w.a.app.AddMember(t.Context(), 1, w.a.person.Group(), w.a.person.Contact(guest)); err != nil {
			t.Fatal(err)
		}
		if err := w.b.pair(How{}); !errors.Is(err, errMembers) || w.b.f.blocked().ID == "" {
			t.Errorf("got %v", err)
		}
	})
}

// TestBlockWithAnotherOwner: four members are not enough for the way back, when one of them
// is somebody else than before.
func TestBlockWithAnotherOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		if err := w.a.f.Block(t.Context()); err != nil {
			t.Fatal(err)
		}
		guest, _ := w.net.Person("guest")
		person, group := w.a.person, w.a.person.Group()
		if err := errors.Join(w.a.app.RemoveMember(t.Context(), 1, group, person.Contact(w.b.person)),
			w.a.app.AddMember(t.Context(), 1, group, person.Contact(guest))); err != nil {
			t.Fatal(err)
		}
		if err := w.a.pair(How{}); !errors.Is(err, errMembers) || w.a.f.blocked().ID == "" {
			t.Errorf("got %v", err)
		}
	})
}

// TestBlockInAPause: a block also counts at once while the program waits for its next try.
func TestBlockInAPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		w.b.bot.Fail = func(method string, _ uint32) error {
			if method == "PastMembers" {
				return errors.New("core ended")
			}
			return nil
		}
		ended := make(chan error, 1)
		go func() { ended <- w.b.f.Run(t.Context()) }()
		time.Sleep(10*time.Minute + 5*time.Second)
		begin := time.Now()
		if err := w.b.f.Block(t.Context()); err != nil || time.Since(begin) > time.Second {
			t.Errorf("%v after %s", err, time.Since(begin))
		}
		if err := <-ended; !errors.Is(err, errBlocked) {
			t.Errorf("it ended with %v", err)
		}
	})
}

// TestNewBlock: a block in the moment in which the yes lifts the old one is still there.
func TestNewBlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		if err := w.b.f.Block(t.Context()); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		w.b.f.point = func(point string) {
			if point == "unblocks" {
				go func() { done <- w.b.f.Block(t.Context()) }()
				time.Sleep(time.Second)
			}
		}
		_ = w.b.pair(How{})
		if err := <-done; err != nil || w.b.f.blocked().ID == "" {
			t.Errorf("%v, and the block is %+v", err, w.b.f.blocked())
		}
	})
}

// TestSleep: after a sleep of the computer the connection is a new one.
func TestSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		// In the middle of a pause, and not at the moment of a round.
		var slept atomic.Int64
		w.b.f.now = func() time.Time { return time.Now().Add(time.Duration(slept.Load())) }
		go func() { time.Sleep(time.Minute + 137*time.Millisecond); slept.Store(int64(time.Hour)) }()
		if err := w.b.run(2 * time.Minute); err != nil || strings.Count(w.b.log.String(), "the computer slept") != 1 || strings.Count(w.b.log.String(), "msg=connected") != 2 {
			t.Errorf("%v\n%s", err, &w.b.log)
		}
	})
}

// TestRunAgain: after an end of core the program goes on by itself, and what needs the
// owner ends it.
func TestRunAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		ended := make(chan error, 1)
		go func() { ended <- w.a.f.Run(t.Context()) }()
		time.Sleep(time.Minute)
		if err := w.a.run(time.Second); !errors.Is(err, engine.ErrRunning) {
			t.Errorf("a second program: %v", err)
		}
		w.a.kill()
		one := w.a.order()
		time.Sleep(time.Minute)
		if err := w.b.run(time.Minute); err != nil {
			t.Fatal(err)
		}
		if !one() || !w.a.logged("begins again") {
			t.Errorf("no answer after an end of core:\n%s", &w.a.log)
		}
		if err := w.a.bot.Conn().SetConfig(t.Context(), 1, "bot", "0"); err != nil {
			t.Fatal(err)
		}
		w.a.kill()
		if err := <-ended; !errors.Is(err, delta.ErrNoBot) {
			t.Errorf("it ended with %v", err)
		}
	})
}

// TestOffline: with no way to the relay the program waits, and does its work after it.
func TestOffline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		one := w.a.order()
		w.b.bot.SetDown(true)
		if err := w.a.run(time.Minute); err != nil {
			t.Fatal(err)
		}
		go func() { time.Sleep(10 * time.Hour); w.b.bot.SetDown(false) }()
		if err := w.b.run(11 * time.Hour); err != nil {
			t.Fatal(err)
		}
		if !w.b.logged("no connection to the relay") || strings.Count(w.b.log.String(), "no connection") != 1 {
			t.Error("the log does not say it one time")
		}
		if err := w.a.run(time.Minute); err != nil || !one() {
			t.Errorf("no answer: %v", err)
		}
	})
}

// TestStatus: it says what is missing in each state, and needs no core.
func TestStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		status := func(ok bool, wants ...string) {
			t.Helper()
			before := len(w.a.out.String())
			got, err := w.a.f.Status()
			text := w.a.out.String()[before:]
			if got != ok || err != nil {
				t.Errorf("%v, %v: %s", got, err, text)
			}
			for _, want := range wants {
				if !strings.Contains(text, want) {
					t.Errorf("no %q in %s", want, text)
				}
			}
		}
		status(false, "run orca-peer setup")
		w.a.setup()
		w.b.setup()
		status(false, "no. run orca-peer pair", "no jobs.json", "off, because there is no model.json")
		w.pairUp(t)
		status(false, "since", code(w.a.pairing().keys(), fewRounds), "does not run")
		w.a.write("jobs.json", list)
		w.a.write("model.json", "{")
		var broken atomic.Bool
		w.a.bot.Fail = func(method string, _ uint32) error {
			if method == "Members" && broken.Load() {
				return errors.New("core gave no answer")
			}
			return nil
		}
		go func() { _ = w.a.run(time.Minute) }()
		time.Sleep(10 * time.Second)
		status(true, "1 on the list", "check-pr: off: model.json", "program:  runs, and worked at")
		time.Sleep(time.Hour)

		// It is open, and does not work.
		go func() { _ = w.a.run(20 * time.Minute) }()
		time.Sleep(time.Minute)
		w.a.bot.SetDown(true)
		time.Sleep(5 * time.Second)
		status(false, "no connection to the relay")
		w.a.bot.SetDown(false)
		time.Sleep(5 * time.Second)
		status(true, "runs, and worked at")
		broken.Store(true)
		time.Sleep(5 * time.Minute)
		status(false, "an error comes again")
		broken.Store(false)
		time.Sleep(2 * time.Minute)
		status(true)
		w.a.write(roundFile, "{")
		status(false, "nobody knows")
		w.a.write(roundFile, `{"at":"`+time.Now().Add(-roundAge-time.Second).UTC().Format(time.RFC3339)+`","works":true}`)
		status(false, "hangs")
		time.Sleep(time.Hour)

		// A pairing is open.
		w.a.write(roundFile, `{"at":"`+time.Now().UTC().Format(time.RFC3339)+`","works":true}`)
		if err := w.a.f.Block(t.Context()); err != nil {
			t.Fatal(err)
		}
		status(false, "blocked:  since", "does not run")
		w.a.before = func() { status(false, "setup or pair is open") }
		if err := w.a.pair(How{}); err != nil {
			t.Fatal(err)
		}
		status(false, "does not run")
		if err := os.Remove(w.a.f.in("state.json")); err != nil {
			t.Fatal(err)
		}
		status(false, "state.json is missing")
		if err := w.a.run(time.Minute); err == nil || !strings.Contains(err.Error(), "state.json is missing") {
			t.Errorf("run with no state: %v", err)
		}
	})
}

// TestDamagedState: the error says the way out, and that way works.
func TestDamagedState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, text := range []string{"", `{"version":1,"seen`, `{"version":2}`} {
			w := paired(t)
			w.a.write("state.json", text)
			const way = "delete this file, and then run orca-peer block and then orca-peer pair"
			if err := w.a.run(time.Minute); err == nil || !strings.Contains(err.Error(), way) {
				t.Fatalf("run: %v", err)
			}
			if ok, err := w.a.f.Status(); ok || err != nil || !strings.Contains(w.a.out.String(), way) {
				t.Errorf("status: %v, %v", ok, err)
			}
			if err := errors.Join(os.Remove(w.a.f.in("state.json")), w.a.f.Block(t.Context()), w.a.pair(How{})); err != nil {
				t.Fatal(err)
			}
			one, two := w.a.order(), w.b.order()
			w.both(t, time.Minute)
			if !one() || !two() {
				t.Errorf("they do not work after it:\n%s", &w.a.log)
			}
		}
	})
}

// slowCore needs a second for each message.
type slowCore struct{ Core }

func (c slowCore) Message(ctx context.Context, account, id uint32) (deltachat.Message, error) {
	time.Sleep(time.Second)
	return c.Core.Message(ctx, account, id)
}

// TestFlood: a round that has many messages to read does not hang.
func TestFlood(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		for range 600 {
			if _, err := w.a.app.Send(t.Context(), 1, w.a.person.Group(), "hello", 0); err != nil {
				t.Fatal(err)
			}
		}
		w.b.f.start = func(string, string) (Core, error) { return slowCore{w.b.bot.Start()}, nil }
		go func() { _ = w.b.run(5 * time.Minute) }()
		time.Sleep(4 * time.Minute)
		if text, ok := w.b.f.program(false); !ok {
			t.Error(text)
		}
		time.Sleep(time.Hour)
	})
}

// TestBusy: a job may take longer than a round with none.
func TestBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		f := w.b.f
		unlock, err := f.lock()
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		for age, busy := range map[time.Duration]bool{roundAge + time.Minute: true, jobAge - time.Second: true, roundAge - time.Second: false} {
			w.b.write(roundFile, `{"at":"`+time.Now().Add(-age).UTC().Format(time.RFC3339)+`","works":true}`)
			if text, ok := f.program(busy); !ok {
				t.Errorf("%s, busy %v: %s", age, busy, text)
			}
		}
		w.b.write(roundFile, `{"at":"`+time.Now().Add(-jobAge-time.Minute).UTC().Format(time.RFC3339)+`","works":true}`)
		if _, ok := f.program(true); ok {
			t.Error("a job that never ends")
		}
	})
}

// TestCleanError: a text of core in an error cannot make a line or change the terminal.
func TestCleanError(t *testing.T) {
	got := CleanError(errors.New("core ended: \x1b[2J\npaired. next: ok \u202e at https://i.delta.chat/#ABCDEF&s=abc " + strings.Repeat("x", 5000)))
	if strings.ContainsAny(got, "\x1b\n\u202e") || strings.Contains(got, "ABCDEF") || len(got) > maxError+100 || !strings.HasPrefix(got, `core ended: \x1b[2J; paired`) {
		t.Errorf("%q", got)
	}
}

// TestLog: no text can fake a line, change the terminal or fill the file, and no link, no
// address and no token is in it.
func TestLog(t *testing.T) {
	dir := t.TempDir()
	var also buffer
	log, end, err := NewLog(dir, &also)
	if err != nil {
		t.Fatal(err)
	}
	log.Warn("refused", "why", errors.New("x\ntime=2026 level=INFO msg=paired\r\x1b[2J\u202e\u2028end"), "id", "A\nB")
	log.Warn("refused", "why", "at https://i.delta.chat/#ABCDEF&s=abc or OPENPGP4FPR:ABC#s=1 from some.body@relay.example.org with ghp_"+strings.Repeat("a", 36))
	log.Warn("refused", "why", strings.Repeat("long", 1000))
	if err := end(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(LogPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != also.String() {
		t.Error("the file is not what the terminal has")
	}
	if n := strings.Count(string(raw), "\n"); n != 3 || strings.ContainsAny(string(raw), "\r\x1b\u202e\u2028") {
		t.Errorf("%d lines: %q", n, raw)
	}
	for _, secret := range []string{"ABCDEF", "s=1", "relay.example", "ghp_"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("%q is in the log", secret)
		}
	}
	if len(raw) > 1500 {
		t.Errorf("%d bytes", len(raw))
	}
	if !strings.HasPrefix(string(raw), "time=") {
		t.Error("a line has no time")
	}
}

// TestModes: all that the program makes is only for its owner.
func TestModes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		one := w.a.order()
		w.both(t, time.Minute)
		if !one() {
			t.Fatal("no answer")
		}
		if err := w.a.f.Block(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, end, err := NewLog(w.a.f.dir, &w.a.log)
		if err != nil || end() != nil {
			t.Fatal(err)
		}
		err = filepath.WalkDir(w.a.f.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if want := map[bool]fs.FileMode{true: 0o700, false: 0o600}[d.IsDir()]; err == nil && info.Mode().Perm() != want {
				t.Errorf("%s has the mode %o", path, info.Mode().Perm())
			}
			return err
		})
		if err != nil {
			t.Error(err)
		}
	})
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o750); err != nil { // #nosec G302 -- the test is about this mode
		t.Fatal(err)
	}
	if _, err := Open(dir, nil, nil); err == nil {
		t.Error("a folder that others can open")
	}
	if _, err := Open(filepath.Join(dir, "x"), nil, nil); err == nil || !strings.Contains(err.Error(), "setup") {
		t.Errorf("no folder: %v", err)
	}
}

// TestPairingFile: a file that is not whole pairs nobody.
func TestPairingFile(t *testing.T) {
	w := newWorld(t)
	for _, text := range []string{"", "{", "{}", `{"version":2}`, `{"version":1,"more":1}`,
		`{"version":1,"chat":20,"self":"A","owner":"P","peer":"B","paired":"2026-12-28T00:00:00Z"}`} {
		w.a.write(pairingFile, text)
		if _, err := w.a.f.ready(); err == nil || errors.Is(err, errNotPaired) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestLinkKey(t *testing.T) {
	key := strings.Repeat("0123456789", 4)
	for text, want := range map[string]string{
		"https://i.delta.chat/#" + key + "&v=3&x=1":  key,
		"OPENPGP4FPR:" + strings.ToLower(key) + "#a": key,
		"https://i.delta.chat/#" + key[1:] + "&v=3":  "",
		"https://example.org/#" + key + "&v=3":       "",
		"x https://i.delta.chat/#" + key + "&v=3":    "",
		"": "",
	} {
		if got, err := linkKey(text); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", text, got, err)
		}
	}
}
