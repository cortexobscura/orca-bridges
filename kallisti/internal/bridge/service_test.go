package bridge

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
)

// asService is a bridge as launchd runs it, which can make its own mailbox.
func (w *world) asService() *Bridge {
	w.cfg.Workspace = "/a/workspace"
	b := w.bridge(false)
	b.Service = true
	return b
}

func (w *world) made() []string {
	var made []string
	w.set(func(o *orcaWorld) { made = slices.Clone(o.Made) })
	return made
}

func TestServiceStartsBeforeOrca(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "offline")
	stop := w.begin(w.asService())
	w.server.say(message(11, owner, "@kali early"))
	w.expect(offlineNow)
	// Orca comes up, and the terminal of yesterday is gone.
	w.set(func(o *orcaWorld) { o.Mode, o.Dead = "answer", []string{terminal} })
	w.expect(offlineNow, "answer 1")
	w.server.say(message(12, owner, "@kali now"))
	w.expect(offlineNow, "answer 1", "answer 2")
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	// The next start uses the same mailbox.
	w.begin(w.asService())
	w.server.say(message(13, owner, "@kali later"))
	w.expect(offlineNow, "answer 1", "answer 2", "answer 3")
	if made := w.made(); len(made) != 1 {
		t.Errorf("%d terminals were made", len(made))
	}
}

func TestServiceMakesItsFirstMailbox(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.cfg.Terminal = ""
	w.begin(w.asService())
	w.server.say(message(11, owner, "@kali hello"))
	w.expect("answer 1")
	if made := w.made(); len(made) != 1 {
		t.Errorf("%d terminals were made", len(made))
	}
}

// Orca restarts while the bot has a question. Its answer finds no mailbox, so
// the bridge reads it from the chat, once, when the turn has ended.
func TestOrcaRestartsWithAnOpenQuestion(t *testing.T) {
	t.Parallel()
	for _, bridgeToo := range []bool{false, true} {
		name := "orca only"
		if bridgeToo {
			name = "bridge too"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "silent")
			stop := w.begin(w.asService())
			w.server.say(message(11, owner, "@kali long work"))
			w.eventually("the bot has it", func() bool { return len(w.questions()) == 1 })
			w.set(func(o *orcaWorld) { o.Mode = "offline" })
			w.eventually("the bridge sees it", func() bool { return strings.Contains(w.log.String(), "mail check failed") })
			if bridgeToo {
				if err := stop(); err != nil {
					t.Fatal(err)
				}
				w.begin(w.asService())
			}
			w.set(func(o *orcaWorld) { o.Mode, o.Dead, o.State = "answer", []string{terminal}, "working" })
			// After a second look, the result of the first one is in use.
			w.eventually("two looks at the chat", func() (seen bool) {
				w.set(func(o *orcaWorld) { seen = o.Reads >= 2 })
				return seen
			})
			if got := w.server.texts(); len(got) != 0 {
				t.Fatalf("posted %q while the bot works", got)
			}
			w.set(func(o *orcaWorld) { o.State = "done" })
			w.expect("from the transcript")
			w.server.say(message(12, owner, "@kali next"))
			w.expect("from the transcript", "answer 2")
			if q := w.questions(); len(q) != 2 {
				t.Errorf("the bot got %d questions", len(q))
			}
			if made := w.made(); len(made) != 1 {
				t.Errorf("%d terminals were made", len(made))
			}
		})
	}
}

// Mail that came before the mailbox closed is still there.
func TestAnswerInAClosedMailbox(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	stop := w.begin(w.asService())
	w.server.say(message(11, owner, "@kali hello"))
	w.eventually("sent", func() bool { s, err := loadState(w.cfg); return err == nil && s.Open != nil && s.Open.ID != "" })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	w.set(func(o *orcaWorld) {
		a := answerMail(1, "just in time")
		a.To, o.Mail, o.Dead = terminal, append(o.Mail, a), []string{terminal}
	})
	w.begin(w.asService())
	w.expect("just in time")
}

func TestMailboxThatCannotBeMade(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.set(func(o *orcaWorld) { o.Dead, o.NoWorkspace = []string{terminal}, true })
	b := w.asService()
	b.makeWait = 300 * time.Millisecond
	w.begin(b)
	w.server.say(message(11, owner, "@kali one"))
	w.expect(sayRefused)
	w.set(func(o *orcaWorld) { o.NoWorkspace = false })
	time.Sleep(b.makeWait)
	w.server.say(message(12, owner, "@kali two"))
	w.expect(sayRefused, "answer 1")
}

// Terminals that close at once must not fill Orca with tabs.
func TestMailboxesAreNotMadeInALoop(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.set(func(o *orcaWorld) { o.Dead = []string{terminal, madeTerminal(1), madeTerminal(2), madeTerminal(3)} })
	w.begin(w.asService())
	for i := range 3 {
		w.server.say(message(int64(11+i), owner, "@kali hello"))
	}
	w.expect(sayRefused, sayRefused, sayRefused)
	if made := w.made(); len(made) != 1 {
		t.Errorf("%d terminals were made in one minute", len(made))
	}
}

// Only a proof that the terminal is gone makes a new one.
func TestNoNewMailboxWithoutNeed(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.set(func(o *orcaWorld) { o.Dead = []string{terminal} })
	if err := w.bridge(true).Run(t.Context()); !orca.Gone(err) {
		t.Errorf("a dry run with a closed mailbox and no workspace: got %v", err)
	}
	w.cfg.Workspace = "/a/workspace"
	w.set(func(o *orcaWorld) { o.Dead, o.Mode = nil, "offline" })
	if err := w.bridge(false).Run(t.Context()); err == nil {
		t.Error("a start by hand accepts an orca that does not run")
	}
	if made := w.made(); len(made) != 0 {
		t.Error("an orca that does not run got a new terminal")
	}
}

// A dry run before the first start has no terminal yet. It looks at the
// workspace, and makes nothing.
func TestDryRunBeforeTheTerminalIsMade(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(w *world)
		want   string // the error, or "" when the dry run goes on
	}{
		"no terminal yet":    {func(w *world) { w.cfg.Terminal = "" }, ""},
		"a closed terminal":  {func(w *world) { w.set(func(o *orcaWorld) { o.Dead = []string{terminal} }) }, ""},
		"a slash at the end": {func(w *world) { w.cfg.Terminal, w.cfg.Workspace = "", "/a/workspace/" }, ""},
		"no such workspace":  {func(w *world) { w.cfg.Terminal = ""; w.set(func(o *orcaWorld) { o.NoWorkspace = true }) }, "no workspace at the path"},
		"a list that was cut": {func(w *world) {
			w.cfg.Terminal = ""
			w.set(func(o *orcaWorld) { o.NoWorkspace, o.Truncated = true, true })
		}, "did not list all"},
		"no orca": {func(w *world) { w.cfg.Terminal = ""; w.set(func(o *orcaWorld) { o.Mode = "offline" }) }, "runtime_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			w.cfg.Workspace = "/a/workspace"
			c.change(w)
			if c.want == "" {
				stop := w.begin(w.bridge(true))
				w.server.say(message(11, owner, "@kali hello"))
				w.eventually("the message in the log", func() bool { return strings.Contains(w.log.String(), "message=11") })
				stop()
				if !strings.Contains(w.log.String(), "a start without -dry-run makes one") {
					t.Errorf("no word on the terminal in\n%s", w.log)
				}
			} else {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				if err := w.bridge(true).Run(ctx); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("got %v, want %q", err, c.want)
				}
			}
			if made := w.made(); len(made) != 0 || len(w.questions()) != 0 || len(w.server.texts()) != 0 || len(w.server.reacts()) != 0 {
				t.Error("a dry run acted")
			}
			if _, err := os.Stat(w.cfg.StateFile); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a dry run wrote state: %v", err)
			}
		})
	}
}

func TestServiceWaitsForTheServer(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.server.setDown(502)
	b := w.asService()
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { done <- b.Run(ctx) }()
	w.eventually("some tries", func() bool { return strings.Count(w.log.String(), "server is not ready") > 2 })
	w.server.setDown(0)
	w.eventually("stream", func() bool { return w.server.open() > 0 })
	w.server.say(message(11, owner, "@kali hello"))
	w.expect("answer 1")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// A refused token does not get better.
	w.server.setDown(401)
	if err := w.asService().Run(t.Context()); !errors.As(err, new(Stop)) {
		t.Fatalf("got %v", err)
	}
}
