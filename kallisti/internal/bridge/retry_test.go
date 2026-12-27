package bridge

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// failedMail is Orca's word that a turn failed.
func failedMail(n int) mail {
	m := noticeMail(n)
	m.Body = "Kali's turn failed with an error. It ended without answering your question, so do it yourself or tell your owner that Kali couldn't take it."
	return m
}

func (w *world) mail(all ...mail) {
	w.t.Helper()
	w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, all...) })
}

// stays checks for a moment that nothing more is asked or posted.
func (w *world) stays(questions int, posts ...string) {
	w.t.Helper()
	time.Sleep(300 * time.Millisecond)
	if n := len(w.questions()); n != questions {
		w.t.Errorf("%d questions, want %d\n%s", n, questions, w.log)
	}
	if got := w.server.texts(); !slices.Equal(got, posts) {
		w.t.Errorf("posts %q, want %q\n%s", got, posts, w.log)
	}
}

// failedOnce is a question that waits for its second attempt.
func failedOnce(user uint32, unsure bool) question {
	now := time.Now()
	return question{Message: 11, User: user, Text: "what broke?", Unsure: unsure, At: now, Last: now, Sent: now, Failed: &attempt{ID: "msg_q1", Chat: chatID}}
}

// asked1 makes the fake orca know the first attempt.
func (w *world) asked1() {
	w.t.Helper()
	w.set(func(o *orcaWorld) { o.Questions, o.Chats = []string{"x"}, []string{chatID} })
}

func TestFailedTurnIsAskedAgain(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{"addressed": "@kali what broke?", "unaddressed": "what broke?"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := natural(t, "silent")
			w.set(func(o *orcaWorld) { o.State = "working" })
			stop := w.begin(w.bridge(false))
			w.server.say(message(11, owner, text))
			first := w.asked(1)
			w.mail(failedMail(1))
			w.eventually("looks at the chat", func() bool { return len(w.calls("read")) >= 3 })
			w.stays(1)
			w.set(func(o *orcaWorld) { o.State = "" })
			second := w.asked(2)
			if second.Text != first.Text || second.Clear != first.Clear {
				t.Errorf("asked %+v and then %+v", first, second)
			}
			if q := w.questions(); strings.Contains(q[0], retryInstructions) || !strings.Contains(q[1], retryInstructions) {
				t.Error("only the second question must say that it is a second attempt")
			}
			w.eventually("the second is sent", func() bool { q := w.saved(); return q.find("msg_q2") != nil })
			// The old notice is read again after a restart.
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			w.begin(w.bridge(false))
			w.stays(2)
			w.mail(answerMail(2, "the disk"))
			w.expect("the disk")
			w.eventually("closed", func() bool { return len(w.saved().Late) == 0 })
			if strings.Contains(w.log.String(), "stays silent") {
				t.Errorf("the bot did not choose to be silent:\n%s", w.log)
			}
		})
	}
}

// Orca continues a turn that stopped at a usage limit, so the question is not
// asked again. The bridge to Delta Chat takes such a turn as failed.
func TestUsageLimitIsNoFailure(t *testing.T) {
	t.Parallel()
	w := natural(t, "silent")
	w.set(func(o *orcaWorld) { o.State = "working" })
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali what broke?"))
	w.asked(1)
	m := noticeMail(1)
	m.Body = "Kali's turn failed: a limit. Your question hasn't been handled yet; Kali continues on its own when the limit resets, so don't redo it."
	w.mail(m)
	w.logs(1, "orca says that a turn ended with no answer")
	if log := w.log.String(); !strings.Contains(log, "failed=false") {
		t.Errorf("log:\n%s", log)
	}
	w.stays(1)
	w.mail(answerMail(1, "the disk"))
	w.expect("the disk")
	w.stays(1, "the disk")
}

func TestSecondTurnFailsToo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		user   uint32
		unsure bool
		want   []string
	}{
		"addressed":         {owner, false, []string{sayFailed}},
		"unaddressed owner": {owner, true, []string{sayFailed}},
		"member":            {member, true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := withMember(t, "silent")
			w.cfg.Unaddressed = true
			w.set(func(o *orcaWorld) { o.Questions, o.Chats = []string{"x", "y"}, []string{chatID} })
			q := failedOnce(c.user, c.unsure)
			q.ID, q.Chat, q.Text = "msg_q2", chatID, ""
			w.seed(func(s *state) { s.Late = []question{q} })
			w.begin(w.bridge(false))
			w.mail(failedMail(2))
			w.eventually("the end", func() bool { l := w.saved().Late; return len(l) == 1 && l[0].Ended })
			w.expect(c.want...)
			w.stays(2, c.want...)
			w.mail(answerMail(1, "the disk"))
			w.expect(append(slices.Clone(c.want), "the disk")...)
			w.mail(answerMail(2, "the disk again"))
			w.stays(2, append(slices.Clone(c.want), "the disk")...)
		})
	}
}

// A question from an earlier run of a member, or of one who is no owner now,
// does not go to the bot a second time.
func TestFailedTurnOfAMember(t *testing.T) {
	t.Parallel()
	w := withMember(t, "silent")
	w.cfg.Unaddressed = true
	w.asked1()
	q := failedOnce(member, true)
	q.ID, q.Chat, q.Failed = "msg_q1", chatID, nil
	w.seed(func(s *state) { s.Late = []question{q} })
	w.begin(w.bridge(false))
	w.mail(failedMail(1))
	w.logs(1, "question refused")
	w.stays(1)
}

// The first attempt can still be answered. The channel gets one answer.
func TestAnswerToTheFirstAttempt(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{"text": "the disk", "reaction": reactForm + " ✅", "silent": silentForm} {
		var posts, reacts []string
		switch name {
		case "text":
			posts = []string{answer}
		case "reaction":
			reacts = []string{"11 ✅"}
		}
		check := func(t *testing.T, w *world, questions int) {
			t.Helper()
			w.eventually("closed", func() bool { s := w.saved(); return w.idle() && s.find("msg_q1") == nil })
			w.mail(answerMail(2, "a second answer"))
			w.stays(questions, posts...)
			if got := w.server.reacts(); !slices.Equal(got, reacts) {
				t.Errorf("reactions %q", got)
			}
		}
		t.Run(name+" before the second", func(t *testing.T) {
			t.Parallel()
			w := natural(t, "silent")
			w.asked1()
			// The first look at the chats is the check at the start.
			w.steps("chats", step{}, step{Until: "looked"})
			w.seed(func(s *state) { s.Queue = []question{failedOnce(owner, true)} })
			w.begin(w.bridge(false))
			w.eventually("the look before the send", func() bool { return len(w.calls("chats")) == 2 })
			w.mail(answerMail(1, answer))
			w.eventually("the answer", func() bool { s := w.saved(); return s.find("msg_q1") == nil })
			w.release("looked")
			check(t, w, 1)
		})
		t.Run(name+" during the send", func(t *testing.T) {
			t.Parallel()
			w := natural(t, "silent")
			w.asked1()
			w.steps("send", step{Until: "sent"})
			q := failedOnce(owner, true)
			w.seed(func(s *state) { s.Queue = []question{q} })
			w.begin(w.bridge(false))
			w.asked(2)
			// One check can still run from before the send. The next ones must
			// not wait for its end.
			n := len(w.calls("wait"))
			w.eventually("mail checks during the send", func() bool { return len(w.calls("wait")) >= n+2 })
			w.mail(answerMail(1, answer))
			w.eventually("the answer", func() bool { return strings.Contains(w.log.String(), "answer") && w.saved().Open == nil })
			if strings.Contains(w.log.String(), "question sent") {
				t.Error("the answer waited for the end of the send")
			}
			w.release("sent")
			w.logs(1, "question sent")
			check(t, w, 2)
		})
		t.Run(name+" after the send", func(t *testing.T) {
			t.Parallel()
			w := natural(t, "silent")
			w.asked1()
			w.seed(func(s *state) { s.Queue = []question{failedOnce(owner, true)} })
			w.begin(w.bridge(false))
			w.logs(1, "question sent")
			w.mail(answerMail(1, answer))
			check(t, w, 2)
		})
	}
}

// The state has each step, so a restart asks one time and not two times.
func TestRestartBeforeTheSecondAttempt(t *testing.T) {
	t.Parallel()
	t.Run("the notice was read", func(t *testing.T) {
		t.Parallel()
		w := natural(t, "silent")
		w.set(func(o *orcaWorld) { o.State = "working" })
		stop := w.begin(w.bridge(false))
		w.server.say(message(11, owner, "what broke?"))
		w.asked(1)
		w.mail(failedMail(1))
		w.seen()
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		w.set(func(o *orcaWorld) { o.State = "" })
		w.begin(w.bridge(false))
		w.asked(2)
		w.stays(2)
	})
	t.Run("it waits in the queue", func(t *testing.T) {
		t.Parallel()
		w := natural(t, "answer")
		w.asked1()
		w.mail(failedMail(1))
		w.seed(func(s *state) { s.Queue = []question{failedOnce(owner, true)} })
		w.begin(w.bridge(false))
		w.expect("answer 2")
		w.stays(2, "answer 2")
	})
	t.Run("the send was cut", func(t *testing.T) {
		t.Parallel()
		w := natural(t, "answer")
		w.asked1()
		q := failedOnce(owner, true)
		w.seed(func(s *state) { s.Open = &q })
		w.begin(w.bridge(false))
		w.expect(sayUnknown)
		w.stays(1, sayUnknown)
		w.mail(answerMail(1, "the disk"))
		w.expect(sayUnknown, "the disk")
	})
}

// A state from before the retry has no text of a question that was sent.
func TestFailedTurnWithAnOldState(t *testing.T) {
	t.Parallel()
	w := natural(t, "silent")
	w.asked1()
	w.seed(func(*state) {})
	now := time.Now().Format(time.RFC3339Nano)
	old := `{"version":1,"server":"` + w.cfg.Server + `","channel_id":7,"started":true,"floor":0,"late":[` +
		`{"message_id":11,"user_id":1001,"unaddressed":true,"at":"` + now + `","sent":"` + now + `","question_id":"msg_q1","chat_id":"` + chatID + `"}]}`
	if err := os.WriteFile(w.cfg.StateFile, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	w.begin(w.bridge(false))
	w.mail(failedMail(1))
	w.expect(sayFailed)
	w.stays(1, sayFailed)
}

// Orca is offline: the second attempt waits, and starts no outage of its own.
func TestNoSecondAttemptInAnOutage(t *testing.T) {
	t.Parallel()
	for name, at := range map[string]string{"before the send": "show", "at the send": "send"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := natural(t, "answer")
			w.asked1()
			offline := refusal("runtime_unavailable", `"requestSent":false`)
			w.steps(at, offline, offline, offline)
			w.seed(func(s *state) { s.Queue = []question{failedOnce(owner, true)} })
			w.begin(w.asService())
			w.expect("answer 2")
			w.stays(2, "answer 2")
			if strings.Contains(w.log.String(), "orca is offline") {
				t.Error("the second attempt started an outage")
			}
		})
	}
	t.Run("too old after it", func(t *testing.T) {
		t.Parallel()
		w := natural(t, "answer")
		w.asked1()
		q := failedOnce(owner, true)
		q.At = q.At.Add(-w.cfg.Limits.missedAge() - time.Minute)
		w.seed(func(s *state) { s.Queue = []question{q} })
		w.begin(w.bridge(false))
		w.expect(sayFailed)
		w.stays(1, sayFailed)
	})
	t.Run("with messages that wait", func(t *testing.T) {
		t.Parallel()
		w := natural(t, "offline")
		w.asked1()
		w.seed(func(s *state) { s.Queue = []question{failedOnce(owner, true)} })
		w.begin(w.asService())
		w.server.say(message(12, owner, "@kali are you there?"))
		w.held(1)
		w.mode("answer")
		w.expect(offlineNow, "answer 2", "answer 3")
		if q := w.questions(); !strings.Contains(q[1], "are you there?") || !strings.Contains(q[2], retryInstructions) {
			t.Errorf("got %q", q[1:])
		}
	})
}

// The messages of an outage are asked again together.
func TestFailedCatchUp(t *testing.T) {
	t.Parallel()
	w := natural(t, "offline")
	w.begin(w.asService())
	w.server.say(message(11, owner, "anyone here?"))
	w.held(1)
	w.server.say(message(12, owner, "@kali what broke?"))
	w.held(2)
	w.mode("silent")
	w.asked(1)
	w.mail(failedMail(1))
	if _, texts := w.caughtUp(2); !slices.Equal(texts, []string{"anyone here?", "what broke?"}) {
		t.Errorf("got %q", texts)
	}
	w.mail(answerMail(2, "the disk"))
	w.expect(offlineNow, "the disk")
}
