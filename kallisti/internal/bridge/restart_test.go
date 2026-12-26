package bridge

import (
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A stop in the middle of a send waits for its result. If not, the user hears
// "unknown" for a question that the bot has.
func TestStopDuringASend(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.steps("send", step{Until: "sent"})
	stop := w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali hello"))
	w.eventually("orca has it", func() bool { return len(w.questions()) == 1 })
	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	w.eventually("the stop", func() bool { return w.server.open() == 0 })
	w.release("sent")
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if q := w.saved().Open; q == nil || q.ID != "msg_q1" || q.Chat != chatID {
		t.Fatalf("got %+v", q)
	}
	w.begin(w.bridge(false))
	w.expect("answer 1")
	if n := len(w.calls("send")); n != 1 {
		t.Errorf("%d sends", n)
	}
}

func TestStopDuringAPost(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	var posts atomic.Int32
	hold := make(chan struct{})
	w.front(func(_ http.ResponseWriter, r *http.Request) bool {
		if isPost(r) && posts.Add(1) == 1 {
			<-hold
		}
		return false
	})
	stop := w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali hello"))
	w.eventually("the post", func() bool { return posts.Load() == 1 })
	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	w.eventually("the stop", func() bool { return w.server.open() == 0 })
	close(hold)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if s := w.saved(); len(s.Outbox) != 0 {
		t.Fatalf("the post is not recorded: %+v", s.Outbox)
	}
	w.begin(w.bridge(false))
	w.server.say(message(12, owner, "@kali again"))
	w.expect("answer 1", "answer 2")
	if n := posts.Load(); n != 2 {
		t.Errorf("%d posts", n)
	}
}

// What an earlier run left is finished, with each answer to its own message.
func TestStartFinishesEarlierWork(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	now := time.Now()
	w.set(func(o *orcaWorld) {
		o.Chats = []string{chatID}
		// The answers were read, and then the bridge was killed.
		late, open, other := answerMail(8, "late"), answerMail(9, "open"), answerMail(8, "forged")
		late.WasRead, open.WasRead = true, true
		other.From = "orca_session_id:" + homeID
		o.Mail = []mail{other, late, open}
	})
	w.seed(func(s *state) {
		s.enqueue(4, now, "posted late")
		s.Late = []question{{Message: 5, User: owner, At: now, Sent: now, ID: "msg_q8", Chat: chatID}}
		s.Open = &question{Message: 6, User: owner, At: now, Sent: now, ID: "msg_q9", Chat: chatID}
		s.Queue = []question{
			{Message: 7, User: owner, Text: "too old", At: now.Add(-queueAge - time.Minute)},
			{Message: 8, User: owner, Text: "waits", At: now.Add(-queueAge + time.Minute)},
		}
	})
	w.begin(w.bridge(false))
	w.eventually("all work", func() bool { return len(w.server.texts()) >= 5 && w.idle() })
	got := map[float64]string{}
	w.server.mu.Lock()
	defer w.server.mu.Unlock()
	for _, p := range w.server.posts {
		got[p["reply"].(float64)] += p["text"].(string)
	}
	for id, want := range map[float64]string{4: "posted late", 5: "late", 6: "open", 7: sayExpired, 8: "answer 1"} {
		if got[id] != want {
			t.Errorf("message %v: got %q, want %q", id, got[id], want)
		}
	}
	if q := w.questions(); len(q) != 1 || !strings.Contains(q[0], `"text":"waits"`) {
		t.Errorf("got %q", q)
	}
}

// Old questions leave the state, or it grows with each lost answer.
func TestLateQuestionsAreBounded(t *testing.T) {
	now, saves := time.Now(), 0
	b := &Bridge{cfg: defaults(), store: &store{hook: func(func() error) error { saves++; return nil }}}
	if err := b.expire(); err != nil || saves != 0 {
		t.Fatalf("%d saves with nothing to do, %v", saves, err)
	}
	b.store.Late = []question{{Message: 1, ID: "old", Sent: now.Add(-lateAge - time.Minute)}, {Message: 2, ID: "young", Sent: now.Add(-lateAge + time.Minute)}}
	if err := b.expire(); err != nil || saves != 1 || len(b.store.Late) != 1 || b.store.Late[0].ID != "young" {
		t.Fatalf("got %+v, %d saves, %v", b.store.Late, saves, err)
	}
	for i := range maxLate {
		b.store.Late = append(b.store.Late, question{Message: int64(10 + i), ID: "more", Sent: now})
	}
	if err := b.expire(); err != nil || saves != 2 || len(b.store.Late) != maxLate || b.store.Late[0].ID != "more" {
		t.Fatalf("got %d questions, %d saves, %v", len(b.store.Late), saves, err)
	}
}

// A state that is not surely ours must stop the start, and stay as it is. To
// begin again with an empty one would run old messages a second time.
func TestWrongStateStopsTheStart(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*world, string) string{
		"other server": func(w *world, s string) string {
			return strings.Replace(s, w.cfg.Server, "https://chat.example.org", 1)
		},
		"other channel": func(_ *world, s string) string { return strings.Replace(s, `"channel_id":7`, `"channel_id":8`, 1) },
		"other version": func(_ *world, s string) string { return strings.Replace(s, `"version":1`, `"version":2`, 1) },
		"unknown field": func(_ *world, s string) string { return strings.Replace(s, `{`, `{"from_a_later_version":1,`, 1) },
		"cut":           func(_ *world, s string) string { return s[:len(s)-1] },
		"empty":         func(*world, string) string { return "" },
		"two values":    func(_ *world, s string) string { return s + s },
		"too large":     func(_ *world, s string) string { return s + strings.Repeat(" ", 16<<20) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			w.seed(func(s *state) { s.enqueue(5, time.Now(), "waits") })
			good, err := os.ReadFile(w.cfg.StateFile)
			if err != nil {
				t.Fatal(err)
			}
			bad := change(w, string(good))
			if bad == string(good) {
				t.Fatal("no change")
			}
			if err = os.WriteFile(w.cfg.StateFile, []byte(bad), 0o600); err != nil {
				t.Fatal(err)
			}
			if err = w.runs(w.bridge(false), nil); err == nil || !strings.HasPrefix(err.Error(), "state file: ") {
				t.Errorf("got %v", err)
			}
			if err = CheckOffline(w.cfg); err == nil {
				t.Error("the offline check accepts it")
			}
			w.server.mu.Lock()
			defer w.server.mu.Unlock()
			if w.server.calls != 0 {
				t.Errorf("%d requests", w.server.calls)
			}
			if after, err := os.ReadFile(w.cfg.StateFile); err != nil || string(after) != bad {
				t.Errorf("the file changed (%v)", err)
			}
		})
	}
}

// A dry run beside real work must not touch that work.
func TestDryRunLeavesEarlierWork(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	now := time.Now()
	w.seed(func(s *state) {
		s.enqueue(4, now, "waits")
		s.Open = &question{Message: 5, User: owner, At: now, Sent: now}
		s.Late = []question{{Message: 6, User: owner, At: now, Sent: now, ID: "msg_q1", Chat: chatID}}
		s.Queue = []question{{Message: 7, User: owner, Text: "waits", At: now}}
	})
	before, err := os.ReadFile(w.cfg.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	stop := w.begin(w.bridge(true))
	w.server.say(message(11, owner, "@kali hello"))
	w.eventually("it was read", func() bool { return strings.Contains(w.log.String(), "would go to the bot") })
	if err = stop(); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(w.cfg.StateFile); err != nil || string(after) != string(before) {
		t.Errorf("the state changed (%v)", err)
	}
	if n := len(w.calls("send")) + len(w.calls("wait")) + len(w.calls("all")); n != 0 || len(w.server.texts()) != 0 {
		t.Errorf("%d sends and mail checks, posts %q", n, w.server.texts())
	}
}

// The state keeps the newest messages, and the rate stays exact.
func TestHandledMessagesAreBounded(t *testing.T) {
	now, c := time.Now(), defaults()
	c.Allowed = []uint32{owner}
	s := state{Handled: []handled{
		{Message: 1, User: owner, At: now.Add(-61 * time.Minute), Asked: true},
		{Message: 2, User: owner, At: now.Add(-59 * time.Minute), Asked: true},
	}}
	for i := range int64(maxHandled + 10) {
		s.remember(c, handled{Message: 10 + i, User: owner, At: now})
	}
	if len(s.Handled) != maxHandled || s.isHandled(1) || !s.isHandled(2) || s.isHandled(20) || !s.isHandled(21) || !s.isHandled(10+maxHandled+9) {
		t.Errorf("%d messages, from %+v", len(s.Handled), s.Handled[:2])
	}
	if n := s.asked(owner, now.Add(-time.Hour)); n != 1 {
		t.Errorf("%d questions in the hour", n)
	}
	// The newest one stays also when all others count.
	for i := range s.Handled {
		s.Handled[i].At, s.Handled[i].Asked = now, true
	}
	s.remember(c, handled{Message: 90000, User: owner, At: now})
	if !s.isHandled(90000) {
		t.Error("the newest message is forgotten")
	}
}

func TestTooManyMissedMessages(t *testing.T) {
	t.Parallel()
	const most = 100 * historyPages
	for name, c := range map[string]struct {
		others int
		old    bool
		warns  bool
	}{
		"all are read":     {most - 2, false, false},
		"one is skipped":   {most - 1, false, true},
		"older ones exist": {most + 50, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			w.seed(func(*state) {})
			w.server.say(message(1, owner, "@kali first"))
			for i := range c.others {
				m := message(int64(2+i), stranger, "talk")
				if c.old && i < 100 {
					m["at"] = time.Now().Add(-time.Hour).UnixMilli()
				}
				w.server.say(m)
			}
			w.server.say(message(4000, owner, "@kali last"))
			w.begin(w.bridge(false))
			w.eventually("the last one is read", func() bool { s := w.saved(); return s.isHandled(4000) })
			if got := strings.Contains(w.log.String(), "too many missed messages"); got != c.warns {
				t.Errorf("a warning: %v", got)
			}
			if s := w.saved(); s.isHandled(1) != (name == "all are read") {
				t.Errorf("the first one: %v", s.isHandled(1))
			}
		})
	}
}
