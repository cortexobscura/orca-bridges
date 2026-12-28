package bridge

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
)

// before puts a state file in the folder that the version before mailbox.Question
// wrote.
func (x *fixture) before(t *testing.T, name string) (written string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "state-"+name+".json"))
	if err == nil {
		err = os.WriteFile(x.statePath(), b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A new version reads the file, and writes the same bytes. So the version before
// can read them too, and that is the way back.
func TestStateFromBeforeTheMove(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"questions", "every-field", "unknown-send"} {
		x := newFixture(t)
		want := x.before(t, name)
		x.edit(t, func(*state) {})
		if got, err := os.ReadFile(x.statePath()); err != nil || string(got) != want {
			t.Errorf("%s: %v, got\n%s\nwant\n%s", name, err, got, want)
		}
	}
}

func TestQuestionsFromBeforeTheMove(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	x.before(t, "questions")
	s := x.saved(t)
	replies := func() []uint32 {
		all := []uint32{}
		for _, q := range s.sent() {
			all = append(all, q.Reply)
		}
		return all
	}
	equal(t, "the sent questions", replies(), []uint32{21, 20, 19})
	for id, want := range map[string]uint32{"msg_open": 21, "msg_late": 20, "msg_ended": 19} {
		q := s.find(id)
		if q == nil || q.Reply != want || q.ID != id || q.Chat != "00000000-0000-4000-8000-000000000065" || q.Mailbox != "term_a" || q.Sent.IsZero() || q.Ended != (id == "msg_ended") {
			t.Errorf("%s: got %+v", id, q)
		}
	}
	s.settle("msg_late")
	equal(t, "without the late one", replies(), []uint32{21, 19})
	s.settle("msg_open")
	equal(t, "without the open one", replies(), []uint32{19})

	x.before(t, "unknown-send")
	s = x.saved(t)
	if s.Open == nil || s.Open.Reply != 21 || len(s.sent()) != 0 || s.find("") != nil {
		t.Errorf("a send with no known result: %+v", s)
	}
}

// The other tests take the number from the code, and are not exact about the age.
// An answer counts for one day, for 20 late questions.
func TestLimitsOfLateQuestions(t *testing.T) {
	t.Parallel()
	b := &Bridge{log: slog.New(slog.DiscardHandler)}
	now := time.Unix(946684800, 0)
	left := func(ages ...time.Duration) int {
		b.state.Late = nil
		for i, age := range ages {
			b.state.Late = append(b.state.Late, question{Reply: uint32(i + 1), Question: mailbox.Question{ID: "q", Sent: now.Add(-age)}})
		}
		b.expireQuestions(now)
		return len(b.state.Late)
	}
	if left(24*time.Hour) != 1 || left(24*time.Hour+1) != 0 {
		t.Error("the limit of the age is not one day")
	}
	if n := left(make([]time.Duration, 25)...); n != 20 {
		t.Errorf("%d can be late", n)
	}
}
