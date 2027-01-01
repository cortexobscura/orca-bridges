package bridge

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const day = 24 * time.Hour

// A new account on a server that keeps nothing until the account asks for it. What came
// before is no question, and the owners hear that it is gone.
func TestTurnsTheArchiveOn(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.server.archive, w.server.prefs = nil, "never"
		w.server.write(alice, "too early")
		w.ready()
		w.server.write(alice, "x")
		w.untilGot("alice: "+sayMissed, "bob: "+sayMissed, "alice: answer 1")
		if w.orca.texts() != "x" || w.server.prefs != "always" {
			t.Errorf("the bot has %s, and the archive is %s", w.orca.texts(), w.server.prefs)
		}
		if n := strings.Count(w.server.wire.String(), `default="always"`); n != 1 {
			t.Errorf("turned on %d times", n)
		}
		// the question about the archive goes to no address, so it is for the own account.
		for line := range strings.Lines(w.server.wire.String()) {
			if strings.Contains(line, "prefs") && strings.Contains(line, " to=") {
				t.Error(line)
			}
		}
		// the next start says nothing more.
		_ = w.stop()
		w.ready()
		time.Sleep(time.Hour)
		w.untilGot("alice: "+sayMissed, "bob: "+sayMissed, "alice: answer 1")
	})
}

// Some servers turn the archive on when a client asks for it, and say that it was never off.
// Only an archive with nothing in it shows that.
func TestAnEmptyArchive(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.server.archive = nil
		w.ready()
		w.untilGot("alice: "+sayMissed, "bob: "+sayMissed)
	})
}

// Prosody never sends what came after the look and before the bot is online.
func TestRightBeforeOnline(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.server.early = "x"
		w.ready()
		time.Sleep(lookWait / 2)
		if w.orca.texts() != "x" {
			t.Errorf("the bot has %q", w.orca.texts())
		}
	})
}

// Somebody turns the archive off while the bridge is away. The bridge dies right after it
// turned it on, and the owners hear of it all the same, one time.
func TestArchiveGoesOff(t *testing.T) {
	for _, dies := range []bool{false, true} {
		t.Run(fmt.Sprint("dies ", dies), func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				w.ready()
				w.server.write(alice, "x")
				w.untilGot("alice: answer 1")
				_ = w.stop()
				var on atomic.Bool
				w.server.set(func() {
					w.server.prefs = "never"
					w.server.onEnable = func() { on.Store(true) }
				})
				w.server.write(alice, "lost")
				if dies {
					w.start(func(b *Bridge) {
						write := b.write
						b.write = func(path string, state any) error {
							if on.Load() {
								return errors.New("dead")
							}
							return write(path, state)
						}
					})
					time.Sleep(time.Minute)
					if err := w.stop(); err == nil || !on.Load() {
						t.Errorf("the bridge did not die: %v", err)
					}
				}
				w.ready()
				w.server.write(alice, "y")
				w.untilGot("alice: answer 1", "alice: "+sayMissed, "bob: "+sayMissed, "alice: answer 2")
				time.Sleep(time.Hour)
				w.untilGot("alice: answer 1", "alice: "+sayMissed, "bob: "+sayMissed, "alice: answer 2")
			})
		})
	}
}

// The fate of a part is not known, and the archive cannot tell it: it was off, or it does not
// go back to the send. "Not there" shows nothing then, so the part is not sent again.
func TestLookInAnArchiveThatForgot(t *testing.T) {
	for name, spoil := range map[string]func(w *world){
		"it was off":      func(w *world) { w.server.prefs = "never" },
		"it lost the day": func(w *world) { w.server.expire(0) },
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				w.save(state{Outbox: []answer{{N: 1, Owner: alice, Text: "one", At: time.Now(), Going: true, Part: &sending{ID: "the-id", Since: w.server.now()}}}})
				time.Sleep(time.Hour)
				spoil(w)
				w.ready()
				time.Sleep(time.Hour)
				if s := strings.Join(w.server.got(), "\n"); strings.Count(s, "one") != 0 || strings.Count(s, sayPart) != 1 {
					t.Errorf("the owners have %q", s)
				}
			})
		})
	}
}

// The server keeps 30 days. The place of the bridge is older than all that is there.
func TestAwayLongerThanTheArchive(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.ready()
		w.server.write(alice, "x")
		w.untilGot("alice: answer 1")
		_ = w.stop()
		time.Sleep(day)
		w.server.write(alice, "gone")
		time.Sleep(40 * day)
		w.server.expire(30 * day)
		w.server.write(alice, "new")
		w.ready()
		w.untilGot("alice: "+sayMissed, "bob: "+sayMissed, "alice: answer 2")
		if got := w.orca.texts(); strings.Contains(got, "gone") || strings.Count(got, "x") != 1 || strings.Count(got, "new") != 1 {
			t.Errorf("the bot has %s", got)
		}
	})
}

// A place that is old because nobody wrote is no gap: the bridge looked all the time. Also
// not after a crash, which saves nothing.
func TestQuietForLongerThanTheArchive(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.ready()
		w.server.write(alice, "x")
		w.untilGot("alice: answer 1")
		for range 8 {
			time.Sleep(day)
			w.server.expire(3 * day)
			w.server.stanza(mallory, "<body>zebra</body>")
		}
		kept := w.state()
		_ = w.stop()
		w.save(kept) // as a crash leaves it
		w.server.write(alice, "y")
		w.ready()
		w.untilGot("alice: answer 2")
	})
}
