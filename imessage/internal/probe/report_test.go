package probe

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/gate"
)

func TestReport(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	s := state{Version: version, File: "x", Pairing: gate.Pairing{Owner: "owner@example.org", Bot: "bot@example.org", Chat: "iMessage;-;owner@example.org"}}
	add := func(sent, delay time.Duration, a answer) {
		s.Messages = append(s.Messages, message{Sent: at.Add(sent), Arrived: at.Add(sent + delay), Verified: "1"})
		s.Answers = append(s.Answers, a)
	}
	good := func(sent, took time.Duration) answer {
		tried := at.Add(sent)
		return answer{Tried: tried, Row: 1, Found: tried, Sent: tried, Delivered: tried.Add(took)}
	}
	add(-time.Minute, time.Second, good(0, time.Second)) // before the first mark
	add(time.Minute, 2*time.Second, good(time.Minute, 3*time.Second))
	add(2*time.Minute, time.Second, good(2*time.Minute, time.Second))
	// Sent while locked, and there only after the next mark.
	add(61*time.Minute, 70*time.Minute, good(131*time.Minute, 2*time.Minute))
	add(62*time.Minute, time.Second, answer{Tried: at.Add(62 * time.Minute)})
	add(63*time.Minute, time.Second, answer{Tried: at.Add(63 * time.Minute), Fault: "nothing was sent"})
	add(121*time.Minute, time.Second, answer{})
	s.Refused = []refused{{at.Add(5 * time.Minute), "it is not from the paired address"}}
	s.Flips = []flip{{7, 1500 * time.Millisecond}}
	if err := s.save(dir); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct {
		state string
		n     int
		at    time.Duration
	}{{"unlocked", 2, 0}, {"locked", 4, time.Hour}, {"after-sleep", 1, 2 * time.Hour}} {
		if err := Mark(dir, m.state, m.n, at.Add(m.at)); err != nil {
			t.Fatal(err)
		}
	}
	now := at.Add(3 * time.Hour)
	marks, err := readMarks(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := count(s, marks, now)
	if len(got) != 4 {
		t.Fatalf("got %+v", got)
	}
	for i := range got {
		got[i].mark = mark{State: got[i].State, Expect: got[i].Expect}
	}
	want := []period{
		{mark: mark{State: "(no mark)"}, arrived: 1, tried: 1, own: 1, sent: 1, delivered: 1, arrival: time.Second, delivery: time.Second},
		{mark: mark{State: "unlocked", Expect: 2}, arrived: 2, refused: 1, tried: 2, own: 2, sent: 2, delivered: 2, arrival: 2 * time.Second, delivery: 3 * time.Second},
		{mark: mark{State: "locked", Expect: 4}, arrived: 3, late: 1, tried: 3, own: 1, sent: 1, delivered: 1, slow: 1, lost: 1, failed: 1, arrival: 70 * time.Minute, delivery: 2 * time.Minute},
		{mark: mark{State: "after-sleep", Expect: 1}, arrived: 1, open: 1, arrival: time.Second},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got  %+v\nwant %+v", got[i], want[i])
		}
	}
	if got[1].result() != "ok" || got[2].result() != "NOT OK" || got[3].result() != "not over yet" {
		t.Error("a wrong result")
	}
	out := &screen{}
	if err = Report(dir, out, now); err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + out.String())
	for _, text := range []string{"NOT OK", "1  it is not from the paired address", "7  is_kt_verified = \"1\"", "received ones: 1, the slowest after 1.5s", "1  nothing was sent"} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("%q is not there", text)
		}
	}
	if strings.Contains(out.String(), "example.org") {
		t.Error("an address is in the report")
	}
}

func TestResult(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		want string
		p    period
	}{
		{"ok", period{arrived: 20, delivered: 20}},
		{"LATE", period{arrived: 20, delivered: 20, late: 1}},
		{"LATE", period{arrived: 20, delivered: 20, slow: 1}},
		{"NOT OK", period{arrived: 19, delivered: 19}},
		{"NOT OK", period{arrived: 21, delivered: 20, lost: 1}},
		{"NOT OK", period{arrived: 20, delivered: 19, late: 20}},
		{"not over yet", period{arrived: 20, delivered: 19, open: 1}},
	} {
		c.p.mark = mark{State: "locked", Expect: 20}
		if got := c.p.result(); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.p, got, c.want)
		}
	}
}

func TestMarkAndLoadRefuse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := Mark(dir, "locked", 20, time.Now()); err == nil {
		t.Error("a mark in a folder that is not paired")
	}
	if err := Report(dir, &screen{}, time.Now()); err == nil {
		t.Error("a report of nothing")
	}
	w := newWorld(t, "sends")
	if Mark(w.dir, "sleeping", 20, time.Now()) == nil || Mark(w.dir, "locked", -1, time.Now()) == nil {
		t.Error("a wrong mark")
	}
	for _, text := range []string{"{", "{}", `{"version":2}`, `{"version":1,"other":1}`} {
		if err := os.WriteFile(statePath(dir), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if Ready(dir) == nil {
			t.Errorf("%s is a pairing", text)
		}
	}
}
