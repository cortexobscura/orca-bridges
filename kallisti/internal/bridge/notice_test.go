package bridge

import (
	"slices"
	"strconv"
	"testing"
)

// noticeMail is Orca's word that a turn ended with no answer. Orca sends it from
// the run of the chat, and only one time for each question.
func noticeMail(n int) mail {
	id := "msg_q" + strconv.Itoa(n)
	return mail{ID: "msg_n" + strconv.Itoa(n), From: "run:run_1", Type: "status", Body: "the bot ended its turn without answering", Thread: id, Payload: `{"botRequestNotice":"` + id + `"}`}
}

// seen waits until the bridge has all mail and asked for more.
func (w *world) seen() {
	w.t.Helper()
	w.eventually("the mail is read", func() (read bool) {
		w.set(func(o *orcaWorld) {
			read = !slices.ContainsFunc(o.Mail, func(m mail) bool { return !m.WasRead })
		})
		return read
	})
	n := len(w.calls("wait"))
	w.eventually("the next look for mail", func() bool { return len(w.calls("wait")) > n })
}

// As on 2026-12-26: Orca gives two more questions to a turn that runs, and says
// that the turn of the first one ended. The bot answers all three later.
func TestNoticeBeforeTheAnswersOfOneTurn(t *testing.T) {
	t.Parallel()
	w := natural(t, "silent")
	stop := w.begin(w.bridge(false))
	for i, text := range []string{"back?", "did you get it?", "what did you miss?"} {
		w.server.say(message(int64(11+i), owner, text))
		w.asked(i + 1)
	}
	w.set(func(o *orcaWorld) { o.State, o.Mail = "working", append(o.Mail, noticeMail(1)) })
	w.seen()
	// Nothing about the notice is lost in a restart.
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	w.begin(w.bridge(false))
	w.set(func(o *orcaWorld) {
		o.Mail = append(o.Mail, answerMail(1, reactForm+" ✅"), answerMail(2, reactForm+" 👍"), answerMail(3, "nothing"))
	})
	w.expect("nothing")
	w.eventually("both reactions", func() bool { return len(w.server.reacts()) == 2 })
	if r := w.server.reacts(); !slices.Contains(r, "11 ✅") || !slices.Contains(r, "12 👍") {
		t.Errorf("reactions %q", r)
	}
	w.eventually("settled", w.settled)
}

// While the chat works, a notice is not the end of a clear question.
func TestNoticeWhileTheBotWorks(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	w.set(func(o *orcaWorld) { o.State = "working" })
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali what broke?"))
	w.asked(1)
	w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, noticeMail(1)) })
	w.eventually("three looks at the chat", func() bool { return len(w.calls("read")) >= 3 })
	if got := w.server.texts(); len(got) != 0 {
		t.Fatalf("posted %q while the bot works", got)
	}
	w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, answerMail(1, "nothing broke")) })
	w.expect("nothing broke")
}

// Orca takes an answer after its notice too, so the bridge does. A restart does
// not say a second time that there is none.
func TestAnswerAfterTheTurnEnded(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	w.set(func(o *orcaWorld) { o.State, o.NoText = "done", true })
	stop := w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali what broke?"))
	w.asked(1)
	w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, noticeMail(1)) })
	w.expect(sayNothing)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, open, _, err := Work(w.cfg); err != nil || open != 0 {
		t.Errorf("%d open questions, %v", open, err)
	}
	w.begin(w.bridge(false))
	w.set(func(o *orcaWorld) { o.Mode = "answer" })
	w.server.say(message(12, owner, "@kali and now?"))
	w.expect(sayNothing, "answer 2")
	w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, answerMail(1, "the disk")) })
	w.expect(sayNothing, "answer 2", "the disk")
	w.eventually("settled", func() bool { return len(w.saved().Late) == 0 })
}
