package engine

import (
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
