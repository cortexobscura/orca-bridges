package bridge

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/bottext"
	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/secret/secrettest"
)

// noted is a world in which the bot ends each turn with a note in its chat.
func noted(t *testing.T, note string) *world {
	t.Helper()
	w := channelWorld(t)
	w.orca.reply, w.orca.notice, w.orca.turn = nil, "the turn ended", orca.Turn{Found: true, Done: true, Text: note}
	return w
}

// afterNote waits until the question has its note and nothing holds the next one up.
func (w *world) afterNote() {
	w.t.Helper()
	w.until("the note is saved", func() bool {
		s := w.state()
		return s.Open == nil && len(s.Queue)+len(s.Outbox) == 0 && len(s.Late) == 1 && s.Late[0].Ended && s.Late[0].Noted != ""
	})
}

// As in a live log: the bot ends its turn with a note, and replies later.
func TestReplyAfterANote(t *testing.T) {
	hidden := secrettest.Secrets()["npm"]
	for name, c := range map[string]struct {
		note, reply string
		want        []string
	}{
		"a result":              {"i started", "the result", []string{"i started", "the result"}},
		"the same text":         {"it is done", " it is  done\n", []string{"it is done"}},
		"nothing to say":        {"i started", "NO_REPLY", []string{"i started"}},
		"the silent form":       {"i started", bottext.Silent, []string{"i started"}},
		"an empty one":          {"i started", " \n", []string{"i started"}},
		"a reaction":            {"i started", "KALI_REACT 👍", []string{"i started", "👍"}},
		"a secret":              {"i started", "it is " + hidden, []string{"i started", "it is " + secret.Removed}},
		"a note that is silent": {bottext.Silent, "the result", []string{"the result"}},
	} {
		for _, again := range []bool{false, true} {
			t.Run(fmt.Sprint(name, ", new start ", again), func(t *testing.T) {
				t.Parallel()
				w := noted(t, c.note)
				w.ready()
				w.room.write("alice", "one", true)
				w.afterNote()
				if again {
					_ = w.stop()
					w.ready()
				}
				w.orca.answer("msg_1", c.reply)
				w.until("the question is closed", func() bool { return len(w.state().Late) == 0 })
				w.aliceHas(c.want)
				// A second reply is dropped. The next question also reads all old mail again.
				w.orca.set(func() { w.orca.reply = func(int) string { return "next" } })
				w.orca.answer("msg_1", "once more")
				w.room.write("alice", "two", true)
				w.until("the next answer", func() bool { return strings.HasSuffix(w.room.got(), "next") })
				_ = w.stop()
				w.ready()
				w.room.write("alice", "three", true)
				w.until("one more answer", func() bool { return strings.Count(w.room.got(), "next") == 2 })
				w.aliceHas(append(c.want[:len(c.want):len(c.want)], "next", "next"))
				if log := w.log.String(); !strings.Contains(log, "another reply to an answered question") || strings.Contains(log, "the result") || strings.Contains(log, hidden) {
					t.Errorf("the log is\n%s", log)
				}
			})
		}
	}
}

// Two questions with one note, and the replies come in the other order.
func TestTwoNotes(t *testing.T) {
	t.Parallel()
	w := noted(t, "i work on both")
	w.ready()
	w.room.write("alice", "one", true)
	w.afterNote()
	w.room.ask(lab, "bob", "kali: two")
	w.until("two notes", func() bool { s := w.state(); return len(s.Late) == 2 && s.Open == nil && len(s.Outbox) == 0 })
	w.orca.answer("msg_2", "b")
	w.until("the second one", func() bool { return strings.HasSuffix(w.room.got(), "b") })
	w.orca.answer("msg_1", "a")
	w.until("the first one", func() bool { return strings.HasSuffix(w.room.got(), "a") })
	w.untilRoom("alice: i work on both", "#lab: bob: i work on both", "#lab: bob: b", "alice: a")
}

// A question with a note ends with no word, by its age or because too many wait. A
// question that has no answer yet never goes in its place.
func TestEndOfANote(t *testing.T) {
	now := time.Now()
	late := func(n int64, sent time.Time, note string) question {
		return question{N: n, Owner: "alice", At: sent, Question: mailbox.Question{Sent: sent, ID: fmt.Sprint("msg_", n), Chat: chatID, Mailbox: boxID, Ended: note != "", Noted: note}}
	}
	many := []question{}
	for n := range int64(mailbox.MaxLate + 1) {
		note := ""
		if n == 5 {
			note = "x"
		}
		many = append(many, late(n+1, now, note))
	}
	for name, c := range map[string]struct {
		late []question
		gone string
	}{
		"after a day": {[]question{late(1, now.Add(-mailbox.LateAge-time.Minute), "x"), late(2, now, "")}, "msg_1"},
		"too many":    {many, "msg_6"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.orca.gone = false
			w.save(state{Last: 30, Mailbox: boxID, Late: c.late})
			w.ready()
			w.until("it ends", func() bool { s := w.state(); return s.find(c.gone) == nil })
			w.orca.answer(c.gone, "too late")
			time.Sleep(50 * time.Millisecond)
			if s := w.state(); len(s.Late) != len(c.late)-1 || w.room.got() != "" {
				t.Errorf("%d are late, and it says %q", len(s.Late), w.room.got())
			}
			if name == "too many" {
				w.orca.answer("msg_1", "still good")
				w.until("the oldest one", func() bool { return strings.HasSuffix(w.room.got(), "still good") })
			}
		})
	}
}

// Nobody waits for a question with a note, so the status does not count it.
func TestStatusOfANote(t *testing.T) {
	t.Parallel()
	w := noted(t, "i started")
	w.ready()
	w.room.write("alice", "one", true)
	w.afterNote()
	if r, err := Look(w.cfg); err != nil || r.Open != 0 {
		open := r.Open
		t.Errorf("%d questions are open, %v", open, err)
	}
}

// ready starts a bridge and waits until it has read the history.
func (w *world) ready() {
	w.t.Helper()
	n := strings.Count(w.log.String(), "the history was read")
	w.start()
	w.until("the start", func() bool { return strings.Count(w.log.String(), "the history was read") > n })
}

func (w *world) aliceHas(texts []string) {
	w.t.Helper()
	var want []string
	for _, text := range texts {
		want = append(want, "alice: "+text)
	}
	w.untilRoom(want...)
}

// Who is no owner any more gets no reply, also when they have a note.
func TestNoteOfAnOldOwner(t *testing.T) {
	t.Parallel()
	w := channelWorld(t)
	w.orca.gone = false
	now := time.Now()
	sent := func(n int) mailbox.Question {
		return mailbox.Question{Sent: now, ID: fmt.Sprint("msg_", n), Chat: chatID, Mailbox: boxID, Ended: true, Noted: "x"}
	}
	w.save(state{Last: 3, Mailbox: boxID, Late: []question{{N: 1, Owner: "eve", At: now, Question: sent(1)}, {N: 2, Owner: "alice", Channel: "#other", At: now, Question: sent(2)}, {N: 3, Owner: "alice", Channel: lab, At: now, Question: sent(3)}}})
	w.orca.answer("msg_1", "for eve")
	w.orca.answer("msg_2", "for the other channel")
	w.orca.answer("msg_3", "for alice")
	w.ready()
	w.untilRoom("#lab: alice: for alice")
}
