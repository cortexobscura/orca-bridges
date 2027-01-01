package bridge

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
)

// ends is the end of a turn of the bot, with this text in its chat and no mail.
func (o *fakeOrca) ends(text string, qs ...asked) {
	for _, q := range qs {
		o.change(func() { o.turns[q.id] = orca.Turn{Found: true, Done: true, Text: text} })
		o.post(q, orca.Message{ID: "msg_n" + q.id, From: "orca_session_id:" + q.chat, ThreadID: q.id, Payload: `{"botRequestNotice":"` + q.id + `"}`})
	}
}

// As in a live log of another bridge: the bot ends its turn with a note, and replies 14
// minutes later. The bridge starts again in between.
func TestReplyAfterANote(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		note, reply string
		want        []string
		emoji       string
	}{
		"a result":              {"i started", "the result", []string{"i started", "the result"}, ""},
		"the same text":         {"it is done", " it is  done\n", []string{"it is done"}, ""},
		"nothing to say":        {"i started", "NO_REPLY", []string{"i started"}, ""},
		"the silent form":       {"i started", silentForm, []string{"i started"}, ""},
		"an empty one":          {"i started", " \n", []string{"i started"}, ""},
		"a reaction":            {"i started", "KALI_REACT 👍", []string{"i started"}, "👍"},
		"a secret":              {"i started", "it is " + goodPAT, []string{"i started", "it is " + removed}, ""},
		"a note that is silent": {silentForm, "the result", []string{"the result"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			talk(t, func(t *testing.T, x *fixture) {
				var id uint32
				x.orca.reply = nil
				x.ok(t, func() {
					id = x.says("one")
					nap(10 * time.Second)
					x.orca.ends(c.note, x.orca.questions[0])
					nap(time.Minute)
				})
				if s := x.saved(t); s.Open != nil || len(s.Late) != 1 || !s.Late[0].Ended || s.Late[0].Noted == "" || len(s.Outbox) != 0 {
					t.Fatalf("the state is %+v", s)
				}
				nap(14 * time.Minute)
				x.ok(t, func() {
					x.orca.answer(x.orca.questions[0], c.reply)
					nap(time.Minute)
					equal(t, "the phone", x.phone(), c.want)
					x.change(func(d *database) {
						if got := d.emoji[id]; got != c.emoji && c.emoji != "" {
							t.Errorf("the reaction is %q", got)
						}
					})
					equal(t, "the number of late questions", len(x.saved(t).Late), 0)
					// A second reply is dropped, and the next question reads all old mail again.
					x.orca.post(x.orca.questions[0], orca.Message{ID: "msg_b", From: "orca_session_id:" + x.orca.questions[0].chat, ThreadID: "msg_q1", Body: "once more", Payload: `{"requestId":"msg_q1","botAnswer":{}}`})
					x.says("two")
					nap(time.Minute)
				})
				x.ok(t, func() { nap(time.Minute) })
				equal(t, "the phone at the end", x.phone(), c.want)
				if log := x.log.String(); strings.Contains(log, "the result") || strings.Contains(log, goodPAT) {
					t.Errorf("the log is %s", log)
				}
			})
		})
	}
}

// Two questions in one turn, and the owner deletes the first one. Each reply still comes.
// A question with a note holds nothing up, and ends after a day with no word.
func TestNoteHoldsNothingUp(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.orca.reply = nil
		x.ok(t, func() {
			first := x.says("one")
			nap(11 * time.Minute)
			x.says("two")
			nap(time.Minute)
			x.orca.ends("i work on both", x.orca.questions...)
			nap(time.Minute)
			x.says("three")
			nap(time.Minute)
			equal(t, "the questions", x.questions(t), [][]string{{"one"}, {"two"}, {"three"}})
			x.orca.answer(x.orca.questions[2], "c")
			x.change(func(d *database) { d.erase(first) })
			x.orca.answer(x.orca.questions[0], "a")
			nap(time.Minute)
			equal(t, "the phone", x.phone(), []string{sayWaiting, "i work on both", "i work on both", "c", "a"})
			broken := fmt.Errorf("orca result has no messages field")
			x.orca.change(func() { x.orca.fail["Wait"], x.orca.fail["All"] = broken, broken })
			nap(2 * faultWait)
			x.orca.change(func() { clear(x.orca.fail) })
			nap(22 * time.Hour)
			equal(t, "the number of late questions", len(x.saved(t).Late), 1)
			nap(3 * time.Hour)
			equal(t, "the number of late questions after a day", len(x.saved(t).Late), 0)
			x.orca.answer(x.orca.questions[1], "too late")
			nap(time.Minute)
		})
		equal(t, "the phone at the end", x.phone(), []string{sayWaiting, "i work on both", "i work on both", "c", "a"})
	})
}

// It takes no place from a question that has no answer yet.
func TestNoteAndTheLimitOfLateQuestions(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.edit(t, func(s *state) {
			for i := range maxLate + 1 {
				q := question{Reply: 20, Question: mailbox.Question{Sent: time.Now(), ID: fmt.Sprint("msg_", i), Chat: uuidOf(1), Mailbox: "term_x"}}
				if i == 5 {
					q.Ended, q.Noted = true, "x"
				}
				s.Late = append(s.Late, q)
			}
		})
		x.ok(t, func() { nap(30 * time.Second) })
		s := x.saved(t)
		if len(s.Late) != maxLate || s.find("msg_5") != nil || len(x.phone()) != 0 {
			t.Errorf("%d are late, and the phone has %q", len(s.Late), x.phone())
		}
	})
}

// The mailbox is gone, and the notice was there before. Two parts of the bridge find the
// same text in the chat, and the owner gets it one time.
func TestOneNoteWithALostMailbox(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.orca.reply = nil
		x.ok(t, func() {
			x.says("one")
			nap(2 * time.Minute)
			q := x.orca.questions[0]
			x.orca.ends("in the chat", q)
			x.orca.change(func() { x.orca.turns[q.id] = orca.Turn{Found: true, Working: true} })
			nap(3 * time.Second)
			x.orca.change(func() {
				x.orca.turns[q.id] = orca.Turn{Found: true, Done: true, Text: "in the chat"}
				x.orca.open[q.box] = false
			})
			nap(10 * time.Minute)
		})
		equal(t, "the phone", x.phone(), []string{"in the chat"})
		if s := x.saved(t); len(s.Late) != 0 || s.Open != nil {
			t.Errorf("the state is %+v", s)
		}
		if log := x.log.String(); strings.Contains(log, "only in the chat") {
			t.Errorf("the log is %s", log)
		}
	})
}

// The bridge stops and starts many times, from the end of the turn to the reply.
func TestStopsAroundANote(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.orca.reply = nil
		x.ok(t, func() { x.says("one"); nap(10 * time.Second) })
		x.orca.ends("i started", x.orca.questions[0])
		// a stop after each of these times loses nothing and repeats nothing
		for range 12 {
			x.ok(t, func() { nap(2 * time.Second) })
		}
		x.ok(t, func() { nap(time.Minute) })
		x.orca.answer(x.orca.questions[0], "the result")
		for range 5 {
			x.ok(t, func() { nap(300 * time.Millisecond) })
		}
		x.ok(t, func() { nap(time.Minute) })
		if got := x.phone(); !slices.Equal(got, []string{"i started", "the result"}) {
			t.Errorf("the phone has %q", got)
		}
	})
}
