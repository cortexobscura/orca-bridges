package bridge

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

// ends is the end of a turn of the bot, with this text in its chat and no mail.
func (w *sim) ends(text string, qs ...asked) {
	for _, q := range qs {
		w.turns[q.id] = orca.Turn{Found: true, Done: true, Text: text}
		w.post(q, orca.Message{ID: "msg_n" + q.id, From: "run:x", ThreadID: q.id, Body: "ended", Payload: fmt.Sprintf(`{"botRequestNotice":"%s"}`, q.id)})
	}
}

// As in a live log: the bot ends its turn with a note, and replies 14 minutes later.
func TestReplyAfterANote(t *testing.T) {
	t.Parallel()
	for what, c := range map[string]struct {
		note, reply string
		want        []string
	}{
		"a result":                   {"i started", "the result", []string{"i started", "the result"}},
		"the same text":              {"it is done", " it is  done\n", []string{"it is done"}},
		"nothing to say":             {"i started", "NO_REPLY", []string{"i started"}},
		"the silent form":            {"i started", silentForm, []string{"i started"}},
		"an empty one":               {"i started", " \n", []string{"i started"}},
		"a reaction":                 {"i started", "KALI_REACT 👍", []string{"i started", "👍"}},
		"a secret":                   {"i started", "it is the-own-token", []string{"i started", "it is [removed]"}},
		"the same text and a secret": {"it is the-own-token", "it is the-own-token", []string{"it is [removed]"}},
		"a note that is silent":      {silentForm, "the result", []string{"the result"}},
		"a note with no reply":       {"NO_REPLY", "the result", []string{"note: " + sayNothing, "the result"}},
	} {
		for _, again := range []bool{false, true} {
			w := newSim(t)
			event, q := w.asks("one")
			w.ends(c.note, q)
			w.works(time.Minute)
			note := c.want[:1]
			if c.note == silentForm {
				note = nil
			}
			w.wants(what+": the note", w.heard(), note...)
			if s := w.state; s.Open != nil || len(s.Late) != 1 || !s.Late[0].Ended || s.Late[0].Noted == "" {
				t.Fatalf("%s: the state is %+v", what, s)
			}
			if strings.Contains(string(w.disk), c.note) && c.note != "NO_REPLY" {
				t.Errorf("%s: the state has the text", what)
			}
			if again {
				w.begins()
			}
			w.works(14 * time.Minute)
			w.answer(q, c.reply)
			w.works(time.Minute)
			w.wants(what, w.heard(), c.want...)
			if last := w.got[len(w.got)-1]; last.Reply != event {
				t.Errorf("%s: it answers %q", what, last.Reply)
			}
			if len(w.state.Late) != 0 {
				t.Errorf("%s: the question is still there", what)
			}
			// a second reply is dropped, and old mail that is read again too.
			w.answer(q, "once more")
			w.asks("two")
			w.works(time.Minute)
			w.begins()
			w.works(2 * time.Minute)
			w.wants(what+", and a second reply", w.heard(), c.want...)
			if strings.Contains(w.log.String(), "the-own-token") || strings.Contains(w.log.String(), "the result") {
				t.Errorf("%s: the log has the text", what)
			}
		}
	}
}

// The process dies at each side of each effect, from the end of the turn to the reply.
func TestKilledAroundANote(t *testing.T) {
	t.Parallel()
	for at := 1; ; at++ {
		w := newSim(t)
		_, q := w.asks("one")
		w.works(5 * time.Second)
		w.in(time.Second, func() { w.ends("i started", q) })
		w.in(time.Minute, func() { w.answer(q, "the result") })
		begin := len(w.points)
		w.killAt = begin + at
		err := w.run(2 * time.Minute)
		if !w.dead {
			if err != nil || at < 10 {
				t.Errorf("%d places to die, and %v", at, err)
			}
			return
		}
		w.begins()
		w.works(3 * time.Minute)
		w.wants(fmt.Sprintf("after a kill at %d, %s", at, w.points[begin+at-1]), w.heard(), "i started", "the result")
		if len(w.state.Late) != 0 || w.state.Open != nil {
			t.Errorf("a kill at %d: the state is %+v", at, w.state)
		}
	}
}

// A question with a note waits for nothing: the next one goes at once, and nobody hears
// of a time limit or a fault.
func TestNoteHoldsNothingUp(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, one := w.asks("one")
	w.ends("i started", one)
	w.works(time.Minute)
	_, two := w.asks("two")
	w.answer(two, "two is easy")
	w.works(time.Minute)
	broken := fmt.Errorf("orca result has no messages field")
	w.fail["Wait"], w.fail["All"] = broken, broken
	w.works(2 * faultWait)
	clear(w.fail)
	w.works(lateAge - time.Hour)
	w.wants("for most of a day", w.heard(), "i started", "two is easy")
	if len(w.state.Late) != 1 {
		t.Fatal("the question ended too early")
	}
	w.works(2 * time.Hour)
	if len(w.state.Late) != 0 {
		t.Error("the question is there after a day")
	}
	w.answer(one, "too late")
	w.works(time.Minute)
	w.wants("after a day", w.heard(), "i started", "two is easy")
}

// It also takes no place from a question that has no answer yet.
func TestNoteAndTheLimitOfLateQuestions(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	for i := range maxLate + 1 {
		q := question{Question: mailbox.Question{Sent: w.clock, ID: fmt.Sprint("msg_", i), Chat: uuidOf(1), Mailbox: "term_x"}, Reply: fmt.Sprint("$", i)}
		if i == 5 {
			q.Ended, q.Noted = true, "x"
		}
		w.state.Late = append(w.state.Late, q)
	}
	w.expireQuestions(w.clock.Add(answerWait + time.Second))
	if len(w.state.Late) != maxLate || w.state.find("msg_5") != nil || len(w.state.Outbox) != 0 {
		t.Errorf("%d are late, and the outbox is %+v", len(w.state.Late), w.state.Outbox)
	}
}

// The bot takes two questions into one turn. Each reply answers its own message, also
// when the owner has deleted one of them.
func TestTwoNotesOfOneTurn(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	first, one := w.asks("one")
	w.works(answerWait)
	second, two := w.asks("two")
	w.ends("i work on both", one, two)
	w.works(time.Minute)
	w.batches = append(w.batches, matrix.Batch{Deleted: []string{first}})
	w.works(time.Minute)
	n := len(w.got)
	w.answer(two, "b")
	w.answer(one, "a")
	w.works(time.Minute)
	w.wants("the owner", w.heard(), "note: "+sayWaiting, "i work on both", "i work on both", "b", "a")
	if got := w.got[n:]; len(got) != 2 || got[0].Reply != second || got[1].Reply != first {
		t.Errorf("the replies are %+v", got)
	}
}

// A failed turn leaves half a text in the chat, which nobody gets. The late reply counts.
func TestNoNoteAfterAFailedTurn(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.turns[q.id] = orca.Turn{Found: true, Done: true, Text: "half"}
	w.post(q, orca.Message{ID: "msg_n", From: "run:x", ThreadID: q.id, Body: "The bot's turn failed: x", Payload: fmt.Sprintf(`{"botRequestNotice":"%s"}`, q.id)})
	w.works(time.Minute)
	if l := w.state.Late; len(l) != 1 || l[0].Noted != "" {
		t.Errorf("late: %+v", l)
	}
	w.answer(q, "after all")
	w.works(time.Minute)
	w.wants("the owner", w.heard(), "note: "+sayFailed, "after all")
}

// The mailbox is gone, and the notice was there before. Two parts of the bridge find the
// same text in the chat, and the owner gets it one time.
func TestOneNoteWithALostMailbox(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.works(2 * time.Minute)
	w.ends("in the chat", q)
	w.turns[q.id] = orca.Turn{Found: true, Working: true}
	w.works(3 * time.Second)
	w.turns[q.id] = orca.Turn{Found: true, Done: true, Text: "in the chat"}
	w.closed[q.box] = true
	w.works(10 * time.Minute)
	w.wants("the owner", w.heard(), "in the chat")
	if len(w.state.Late) != 0 {
		t.Errorf("no mail can come, but it waits: %+v", w.state.Late)
	}
	if strings.Contains(w.log.String(), "only in the chat") {
		t.Errorf("a warning about a text that was sent:\n%s", w.log.String())
	}
}

// The status does not say that the bot works, or that an answer is missing.
func TestStatusOfANote(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.ends("i started", q)
	w.works(time.Minute)
	var out strings.Builder
	w.state.report(func(name, format string, args ...any) { _, _ = fmt.Fprintf(&out, name+": "+format+"\n", args...) })
	if got := out.String(); strings.Contains(got, "question: ") || strings.Contains(got, "late: ") || !strings.Contains(got, "reply: one can still come to 1 question(s)") {
		t.Errorf("the status is\n%s", got)
	}
}
