package bridge

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// childConfig and childDir make the test binary a bridge in a process of its own.
const childConfig, childDir = "KALI_TEST_CONFIG", "KALI_TEST_DIR"

// oldWaitInTest is long enough for the start of a second bridge.
const oldWaitInTest = 8 * time.Second

// holdsWait reports whether this fake program is the oldest wait for the mail of a
// terminal. It is until its end, also when nobody reads its output any more.
func holdsWait(dir, box string) bool {
	fd, err := syscall.Open(filepath.Join(dir, "wait-"+box), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return false
	}
	if syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		_ = syscall.Close(fd)
		return false
	}
	return true
}

// bridgeProcess is a bridge that a test kills.
func bridgeProcess(config, dir string) int {
	var c Config
	if json.Unmarshal([]byte(config), &c) != nil {
		return 2
	}
	b, err := New(c, goodPAT, slog.New(slog.DiscardHandler), false)
	if err != nil {
		return 2
	}
	b.orca.Env = append(b.orca.Env, fakeDir+"="+dir, "GORACE=atexit_sleep_ms=0")
	b.mailWait, b.quiet = oldWaitInTest, 0
	if b.Run(context.Background()) != nil {
		return 1
	}
	return 0
}

// The bridge is killed while it waits for an answer. The orca program that waits
// for it lives on, and gets the answer in place of the new bridge.
func TestKillWhileAQuestionIsOpen(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	config, err := json.Marshal(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	old := exec.Command(os.Args[0]) // #nosec G204 -- this test binary.
	old.Env = append(os.Environ(), childConfig+"="+string(config), childDir+"="+w.dir)
	if err = old.Start(); err != nil {
		t.Fatal(err)
	}
	kill := sync.OnceFunc(func() { _ = old.Process.Kill(); _ = old.Wait() })
	t.Cleanup(kill)
	w.eventually("the stream of the old bridge", func() bool { return w.server.openedStreams() == 1 })
	w.server.say(message(11, owner, "@kali hello"))
	w.eventually("its wait for mail", func() bool { return len(w.calls("wait")) == 1 })
	kill()

	b := w.bridge(false)
	if left := time.Until(b.oldWaits); left <= mailWait || left > oldWait {
		t.Errorf("the look for an old wait comes after %v", left)
	}
	b.oldWaits = time.Now().Add(oldWaitInTest + time.Second)
	w.begin(b)
	w.eventually("the wait of the new bridge", func() bool { return len(w.calls("wait")) > 1 })
	w.mail(answerMail(1, "the answer"))
	w.eventually("somebody takes the mail", func() bool {
		read := false
		w.set(func(o *orcaWorld) { read = o.Mail[0].WasRead })
		return read
	})
	if got := w.server.texts(); len(got) > 0 {
		t.Fatalf("the old wait did not take the mail: %q", got)
	}
	w.expect("the answer")
	w.stays(1, "the answer")
}

// takenMail is an answer that an old wait took, so no wait brings it.
func takenMail(body string) mail {
	m := answerMail(1, body)
	m.WasRead = true
	return m
}

// The time of a question ends while an old wait can still live. All mail is read
// before the bridge says that no answer came, or forgets the question.
func TestLastLookBeforeTheEnd(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]bool{"open": false, "late": true} {
		for _, body := range []string{"the answer", "KALI_REACT 👍"} {
			t.Run(name+" "+body, func(t *testing.T) {
				t.Parallel()
				w := newWorld(t, "silent")
				w.asked1()
				w.front(func(_ http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/reactions") {
						time.Sleep(300 * time.Millisecond) // The question ends only after it.
					}
					return false
				})
				b := w.bridge(false)
				b.mailWait = 5 * time.Second // One wait is there at the end.
				limit := b.cfg.Limits.answerWait()
				if late {
					limit = lateAge
				}
				w.seed(func(s *state) {
					at := time.Now().Add(3*time.Second - limit)
					q := question{Message: 11, User: owner, At: at, Sent: at, ID: "msg_q1", Chat: chatID, Mailbox: terminal}
					if late {
						s.Late = []question{q}
					} else {
						s.Open = &q
					}
				})
				w.begin(b)
				w.eventually("the look at the start", func() bool { return len(w.calls("wait")) == 1 })
				w.mail(takenMail(body))
				w.eventually("the end of the question", func() bool { s := w.saved(); return s.find("msg_q1") == nil && w.idle() })
				posts, reactions := []string{body}, []string(nil)
				if body != "the answer" {
					posts, reactions = nil, []string{"11 👍"}
				}
				w.stays(1, posts...)
				if got := w.server.reacts(); !slices.Equal(got, reactions) {
					t.Errorf("the reactions are %q", got)
				}
			})
		}
	}
}

// Mail that cannot be read holds the end of a question only for a time.
func TestEndWithNoLook(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "offline")
	w.seed(func(s *state) {
		at := time.Now().Add(-time.Hour)
		s.Open = &question{Message: 11, User: owner, At: at, Sent: at, ID: "msg_q1", Chat: chatID, Mailbox: terminal}
	})
	b := w.asService()
	b.faultWait = 500 * time.Millisecond
	w.begin(b)
	w.expect(sayWaiting)
}

// An Orca that gives the same mail each time must not keep the computer busy.
func TestSameMailAgainAndAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "again")
	w.asked1()
	w.seed(func(s *state) {
		now := time.Now()
		s.Open = &question{Message: 11, User: owner, At: now, Sent: now, ID: "msg_q1", Chat: chatID, Mailbox: terminal}
	})
	m := answerMail(1, "x")
	m.Thread = "msg_other"
	w.mail(m)
	b := w.slow()
	b.tick = 500 * time.Millisecond
	w.begin(b)
	time.Sleep(3 * time.Second)
	if n := len(w.calls("wait")); n < 1 || n > 7 {
		t.Errorf("%d checks in 6 ticks", n)
	}
}
