package bridge

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/bottext"
	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/secret/secrettest"
)

// noted makes the bot end each turn with a note in its chat.
func (w *world) noted(note string) {
	w.orca.reply, w.orca.notice, w.orca.turn = nil, "the turn ended", orca.Turn{Found: true, Done: true, Text: note}
}

// afterNote waits until the question has its note and nothing holds the next one up.
func (w *world) afterNote() {
	w.t.Helper()
	w.until("the note is saved", func() bool {
		s := w.state()
		return s.Open == nil && len(s.Queue)+len(s.Outbox) == 0 && len(s.Late) == 1 && s.Late[0].Ended && s.Late[0].Noted != ""
	})
}

// As in a live log of another bridge: the bot ends its turn with a note, and replies 14
// minutes later.
func TestReplyAfterANote(t *testing.T) {
	hidden := secrettest.Secrets()["npm"]
	for name, c := range map[string]struct {
		note, reply string
		want        []string
	}{
		"a result":              {"i started", "the result", []string{"alice: i started", "alice: the result"}},
		"the same text":         {"it is done", " it is  done\n", []string{"alice: it is done"}},
		"nothing to say":        {"i started", "NO_REPLY", []string{"alice: i started"}},
		"the silent form":       {"i started", bottext.Silent, []string{"alice: i started"}},
		"an empty one":          {"i started", " \n", []string{"alice: i started"}},
		"a reaction":            {"i started", "KALI_REACT 👍", []string{"alice: i started", "alice: 👍"}},
		"a secret":              {"i started", "it is " + hidden, []string{"alice: i started", "alice: it is " + secret.Removed}},
		"a note that is silent": {bottext.Silent, "the result", []string{"alice: the result"}},
	} {
		for _, again := range []bool{false, true} {
			t.Run(fmt.Sprint(name, ", new start ", again), func(t *testing.T) {
				in(t, func(t *testing.T, w *world) {
					w.noted(c.note)
					w.ready()
					w.server.write(alice, "one")
					w.afterNote()
					if again {
						_ = w.stop()
						w.ready()
					}
					time.Sleep(14 * time.Minute)
					w.orca.answer("msg_1", c.reply)
					w.until("the question is closed", func() bool { return len(w.state().Late) == 0 })
					w.untilGot(c.want...)
					// A second reply is dropped. The next question also reads all old mail again.
					w.orca.set(func() { w.orca.reply = func(int) string { return "next" } })
					w.orca.answer("msg_1", "once more")
					w.server.write(alice, "two")
					want := append(slices.Clone(c.want), "alice: next")
					w.untilGot(want...)
					_ = w.stop()
					w.ready()
					w.server.write(alice, "three")
					w.untilGot(append(want, "alice: next")...)
					if log := w.log.String(); !strings.Contains(log, "another reply to an answered question") || strings.Contains(log, "the result") || strings.Contains(log, hidden) {
						t.Errorf("the log is\n%s", log)
					}
				})
			})
		}
	}
}

// Two owners get a note each, and the replies come in the other order.
func TestTwoNotes(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.noted("i work on both")
		w.ready()
		w.server.write(alice, "one")
		w.afterNote()
		w.server.write(bob, "two")
		w.untilGot("alice: i work on both", "bob: i work on both")
		w.orca.answer("msg_2", "b")
		w.untilGot("alice: i work on both", "bob: i work on both", "bob: b")
		w.orca.answer("msg_1", "a")
		w.untilGot("alice: i work on both", "bob: i work on both", "bob: b", "alice: a")
	})
}

// A question with a note ends with no word, by its age or because too many wait. A
// question that has no answer yet never goes in its place.
func TestEndOfANote(t *testing.T) {
	for name, gone := range map[string]string{"after a day": "msg_1", "too many": "msg_6"} {
		t.Run(name, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				now := time.Now()
				late := func(n int64, sent time.Time, note string) question {
					return question{N: n, Owner: alice, At: now, Question: mailbox.Question{Sent: sent, ID: fmt.Sprint("msg_", n), Chat: chatID, Mailbox: boxID, Ended: note != "", Noted: note}}
				}
				all := []question{late(1, now.Add(-mailbox.LateAge-time.Minute), "x"), late(2, now, "")}
				if name == "too many" {
					all = nil
					for n := range int64(mailbox.MaxLate + 1) {
						all = append(all, late(n+1, now, map[int64]string{5: "x"}[n]))
					}
				}
				w.orca.gone = false
				w.save(state{Last: 30, Mailbox: boxID, Late: all})
				w.ready()
				w.until("it ends", func() bool { s := w.state(); return s.find(gone) == nil })
				w.orca.answer(gone, "too late")
				time.Sleep(time.Minute)
				if n := len(w.state().Late); n != len(all)-1 {
					t.Errorf("%d are late", n)
				}
				w.untilGot()
				w.orca.answer("msg_2", "still good")
				w.untilGot("alice: still good")
			})
		})
	}
}

// Nobody waits for a question with a note, so the status does not count it.
func TestStatusOfANote(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.noted("i started")
		w.ready()
		w.server.write(alice, "one")
		w.afterNote()
		if r, err := Look(w.cfg); err != nil || r.Open != 0 {
			t.Errorf("%d questions are open, %v", r.Open, err)
		}
	})
}

// Who is no owner any more gets no late reply either.
func TestNoteOfAnOldOwner(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.noted("i started")
		w.ready()
		w.server.write(alice, "one")
		w.afterNote()
		_ = w.stop()
		w.cfg.Owners = []string{bob}
		w.ready()
		w.orca.answer("msg_1", "the result")
		time.Sleep(time.Minute)
		w.untilGot("alice: i started")
	})
}
