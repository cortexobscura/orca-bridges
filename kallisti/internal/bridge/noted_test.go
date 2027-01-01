package bridge

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// noted waits until the question has its note and nothing holds the next one up.
func (w *world) noted() {
	w.t.Helper()
	w.eventually("the note is saved", func() bool {
		s := w.saved()
		return w.idle() && len(s.Late) == 1 && s.Late[0].Ended && s.Late[0].Noted != "" && s.Late[0].Text == ""
	})
}

// As in a live log of another bridge: the bot ends its turn with a note, and replies later.
func TestReplyAfterANote(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		note, reply string
		want        []string
		react       string
	}{
		"a result":              {"i started", "the result", []string{"i started", "the result"}, ""},
		"the same text":         {"it is done", " it is  done\n", []string{"it is done"}, ""},
		"nothing to say":        {"i started", "NO_REPLY", []string{"i started"}, ""},
		"the silent form":       {"i started", silentForm, []string{"i started"}, ""},
		"an empty one":          {"i started", " \n", []string{"i started"}, ""},
		"a reaction":            {"i started", reactForm + " 👍", []string{"i started"}, "11 👍"},
		"a secret":              {"i started", "it is " + goodPAT, []string{"i started", "it is " + removed}, ""},
		"a note that reacts":    {reactForm + " 👍", "the result", []string{"the result"}, "11 👍"},
		"the same reaction":     {reactForm + " 👍", reactForm + " 👍", nil, "11 👍"},
		"a note that is silent": {silentForm + " ", "the result", []string{sayNothing, "the result"}, ""},
	} {
		for _, again := range []bool{false, true} {
			t.Run(fmt.Sprint(name, ", new start ", again), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t, "notice")
				w.set(func(o *orcaWorld) { o.State, o.Text = "done", c.note })
				stop := w.begin(w.bridge(false))
				w.server.say(message(11, owner, "@kali work"))
				if c.note == silentForm+" " { // it counts as no answer, as before
					w.expect(sayNothing)
				} else {
					w.noted()
				}
				if again {
					if err := stop(); err != nil {
						t.Fatal(err)
					}
					stop = w.begin(w.bridge(false))
				}
				w.mail(mail{ID: "msg_late", From: "orca_session_id:" + chatID, Type: "status", Body: c.reply, Thread: "msg_q1", Payload: `{"requestId":"msg_q1","botAnswer":{}}`})
				w.eventually("the question is closed", func() bool { return len(w.saved().Late) == 0 })
				w.expect(c.want...)
				// A second reply is dropped, also when a new bridge reads all old mail again.
				w.mail(mail{ID: "msg_more", From: "orca_session_id:" + chatID, Type: "status", Body: "once more", Thread: "msg_q1", Payload: `{"requestId":"msg_q1","botAnswer":{}}`})
				if err := stop(); err != nil {
					t.Fatal(err)
				}
				w.mode("answer")
				w.begin(w.bridge(false))
				w.server.say(message(12, owner, "@kali next"))
				w.expect(append(slices.Clone(c.want), "answer 2")...)
				if r := slices.DeleteFunc(w.server.reacts(), func(r string) bool { return strings.HasSuffix(r, received) }); strings.Join(r, ",") != c.react {
					t.Errorf("reactions %q", r)
				}
				if got := w.replies(); slices.ContainsFunc(got[:len(got)-1], func(id int64) bool { return id != 11 }) {
					t.Errorf("replies to %v", got)
				}
				if log := w.log.String(); strings.Contains(log, "the result") || strings.Contains(log, goodPAT) {
					t.Errorf("the log is\n%s", log)
				}
			})
		}
	}
}

// The note is a reaction, and the reply comes while the server still works on it.
func TestReplyDuringTheReactionOfANote(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "notice")
	w.set(func(o *orcaWorld) { o.State, o.Text = "done", reactForm+" 👍" })
	began, end := make(chan struct{}, 10), make(chan struct{})
	w.front(func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/reactions") && len(w.server.reacts()) > 0 { // the first one is the receipt
			began <- struct{}{}
			<-end
		}
		return false
	})
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali work"))
	<-began
	w.mail(mail{ID: "msg_late", From: "orca_session_id:" + chatID, Type: "status", Body: "the result", Thread: "msg_q1", Payload: `{"requestId":"msg_q1","botAnswer":{}}`})
	w.eventually("the reply is read", func() (read bool) {
		w.set(func(o *orcaWorld) { read = len(o.Mail) > 0 && o.Mail[len(o.Mail)-1].WasRead })
		return read
	})
	close(end)
	w.expect("the result")
	w.eventually("the question is closed", func() bool { return len(w.saved().Late) == 0 })
}

// A note holds no other question up, and a reply finds its own message, also when that
// was deleted or edited.
func TestTwoNotes(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "notice")
	w.set(func(o *orcaWorld) { o.State, o.Text = "done", "i work on both" })
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali one"))
	w.noted()
	w.server.say(message(12, owner, "@kali two"))
	w.expect("i work on both", "i work on both")
	w.server.edit(12, "@kali not two")
	if _, open, _, err := Work(w.cfg); err != nil || open != 0 {
		t.Errorf("%d questions are open, %v", open, err)
	}
	w.mail(answerMail(2, "b"))
	w.expect("i work on both", "i work on both", "b")
	w.mail(answerMail(1, "a"))
	w.expect("i work on both", "i work on both", "b", "a")
	if got := w.replies(); !slices.Equal(got, []int64{11, 12, 12, 11}) {
		t.Errorf("replies to %v", got)
	}
}

// The first turn failed and the second one left a note. A reply to either one counts, and
// only the first of the two.
func TestReplyAfterANoteOfTheSecondAttempt(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "notice")
	w.asked1()
	w.set(func(o *orcaWorld) { o.State, o.Text = "done", "i started" })
	w.seed(func(s *state) { s.Queue = []question{failedOnce(owner, false)} })
	w.begin(w.bridge(false))
	w.expect("i started")
	w.mail(answerMail(1, "the disk"))
	w.expect("i started", "the disk")
	w.mail(answerMail(2, "the other disk"))
	w.mode("answer")
	w.server.say(message(12, owner, "@kali next"))
	w.expect("i started", "the disk", "answer 3")
}

// A question with a note ends with no word, by its age or because too many wait. It goes
// before one with no answer, also before one that nobody addressed to the bot.
func TestEndOfANote(t *testing.T) {
	t.Parallel()
	now := time.Now()
	late := func(n int, sent time.Time, note string) question {
		return question{Message: int64(100 + n), User: owner, At: sent, Sent: sent, ID: fmt.Sprint("msg_q", n), Chat: chatID, Ended: note != "", Noted: note, Unsure: n == 2}
	}
	var many []question
	for n := range maxLate + 1 {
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
		"after a day": {[]question{late(1, now.Add(-lateAge-time.Minute), "x"), late(3, now, "")}, "msg_q1"},
		"too many":    {many, "msg_q6"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "silent")
			w.seed(func(s *state) { s.Late = c.late })
			w.begin(w.bridge(false))
			w.eventually("it ends", func() bool { s := w.saved(); return s.find(c.gone) == nil })
			if s := w.saved(); len(s.Late) != len(c.late)-1 || len(s.Outbox) != 0 || len(w.server.texts()) != 0 {
				t.Errorf("%d are late, and it says %q", len(s.Late), w.server.texts())
			}
		})
	}
}

// The mailbox is gone, so no mail can come. The note goes out one time, and the question
// does not wait for a day.
func TestNoteWithALostMailbox(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	w.set(func(o *orcaWorld) { o.Questions, o.Dead, o.State = []string{"x"}, []string{terminal}, "done" })
	sent := time.Now().Add(-2 * time.Minute)
	w.seed(func(s *state) {
		s.Open = &question{Message: 11, User: owner, At: sent, Sent: sent, ID: "msg_q1", Chat: chatID}
	})
	w.begin(w.asService())
	w.expect("from the transcript")
	w.eventually("the question is closed", func() bool { return len(w.saved().Late) == 0 })
	w.stays(1, "from the transcript")
}
