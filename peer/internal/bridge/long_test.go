package bridge

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
)

// long is a text over the limit of the client, sent by the owner of a. b gets it when its
// core is online.
func (w *world) long(t *testing.T) {
	t.Helper()
	if _, err := w.a.app.Send(t.Context(), 1, w.a.person.Group(), strings.Repeat("a", deltachat.MaxLine+1), 0); err != nil {
		t.Fatal(err)
	}
}

// TestLongMessage: a member can cause one stop with it, and not more.
func TestLongMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		one, two := w.a.order(), w.b.order()
		w.long(t)
		w.both(t, time.Minute)
		if one() || two() {
			t.Fatal("they went on")
		}
		for _, s := range []*side{w.a, w.b} {
			why, stop, err := engine.Stopped(s.f.dir)
			if err != nil || !strings.Contains(why, "cannot be loaded") || s.logged("begins again") {
				t.Fatalf("%q, %v\n%s", why, err, &s.log)
			}
			if err := s.f.Allow(stop); err != nil {
				t.Fatal(err)
			}
		}
		w.both(t, time.Minute)
		if !one() || !two() || strings.Count(w.b.log.String(), "msg=stopped") != 1 {
			t.Errorf("they do not go on:\n%s", &w.b.log)
		}
	})
}

// TestLongMessageInPairing: it stops no way of pair, also when it came in the group before
// the yes, or is there when core starts.
func TestLongMessageInPairing(t *testing.T) {
	inBubble(t, "the way back", func(t *testing.T) {
		w := paired(t)
		w.long(t)
		if err := w.b.run(time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := w.b.f.Block(t.Context()); err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		if err := w.b.pair(How{}); err != nil || time.Since(begin) > time.Minute {
			t.Fatalf("%v after %s", err, time.Since(begin))
		}
		if err := w.a.f.Block(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := w.a.pair(How{}); err != nil {
			t.Fatal(err)
		}
		one, two := w.a.order(), w.b.order()
		w.both(t, time.Minute)
		if !one() || !two() {
			t.Errorf("they do not work after it:\n%s", &w.b.log)
		}
	})
	inBubble(t, "a new pairing", func(t *testing.T) {
		w := paired(t)
		w.long(t)
		w.both(t, time.Minute)
		w.a.to.set("")
		go func() {
			if err := w.a.pair(How{Fresh: true}); err != nil {
				t.Error(err)
			}
		}()
		if err := w.b.pair(How{Fresh: true, Join: true}); err != nil {
			t.Error(err)
		}
		synctest.Wait()
		time.Sleep(time.Minute)
		w.same(t)
	})
	inBubble(t, "before the yes", func(t *testing.T) {
		w := newWorld(t)
		w.a.setup()
		w.b.setup()
		// One more start of a comes after the message, so it looks for the peer again.
		sent := false
		w.a.f.point = func(point string) {
			if point == "withdrew the link" && !sent {
				sent = true
				time.Sleep(10 * time.Second)
				w.long(t)
			}
		}
		w.pairUp(t)
		if !sent {
			t.Error("there was no long message")
		}
	})
}

// TestManyLongMessages: they do not hold the way back, because no second look can help.
func TestManyLongMessages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		for range 100 {
			w.long(t)
		}
		if err := w.b.run(time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := w.b.f.Block(t.Context()); err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		if err := w.b.pair(How{}); err != nil || time.Since(begin) > 20*time.Second {
			t.Errorf("%v after %s", err, time.Since(begin))
		}
	})
}

// TestNoteOfCore: a note with no sender is a change, and the way back leaves it there.
func TestNoteOfCore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		w.b.bot.CoreNote(w.b.bot.Group())
		if err := w.b.run(time.Minute); err != nil {
			t.Fatal(err)
		}
		if why, _, err := engine.Stopped(w.b.f.dir); err != nil || why != "something in the group was changed" {
			t.Errorf("%q, %v", why, err)
		}
		if err := w.b.f.Block(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := w.b.pair(How{}); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(w.b.bot.Calls, "Delete") {
			t.Error("the note was deleted")
		}
	})
}

// TestTakenBack: an own message that cannot be read is not known to be ours, and does not
// go out after a block. When it cannot even be deleted, core never goes online.
func TestTakenBack(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		inBubble(t, map[bool]string{false: "deleted", true: "stuck"}[stuck], func(t *testing.T) {
			w := paired(t)
			w.b.order()
			w.b.bot.Fail = func(method string, _ uint32) error {
				if method == "Send" {
					w.b.bot.Cut()
				}
				return nil
			}
			if err := w.b.run(20 * time.Second); err != nil {
				t.Fatal(err)
			}
			if err := w.b.f.Block(t.Context()); err != nil {
				t.Fatal(err)
			}
			sent := len(w.b.bot.Sent)
			online := false
			w.b.bot.Fail = func(method string, _ uint32) error {
				online = online || method == "StartIO"
				if method == "Message" && !online || method == "Delete" && stuck {
					return &deltachat.RPCError{Code: -1, Message: "Failed to load"}
				}
				return nil
			}
			w.b.bot.SetDown(false)
			w.b.say = "no"
			err := w.b.pair(How{})
			if err == nil || errors.Is(err, errDamaged) != stuck || online == stuck {
				t.Errorf("%v, online: %v", err, online)
			}
			if len(w.b.bot.Sent) != sent {
				t.Errorf("it went out after the block: %q", w.b.bot.Sent[sent:])
			}
		})
	}
}
