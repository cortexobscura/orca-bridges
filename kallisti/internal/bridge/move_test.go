package bridge

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
)

// before opens a copy of a state file that the version before mailbox.Question
// wrote.
func before(t *testing.T, name string) (s *store, written string) {
	t.Helper()
	c := Config{Server: "https://chat.example.org", Channel: channel, StateFile: filepath.Join(t.TempDir(), "state.json")}
	b, err := os.ReadFile(filepath.Join("testdata", "state-"+name+".json"))
	if err == nil {
		err = os.WriteFile(c.StateFile, b, 0o600)
	}
	if err == nil {
		s, err = openStore(c)
	}
	if err != nil {
		t.Fatal(name, ": ", err)
	}
	t.Cleanup(s.close)
	return s, string(b)
}

func messagesOf(qs []question) []int64 {
	var all []int64
	for _, q := range qs {
		all = append(all, q.Message)
	}
	return all
}

// A new version reads the file, and writes the same bytes. So the version before
// can read them too, and that is the way back.
func TestStateFromBeforeTheMove(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"questions", "every-field", "unknown-send"} {
		s, want := before(t, name)
		if err := s.save(); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(s.path); err != nil || string(got) != want {
			t.Errorf("%s: %v, got\n%s\nwant\n%s", name, err, got, want)
		}
	}
}

func TestQuestionsFromBeforeTheMove(t *testing.T) {
	t.Parallel()
	s, _ := before(t, "questions")
	if got := messagesOf(s.sent()); !slices.Equal(got, []int64{12, 11, 10}) {
		t.Errorf("sent are %v", got)
	}
	for id, want := range map[string]int64{"msg_open": 12, "msg_late": 11, "msg_ended": 10} {
		q := s.find(id)
		if q == nil || q.Message != want || q.ID != id || q.Chat != "00000000-0000-4000-8000-000000000065" || q.Mailbox != "term_a" || q.Sent.IsZero() || q.Ended != (id == "msg_ended") {
			t.Errorf("%s: got %+v", id, q)
		}
	}
	if s.settle("msg_late"); !slices.Equal(messagesOf(s.sent()), []int64{12, 10}) {
		t.Errorf("without the late one: %v", messagesOf(s.sent()))
	}
	if s.settle("msg_open"); !slices.Equal(messagesOf(s.sent()), []int64{10}) || len(s.Queue) != 1 {
		t.Errorf("without the open one: %v, and %d wait", messagesOf(s.sent()), len(s.Queue))
	}

	s, _ = before(t, "unknown-send")
	if s.settle(""); s.Open == nil || len(s.sent()) != 0 || s.find("") != nil {
		t.Errorf("a send with no known result: %+v", s.state)
	}
}

// The id of a first attempt finds the question too: in the open one, which had its
// second, and in the queue.
func TestSecondAttemptFromBeforeTheMove(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]int64{"msg_second": 12, "msg_first": 12, "msg_again": 13} {
		s, _ := before(t, "every-field")
		if q := s.find(id); q == nil || q.Message != want {
			t.Errorf("%s: got %+v", id, q)
		}
		s.settle(id)
		if s.find(id) != nil || (s.Open == nil) != (want == 12) || len(s.Late) != 2 || (len(s.Queue) == 1) != (want == 13) {
			t.Errorf("%s: after the end the state is %+v", id, s.state)
		}
	}
	s, _ := before(t, "every-field")
	s.Late = append(s.Late, *s.Open)
	s.Open = nil
	if q := s.find("msg_first"); q == nil || q.Message != 12 {
		t.Errorf("late: got %+v", q)
	}
}

// Only a state file that was edited by hand has a first attempt with no id.
func TestNoQuestionHasAnEmptyID(t *testing.T) {
	t.Parallel()
	q := question{Message: 13, Failed: &attempt{}}
	s := state{Open: &q, Late: []question{q}, Queue: []question{q}}
	if got := s.find(""); got != nil {
		t.Errorf("got %+v", got)
	}
	if s.settle(""); s.Open == nil || len(s.Late) != 1 || len(s.Queue) != 1 {
		t.Errorf("a question was settled: %+v", s)
	}
}

// The other tests take these values from the code. An answer counts for one day,
// for 20 late questions.
func TestLimitsOfLateQuestions(t *testing.T) {
	t.Parallel()
	b := &Bridge{cfg: defaults(), store: &store{hook: func(func() error) error { return nil }}}
	left := func(ages ...time.Duration) int {
		b.store.Late = nil
		for i, age := range ages {
			b.store.Late = append(b.store.Late, question{Message: int64(i + 1), Question: mailbox.Question{ID: "q", Sent: time.Now().Add(-age)}})
		}
		if err := b.expire(); err != nil {
			t.Fatal(err)
		}
		return len(b.store.Late)
	}
	if left(24*time.Hour-time.Minute) != 1 || left(24*time.Hour+time.Minute) != 0 {
		t.Error("the limit of the age is not one day")
	}
	if n := left(make([]time.Duration, 25)...); n != 20 {
		t.Errorf("%d can be late", n)
	}
}
