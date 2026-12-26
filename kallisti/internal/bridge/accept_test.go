package bridge

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const friend = 1003

// The mark of a program must stop a message also when its account is allowed.
// Without that, a program that posts as the owner can start a reply loop.
func TestProgramOnAnAllowedAccount(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.begin(w.bridge(false))
	w.server.say(with(message(11, owner, "@kali marked"), "bot", true))
	w.server.say(with(message(12, owner, "@kali webhook"), "webhook", 1))
	w.server.say(with(message(13, owner, "@kali negative webhook"), "webhook", -1))
	w.server.say(message(0, owner, "@kali no id"))
	w.server.say(message(-4, owner, "@kali negative id"))
	w.server.say(message(20, owner, "@kali good"))
	w.expect("answer 1")
	if q := w.questions(); len(q) != 1 || !strings.Contains(q[0], `"text":"good"`) {
		t.Fatalf("got %q", q)
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		text   string
		change func(*Limits)
		asked  time.Duration // the age of an earlier question
		want   string
	}{
		"only a mention":         {" @kali ", nil, 0, sayEmpty},
		"too long":               {"@kali " + strings.Repeat("é", 11), nil, 0, sayLong},
		"longest":                {"@kali " + strings.Repeat("é", 10), nil, 0, "answer 1"},
		"hour is used up":        {"@kali hi", func(l *Limits) { l.PerHour = 1 }, 50 * time.Minute, sayRate},
		"hour is over":           {"@kali hi", func(l *Limits) { l.PerHour = 1 }, 61 * time.Minute, "answer 1"},
		"minute is used up":      {"@kali hi", func(l *Limits) { l.PerMinute = 1 }, 10 * time.Second, sayRate},
		"minute is over":         {"@kali hi", func(l *Limits) { l.PerMinute = 1 }, 70 * time.Second, "answer 1"},
		"rate comes after empty": {"@kali", func(l *Limits) { l.PerMinute = 1 }, 10 * time.Second, sayEmpty},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			w.cfg.Limits.QuestionChars = 10
			if c.change != nil {
				c.change(&w.cfg.Limits)
			}
			w.seed(func(s *state) {
				if c.asked > 0 {
					s.Handled = []handled{{Message: 5, User: owner, At: time.Now().Add(-c.asked), Asked: true}}
				}
			})
			w.begin(w.bridge(false))
			w.server.say(message(11, owner, c.text))
			w.expect(c.want)
			sent := 0
			if c.want == "answer 1" {
				sent = 1
			}
			if n := len(w.questions()); n != sent {
				t.Errorf("the bot got %d questions", n)
			}
			// A refused question must not use up the rate.
			if h := w.saved().Handled; h[len(h)-1].Asked != (sent == 1) {
				t.Errorf("got %+v", h)
			}
		})
	}
}

func TestQueueIsFull(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	w.cfg.Limits.Queue = 1
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali one"))
	w.eventually("the first is sent", func() bool { s := w.saved(); return s.Open != nil && s.Open.ID != "" })
	w.server.say(message(12, owner, "@kali two"))
	w.server.say(message(13, owner, "@kali three"))
	w.eventually("refusal", func() bool { return len(w.server.texts()) > 0 })
	s := w.saved()
	if got := w.server.texts(); !slices.Equal(got, []string{sayBusy}) || len(s.Queue) != 1 || s.Queue[0].Message != 12 {
		t.Errorf("got %q, queue %+v", got, s.Queue)
	}
	if n := len(w.questions()); n != 1 {
		t.Errorf("%d questions are open", n)
	}
}

// The rate is for each user, and a restart does not reset it.
func TestRateOfEachUserSurvivesARestart(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.cfg.Allowed = []uint32{owner, friend}
	w.cfg.Limits.PerMinute = 1
	stop := w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali one"))
	w.expect("answer 1")
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	w.begin(w.bridge(false))
	w.server.say(message(12, owner, "@kali two"))
	w.expect("answer 1", sayRate)
	w.server.say(message(13, friend, "@kali three"))
	w.expect("answer 1", sayRate, "answer 2")
}
