package engine

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cortexobscura/orca-bridges/peer/internal/job"
	"github.com/cortexobscura/orca-bridges/peer/internal/message"
)

var four = []string{keyA, keyB, keyP, keyQ}

func (s *side) yes(stop string) {
	s.t.Helper()
	if err := Yes(s.dir, stop); err != nil {
		s.t.Fatal(err)
	}
}

// TestStop: each change of the group ends all sends and jobs, also after a new start,
// until a yes. A yes with the wrong members does not count.
func TestStop(t *testing.T) {
	for name, members := range map[string][]string{
		"added":              {keyA, keyB, keyP, keyQ, keyGuest},
		"a key of nobody":    {keyA, keyB, keyP, keyQ, ""},
		"removed":            {keyA, keyB, keyP},
		"this side removed":  {keyA, keyP, keyQ},
		"replaced":           {keyA, keyB, keyP, keyGuest},
		"two times":          {keyA, keyB, keyP, keyP},
		"added, taken back":  nil,
		"all are gone":       {},
		"in another order":   {keyQ, keyP, keyB, keyA},
		"the peer with none": {"", keyB, keyP, keyQ},
	} {
		t.Run(name, func(t *testing.T) {
			g, a, b := pair(t, goodList)
			a.order(job.CheckPR, goodPull)
			rounds(g, 1, a)
			b.order(job.ReleaseNotes, goodRepo)
			if members == nil {
				g.change()
			} else {
				g.members = members
			}
			rounds(g, 2, b)
			b.again()
			rounds(g, 2, b)
			if name == "in another order" {
				if b.st.Stopped != "" || b.runs != 1 {
					t.Error("the order of the members counts")
				}
				return
			}
			if len(g.inbox(keyP, keyB))+b.runs+b.reads != 0 || b.count("stopped") != 1 {
				t.Fatalf("it went on: %q", b.events)
			}
			if members != nil {
				b.yes(b.st.Stop)
				rounds(g, 2, b)
				if b.st.Stopped == "" || b.runs != 0 {
					t.Fatal("a yes counts with the wrong members")
				}
			}
			g.members = four
			rounds(g, 2, b)
			if b.runs != 0 {
				t.Fatal("it goes on with no yes")
			}
			b.yes(b.st.Stop)
			rounds(g, 3, b)
			if b.runs != 1 || len(b.st.Outbox)+len(b.st.Jobs) != 0 {
				t.Errorf("it does not go on after the yes: %q", b.events)
			}
		})
	}
}

// TestStopAtEachPoint: a change that is taken back at any point ends the next job and
// the next send.
func TestStopAtEachPoint(t *testing.T) {
	for _, c := range []struct {
		point      string
		runs, sent int // of the side that works. it has an own order to send, too
	}{
		{"read", 0, 0}, {"saved", 0, 0}, {"ordered", 0, 0},
		{"running", 1, 0}, {"ran", 1, 0}, {"queued", 1, 0},
		// Between the look and the send is the known gap: one message.
		{"checked", 1, 1}, {"sent", 1, 1},
	} {
		t.Run(c.point, func(t *testing.T) {
			g, a, b := pair(t, goodList)
			a.order(job.CheckPR, goodPull)
			rounds(g, 1, a)
			b.order(job.ReleaseNotes, goodRepo)
			done := false
			b.die = func(point string) bool {
				if point == c.point && !done {
					done = true
					g.change()
				}
				return false
			}
			rounds(g, 3, b)
			if sent := len(g.inbox(keyP, keyB)); sent != c.sent || b.runs != c.runs || b.count("stopped") != 1 {
				t.Errorf("%d messages, %d runs, %q", sent, b.runs, b.events)
			}
		})
	}
}

// TestYes: a yes is for exactly one stop, and for nothing that was changed after it.
func TestYes(t *testing.T) {
	g := newGroup()
	b := newSide(t, g, keyB, keyA, goodList)
	path := filepath.Join(b.dir, yesFile)
	hear := func(what string, yes int) {
		t.Helper()
		b.round()
		if b.count("the owner said yes") != yes {
			t.Errorf("%s: %q", what, b.events)
		}
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s: the file is still there", what)
		}
	}
	again := func(content []byte) {
		t.Helper()
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if Yes(b.dir, "") == nil || Yes(b.dir, message.NewID()) == nil {
		t.Error("a yes with no stop")
	}
	g.change()
	b.round()
	why, stop, err := Stopped(b.dir)
	if err != nil || why == "" || stop == "" {
		t.Fatalf("%q, %q, %v", why, stop, err)
	}
	if Yes(b.dir, message.NewID()) == nil {
		t.Error("a yes for another stop")
	}
	b.yes(stop)
	old := must[[]byte](t)(os.ReadFile(path))
	hear("the right yes", 1)

	again(old)
	hear("the same file with no stop", 1)
	g.change()
	b.round()
	again(old)
	hear("the same file at the next stop", 1)
	for _, text := range []string{"", "x", `""`, `"` + b.st.Stop + `"x`} {
		again([]byte(text))
		hear("a broken file", 1)
	}

	// Changes that come after the yes, before and after a look of the engine.
	b.yes(b.st.Stop)
	g.change()
	hear("a change found during the yes", 1)
	seen := b.st.Stop
	g.change()
	b.round()
	if Yes(b.dir, seen) == nil {
		t.Error("the owner says yes to a stop that is not the one of now")
	}
	b.yes(b.st.Stop)
	hear("a yes for all changes", 2)
	if b.st.Stopped != "" {
		t.Error("it is still stopped")
	}
}

// TestYesWithAGuest: a yes while a guest is there is none, and the stop stays the same one.
func TestYesWithAGuest(t *testing.T) {
	g := newGroup()
	b := newSide(t, g, keyB, keyA, goodList)
	g.members = append(g.members, keyGuest)
	b.round()
	stop := b.st.Stop
	b.yes(stop)
	b.round()
	if stop == "" || b.st.Stop != stop || b.count("the owner said yes") != 0 || b.count("a yes was refused") != 1 {
		t.Errorf("%q", b.events)
	}
}

// TestPast: a guest who was there between two looks stops the engine with no note and
// with the four there again. A yes remembers this guest, and nobody else.
func TestPast(t *testing.T) {
	g, a, b := pair(t, goodList)
	stops := func(want int, what string) {
		t.Helper()
		rounds(g, 2, b)
		b.again()
		rounds(g, 1, b)
		if b.count("stopped") != want {
			t.Fatalf("%s: %q", what, b.events)
		}
	}
	stops(0, "nobody was there")
	a.order(job.ReleaseNotes, goodRepo)
	rounds(g, 1, a)
	g.past = []string{keyGuest}
	stops(1, "a guest was there")
	if b.reads != 0 {
		t.Fatal("a job ran")
	}
	b.yes(b.st.Stop)
	stops(1, "after the yes")
	if b.reads != 1 || b.st.Stopped != "" {
		t.Fatalf("it does not go on: %q", b.events)
	}
	g.past = []string{keyGuest, "HHHH"}
	stops(2, "another guest")
	old := b.st.Stop
	g.past = []string{keyGuest, "HHHH", "IIII"}
	stops(3, "one more during the stop")
	if Yes(b.dir, old) == nil {
		t.Error("the yes for the stop before counts")
	}
	b.yes(b.st.Stop)
	stops(3, "after the second yes")
	g.past = nil // the list forgets after some time
	stops(3, "a shorter list")
	g.past = []string{keyGuest}
	stops(4, "the first guest again")
}

// TestPastDuringJob: the same during a job holds back its answer.
func TestPastDuringJob(t *testing.T) {
	g, a, b := pair(t, goodList)
	a.order(job.CheckPR, goodPull)
	rounds(g, 1, a)
	b.during = func() { g.past = []string{keyGuest} }
	rounds(g, 2, b)
	if b.runs != 1 || b.count("stopped") != 1 || len(g.inbox(keyP, keyB)) != 0 {
		t.Errorf("%q", b.events)
	}
}

// TestBegin: after a new yes in a pairing, nothing from before runs or goes out, and the
// ledger is still there.
func TestBegin(t *testing.T) {
	g, a, b := pair(t, goodList)
	first := b.from(nil)
	g.post(keyA, Message{Text: first})
	rounds(g, 3, b)
	g.post(keyA, Message{Text: b.from(func(m *message.Message) { m.Job, m.Input = job.CheckPR, []byte(goodPull) })})
	rounds(g, 1)
	b.die = func(point string) bool { return point == "running" }
	rounds(g, 1, b) // a job waits
	b.die = nil
	b.order(job.ReleaseNotes, goodRepo)
	b.takeOrders() // a message waits, and one more order is only a file
	b.order(job.ReleaseNotes, goodRepo)
	g.change()
	late := b.net.add(Message{Key: keyA, Text: b.from(nil), Ready: true})
	if err := Begin(b.dir, pairingID, late, []string{keyGuest}); !errors.Is(err, ErrRunning) {
		t.Fatalf("while it runs: %v", err)
	}
	b.Close()
	if r, err := Look(b.dir, pairingID); err != nil || r.Jobs != 1 || r.Messages != 1 || r.Open != 2 || !r.Busy {
		t.Fatalf("%+v, %v", r, err)
	}
	if err := Begin(b.dir, pairingID, late, []string{keyGuest}); err != nil {
		t.Fatal(err)
	}
	b.open(b.dir)
	g.past = []string{keyGuest}
	sent := len(g.inbox(keyP, keyB))
	g.post(keyA, Message{Text: first})
	rounds(g, 4, b, a)
	if b.reads != 1 || b.runs != 0 || b.st.Stopped != "" || len(g.inbox(keyP, keyB)) != sent || b.count("repeated") != 1 {
		t.Errorf("%d reads, %d runs, %q", b.reads, b.runs, b.events)
	}
}
