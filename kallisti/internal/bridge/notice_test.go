package bridge

import (
	"slices"
	"strconv"
	"testing"
	"time"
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

// Orca gives the newest 100 entries of a chat, and each tool call is one. The
// bridge does not say that there is no answer when it cannot see the question,
// and it does not post a text that can belong to another one.
func TestNoticeAfterALongTurn(t *testing.T) {
	t.Parallel()
	for tools, want := range map[int]string{98: "from the transcript", 99: sayUnread, 300: sayUnread} {
		t.Run(strconv.Itoa(tools), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "notice")
			w.set(func(o *orcaWorld) { o.State, o.Tools = "done", tools })
			w.begin(w.bridge(false))
			w.server.say(message(11, owner, "@kali long work"))
			w.expect(want)
			if want != sayUnread {
				return
			}
			w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, answerMail(1, "by mail")) })
			w.expect(want, "by mail")
		})
	}
}

// Without a mailbox no answer can come by mail, so the question is closed. A
// chat that works or waits for a person is not at its end.
func TestLostMailboxAfterALongTurn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ended, unsure bool
		want          []string
	}{
		"open":         {want: []string{sayUnread}},
		"told before":  {ended: true},
		"no clear one": {unsure: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "silent")
			w.set(func(o *orcaWorld) {
				o.Questions, o.Dead, o.State, o.Tools = []string{"x"}, []string{terminal}, "working", 150
			})
			sent := time.Now().Add(-2 * time.Minute)
			w.seed(func(s *state) {
				s.Late = []question{{Message: 11, User: owner, At: sent, Sent: sent, ID: "msg_q1", Chat: chatID, Ended: c.ended, Unsure: c.unsure}}
			})
			w.begin(w.asService())
			looks := func(what string) {
				t.Helper()
				n := len(w.calls("read"))
				w.eventually(what, func() bool { return len(w.calls("read")) >= n+3 })
				if got := w.server.texts(); len(got) != 0 || len(w.saved().Late) != 1 {
					t.Fatalf("%s: posted %q", what, got)
				}
			}
			looks("looks while the bot works")
			w.set(func(o *orcaWorld) { o.State, o.Approval = "", true })
			looks("looks while an approval is open")
			w.set(func(o *orcaWorld) { o.State, o.Approval = "done", false })
			w.eventually("closed", func() bool { return len(w.saved().Late) == 0 })
			w.expect(c.want...)
		})
	}
}

// A question that Orca just took can still be on its way to the chat.
func TestLostQuestionThatJustBegan(t *testing.T) {
	now := time.Now()
	b := &Bridge{unread: map[string]time.Time{"msg_1": now.Add(-time.Hour)}, store: &store{}}
	b.store.Open = &question{ID: "msg_1", Sent: now}
	if err := b.giveUp([]string{"msg_1"}); err != nil || b.store.Open == nil || len(b.store.Outbox) != 0 {
		t.Errorf("closed: %v, %+v", err, b.store.Outbox)
	}
}

// Orca gives no state while an approval is open, and the bot has not ended.
func TestNoticeWhileAnApprovalIsOpen(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "notice")
	w.set(func(o *orcaWorld) { o.Approval, o.NoText = true, true })
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali push it"))
	w.eventually("four looks at the chat", func() bool { return len(w.calls("read")) >= 4 })
	if got := w.server.texts(); len(got) != 0 {
		t.Fatalf("posted %q while the bot waits", got)
	}
	w.set(func(o *orcaWorld) { o.Approval, o.NoText, o.State = false, false, "done" })
	w.expect("from the transcript")
}
