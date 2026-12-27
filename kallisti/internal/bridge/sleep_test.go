package bridge

import (
	"net/http"
	"testing"
	"time"
	"unsafe"
)

// slept returns how a stored time looks after a sleep of the computer: its wall
// time is older, and its monotonic time, when it has one, is not.
func slept(t *testing.T, at time.Time, d time.Duration) time.Time {
	t.Helper()
	old := at
	if at == at.Round(0) {
		return at.Add(-d)
	}
	// No function of time does this. The wall seconds are above the 30 bits of
	// the nanoseconds.
	*(*uint64)(unsafe.Pointer(&at)) -= uint64(d/time.Second) << 30
	if old.Round(0).Sub(at.Round(0)) != d || !old.Equal(at) {
		t.Fatal("the layout of time.Time is another one")
	}
	return at
}

// within changes the state of a bridge that runs.
func (w *world) within(b *Bridge, change func(*state)) {
	w.t.Helper()
	done := make(chan struct{})
	b.results <- func() error {
		b.pending++ // Run counts this as one of its calls.
		change(&b.store.state)
		close(done)
		return nil
	}
	<-done
}

func TestHeldMessageAgesInSleep(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "offline")
	b := w.asService()
	w.begin(b)
	w.server.say(message(11, owner, "@kali deploy it"))
	w.held(1)
	w.within(b, func(s *state) { s.Outage.Missed[0].At = slept(t, s.Outage.Missed[0].At, 12*time.Hour) })
	w.mode("answer")
	w.logs(1, "orca is back")
	w.stays(0, offlineNow)
}

func TestWaitingQuestionAgesInSleep(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	b := w.bridge(false)
	w.begin(b)
	w.server.say(message(11, owner, "@kali long work"))
	w.eventually("the first is sent", func() bool { s := w.saved(); return s.find("msg_q1") != nil })
	w.server.say(message(12, owner, "@kali deploy it"))
	w.eventually("the second waits", func() bool { return len(w.saved().Queue) == 1 })
	w.within(b, func(s *state) { s.Queue[0].At = slept(t, s.Queue[0].At, 3*time.Hour) })
	w.mail(answerMail(1, "done"))
	w.expect("done", sayExpired)
	if n := len(w.questions()); n != 1 {
		t.Errorf("%d questions", n)
	}
}

func TestPostAgesInSleep(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.server.failPosts, w.server.status = 1<<30, http.StatusBadGateway
	b := w.bridge(false)
	w.begin(b)
	w.server.say(message(11, owner, "@kali hello"))
	w.logs(1, "post failed")
	w.within(b, func(s *state) { s.Outbox[0].At = slept(t, s.Outbox[0].At, 24*time.Hour) })
	w.logs(1, "a post is too old to repeat safely")
	w.expect()
}

func TestQuestionOfAnOutageAgesInSleep(t *testing.T) {
	q := bundle([]question{{Message: 11, User: owner, Text: "deploy it"}}, 0, time.Now())
	if age := time.Since(slept(t, q.At, 3*time.Hour)); age < 3*time.Hour {
		t.Errorf("the age is %v", age)
	}
}
