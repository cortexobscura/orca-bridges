package probe

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cortexobscura/orca-bridges/core/strict"
)

const (
	// lateAfter is when a message or its delivery counts as late, and lostAfter
	// when an answer with no own row counts as lost.
	lateAfter = time.Minute
	lostAfter = 10 * time.Minute
)

// States are what the owner can say about the computer.
var States = []string{"unlocked", "locked", "after-sleep", "background", "after-rebuild", "after-reboot", "pause"}

// mark is one line of the file marks: from At on, the computer is in a state, and
// the owner will send so many messages in it.
type mark struct {
	At     time.Time `json:"at"`
	State  string    `json:"state"`
	Expect int       `json:"expect"`
}

func marksPath(dir string) string { return filepath.Join(dir, "marks") }

// Mark notes the state of the computer. It works while the bot runs, because it
// has a file of its own.
func Mark(dir, state string, expect int, now time.Time) (err error) {
	if !slices.Contains(States, state) {
		return errors.New("the state is one of: " + strings.Join(States, ", "))
	}
	if expect < 0 || expect > maxPerDay {
		return fmt.Errorf("the number of messages is from 0 to %d", maxPerDay)
	}
	if _, err = load(dir); err != nil {
		return err
	}
	b, err := json.Marshal(mark{now.Round(0), state, expect})
	if err != nil {
		return err
	}
	// #nosec G304 -- the operator names the folder
	f, err := os.OpenFile(marksPath(dir), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

func readMarks(dir string) ([]mark, error) {
	b, err := strict.ReadFile(marksPath(dir), "marks", 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []mark
	for line := range strings.Lines(string(b)) {
		var m mark
		if err = strict.Decode([]byte(line), &m); err != nil {
			return nil, fmt.Errorf("marks: %w", err)
		}
		all = append(all, m)
	}
	slices.SortStableFunc(all, func(a, b mark) int { return a.At.Compare(b.At) })
	return all, nil
}

// period is what happened from one mark to the next one. A message belongs to the
// one in which the owner sent it, also when it arrives later.
type period struct {
	mark
	arrived, late, refused                          int
	tried, own, sent, delivered, lost, failed, slow int
	open                                            int // no result yet
	arrival, delivery                               time.Duration
}

func (p period) result() string {
	switch {
	case p.State == "pause" || p.Expect == 0:
		return ""
	case p.open > 0:
		return "not over yet"
	case p.arrived != p.Expect || p.delivered != p.Expect:
		return "NOT OK"
	case p.late+p.slow > 0:
		return "LATE"
	}
	return "ok"
}

func count(s state, marks []mark, now time.Time) []period {
	all := []period{{mark: mark{State: "(no mark)"}}}
	for _, m := range marks {
		all = append(all, period{mark: m})
	}
	at := func(t time.Time) *period {
		for i := len(all) - 1; i > 0; i-- {
			if !t.Before(all[i].At) {
				return &all[i]
			}
		}
		return &all[0]
	}
	for _, r := range s.Refused {
		at(r.Sent).refused++
	}
	for i, m := range s.Messages {
		p := at(m.Sent)
		p.arrived++
		delay := m.Arrived.Sub(m.Sent)
		p.arrival = max(p.arrival, delay)
		if delay > lateAfter {
			p.late++
		}
		a := s.Answers[i]
		if a.Tried.IsZero() {
			p.open++
			continue
		}
		p.tried++
		if a.Row != 0 {
			p.own++
		}
		if !a.Sent.IsZero() {
			p.sent++
		}
		switch {
		case !a.Delivered.IsZero():
			p.delivered++
			took := a.Delivered.Sub(a.Tried)
			p.delivery = max(p.delivery, took)
			if took > lateAfter {
				p.slow++
			}
		case a.Fault != "" || a.Failed != "":
			p.failed++
		case now.Sub(a.Tried) < lostAfter:
			p.open++
		case a.Row == 0:
			p.lost++
		}
	}
	return all
}

// Report prints counts and times, and no text and no address.
func Report(dir string, out io.Writer, now time.Time) error {
	s, err := load(dir)
	if err != nil {
		return err
	}
	if len(s.Answers) != len(s.Messages) {
		return errors.New("state.json is damaged: each message needs its answer")
	}
	marks, err := readMarks(dir)
	if err != nil {
		return err
	}
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format+"\n", args...) }
	short := func(d time.Duration) string { return d.Round(time.Second).String() }

	say("messages of the owner, by the state in which they were sent. late: more than %s\n", short(lateAfter))
	t := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	line := func(cells ...any) {
		for i, c := range cells {
			if i > 0 {
				_, _ = fmt.Fprint(t, "\t")
			}
			_, _ = fmt.Fprint(t, c)
		}
		_, _ = fmt.Fprintln(t)
	}
	line("state", "from", "expected", "arrived", "missing", "late", "slowest", "refused", "result")
	periods := count(s, marks, now)
	for i, p := range periods {
		if i == 0 && p.arrived+p.refused == 0 {
			continue
		}
		from, expect, missing := "", "", ""
		if i > 0 {
			from = p.At.Local().Format("01-02 15:04")
		}
		if p.Expect > 0 {
			expect, missing = fmt.Sprint(p.Expect), fmt.Sprint(max(0, p.Expect-p.arrived))
		}
		line(p.State, from, expect, p.arrived, missing, p.late, short(p.arrival), p.refused, p.result())
	}
	_ = t.Flush()

	say("\nthe answers to them. lost: no own row in the database after %s\n", short(lostAfter))
	line("state", "from", "tried", "own row", "sent", "delivered", "late", "slowest", "failed", "lost", "open")
	for i, p := range periods {
		if i == 0 && p.arrived == 0 {
			continue
		}
		from := ""
		if i > 0 {
			from = p.At.Local().Format("01-02 15:04")
		}
		line(p.State, from, p.tried, p.own, p.sent, p.delivered, p.slow, short(p.delivery), p.failed, p.lost, p.open)
	}
	_ = t.Flush()

	counts := func(title string, all map[string]int) {
		if len(all) == 0 {
			return
		}
		say("\n%s", title)
		for _, name := range slices.Sorted(maps.Keys(all)) {
			say("  %d  %s", all[name], name)
		}
	}
	refusals, faults, verified := map[string]int{}, map[string]int{}, map[string]int{}
	for _, r := range s.Refused {
		refusals[r.Why]++
	}
	changed := 0
	for _, a := range s.Answers {
		if a.Fault != "" {
			faults[a.Fault]++
		}
		if a.Failed != "" {
			faults["the row has error "+a.Failed]++
		}
		if a.Changed {
			changed++
		}
	}
	for _, m := range s.Messages {
		verified[fmt.Sprintf("is_kt_verified = %q", m.Verified)]++
	}
	counts("refused:", refusals)
	counts("answers that failed:", faults)
	counts("contact key verification in the messages of the owner:", verified)
	say("\ntexts that messages changed: %d", changed)
	slowest := time.Duration(0)
	for _, f := range s.Flips {
		slowest = max(slowest, f.After)
	}
	say("rows of the bot that first looked like received ones: %d, the slowest after %s", len(s.Flips), slowest.Round(time.Millisecond))
	if s.Stopped != "" {
		say("\nTHE BOT STOPPED FOR GOOD: %s", s.Stopped)
	}
	return nil
}
