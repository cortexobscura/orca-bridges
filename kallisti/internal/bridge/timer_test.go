package bridge

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// slow gives a bridge the real relation of its waits, at a tenth of their time.
func (w *world) slow() *Bridge {
	b := w.bridge(false)
	b.tick, b.retryMin, b.retryMax = 100*time.Millisecond, 100*time.Millisecond, 6*time.Second
	return b
}

// soon waits for a post that must not wait for a pause of 60 seconds in real
// times, which is 6 here. The right pause is 1.5 at most.
func (w *world) soon(text string) {
	w.t.Helper()
	begin := time.Now()
	w.eventually(text, func() bool { return slices.Contains(w.server.texts(), text) })
	// The fake programs need some time too.
	if took := time.Since(begin); took > 4*time.Second {
		w.t.Errorf("%q was there and needed %v\n%s", text, took, w.log)
	}
}

func TestAnswerAfterALongOutageIsNotHeld(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	b := w.slow()
	b.checkFails = 10 // Orca was away for minutes.
	w.seed(func(s *state) {
		now := time.Now()
		s.Open = &question{Message: 11, User: owner, At: now, Sent: now, ID: "msg_q1", Chat: chatID, Mailbox: terminal}
	})
	w.asked1()
	w.mode("offline")
	b.Service = true
	w.begin(b)
	w.logs(1, "mail check failed")
	w.mode("silent")
	w.mail(answerMail(1, "the result"))
	w.soon("the result")
}

const oldBox = "term_00000000-0000-4000-8000-0000000000aa"

// lateFromOldBox leaves only a question of a mailbox that is gone.
func (w *world) lateFromOldBox() {
	w.t.Helper()
	w.set(func(o *orcaWorld) { o.Dead, o.State, o.Chats = []string{oldBox}, "working", []string{chatID} })
	w.seed(func(s *state) {
		now := time.Now()
		s.Bot, s.Chat = botID, chatID
		s.Late = []question{{Message: 5, User: owner, ID: "msg_old", Chat: chatID, Mailbox: oldBox, At: now, Sent: now}}
	})
}

func TestAnswerAfterAReplacedMailboxIsNotHeld(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.lateFromOldBox()
	w.begin(w.slow())
	w.eventually("the look at the old mailbox", func() bool { return w.reads() > 0 })
	time.Sleep(200 * time.Millisecond) // Its end sets the long pause.
	w.server.say(message(11, owner, "@kali hello"))
	w.soon("answer 1")
}

// A look at an old mailbox that ends after the send must not set the pause.
func TestLookThatEndsAfterASendHoldsNothing(t *testing.T) {
	t.Parallel()
	w := natural(t, "answer")
	w.lateFromOldBox()
	w.steps("read", step{Until: "read"})
	b := w.slow()
	b.lostWait = 20 * time.Second
	w.begin(b)
	w.eventually("the look at the old mailbox", func() bool { return w.reads() > 0 })
	w.server.say(message(11, owner, "hello")) // With no clear address, it is late at once.
	w.logs(1, "question sent")
	w.release("read")
	w.soon("answer 1")
}

func (w *world) reads() (n int) {
	w.t.Helper()
	w.set(func(o *orcaWorld) { n = o.Reads })
	return n
}

func TestAnotherReplyIsInTheLog(t *testing.T) {
	t.Parallel()
	const warning = "another reply to an answered question"
	w := newWorld(t, "silent")
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali build it"))
	w.eventually("the first is sent", func() bool { s := w.saved(); return s.find("msg_q1") != nil })
	w.mail(answerMail(1, "I am on it"))
	w.expect("I am on it")
	second := answerMail(1, "the build is broken")
	second.ID = "msg_a1b"
	w.mail(second)
	// The next questions read all mail again: the first reply too, which is no
	// reason for a warning, and the second one two times.
	for n := 2; n <= 3; n++ {
		w.server.say(message(int64(10+n), owner, "@kali and?"))
		w.eventually("the next is sent", func() bool { s := w.saved(); return s.find(answerMail(n, "").Thread) != nil })
		w.mail(answerMail(n, "done"))
		w.eventually("its answer", func() bool { return len(w.server.texts()) == n && w.idle() })
	}
	log := w.log.String()
	if strings.Count(log, warning) != 1 || !strings.Contains(log, "mail=msg_a1b") || strings.Contains(log, "build is broken") {
		t.Errorf("got %s", log)
	}
	if got := w.server.texts(); !slices.Equal(got, []string{"I am on it", "done", "done"}) {
		t.Errorf("got %q", got)
	}
}
