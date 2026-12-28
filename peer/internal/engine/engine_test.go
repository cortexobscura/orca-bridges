package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/peer/internal/job"
	"github.com/cortexobscura/orca-bridges/peer/internal/message"
)

const (
	repo     = "example/tool"
	pull     = "https://github.com/example/tool/pull/7"
	goodRepo = `{"repo":"` + repo + `"}`
	goodPull = `{"link":"` + pull + `"}`
	goodList = `{"jobs":{"release-notes":{"repos":["` + repo + `"],"a_day":10},"check-pr":{"repos":["*"],"a_day":10}}}`
	smallCap = `{"jobs":{"release-notes":{"repos":["` + repo + `"],"a_day":2},"check-pr":{"repos":["*"],"a_day":1}}}`
)

// pairingID is the id of the pairing in each test.
const pairingID = "one"

// points are all places where an engine can be killed.
var points = []string{"read", "written", "saved", "ordered", "running", "ran", "queued", "checked", "sending", "sent"}

// side is one engine that can be killed at a point, and that starts again from its
// folder as a new one. The events, the web and the model stay.
type side struct {
	*Engine
	t      testing.TB
	net    *view
	keys   Keys
	die    func(point string) bool
	events []string
	clock  time.Time
	notes  string       // the text of the release notes
	reads  int          // requests to the web
	runs   int          // of the model
	during func()       // while the model runs
	broken func() error // a save that fails, or a kill inside of it
}

func (s *side) RoundTrip(r *http.Request) (*http.Response, error) {
	s.reads++
	kind, body := "application/json", ""
	if strings.HasSuffix(r.URL.Path, ".diff") {
		kind, body = "text/plain", "+ x"
	} else {
		raw, _ := json.Marshal(map[string]string{"tag_name": "v1", "body": s.notes})
		body = string(raw)
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func (s *side) Run(context.Context, string, string) (string, error) {
	s.runs++
	if s.during != nil {
		s.during()
	}
	return "a review", nil
}

// Handle and the other three make a side the log of its engine. An event is the text
// of a line and its values.
func (s *side) Enabled(context.Context, slog.Level) bool { return true }
func (s *side) WithAttrs([]slog.Attr) slog.Handler       { return s }
func (s *side) WithGroup(string) slog.Handler            { return s }
func (s *side) Handle(_ context.Context, r slog.Record) error {
	line := r.Message
	r.Attrs(func(a slog.Attr) bool { line += " " + a.String(); return true })
	s.events = append(s.events, line)
	return nil
}

func (s *side) count(event string) (n int) {
	for _, e := range s.events {
		if strings.HasPrefix(e, event) {
			n++
		}
	}
	return n
}

func newSide(t testing.TB, g *group, self, peer, list string) *side {
	t.Helper()
	s := &side{t: t, net: g.views[self], keys: Keys{Self: self, Peer: peer, People: [2]string{keyP, keyQ}},
		clock: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC), notes: "caf\u00e9"}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- a folder
		t.Fatal(err)
	}
	s.setList(dir, list)
	if err := Begin(dir, pairingID, 0, nil); err != nil {
		t.Fatal(err)
	}
	s.open(dir)
	t.Cleanup(func() { s.Close() })
	return s
}

func pair(t testing.TB, list string) (*group, *side, *side) {
	g := newGroup()
	return g, newSide(t, g, keyA, keyB, list), newSide(t, g, keyB, keyA, list)
}

func (s *side) setList(dir, list string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, listFile), []byte(list), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *side) open(dir string) {
	s.t.Helper()
	s.Engine = must[*Engine](s.t)(Open(dir, pairingID, s.net, s.keys, slog.New(s)))
	s.now = func() time.Time { return s.clock }
	s.pause = func(context.Context) error { return nil }
	s.sync = func(*os.File) error {
		if s.broken != nil {
			return s.broken()
		}
		return nil
	}
	s.jobs = job.Jobs{Web: s, Model: s}
	s.point = func(name string) {
		if s.die != nil && s.die(name) {
			panic(errKilled)
		}
	}
}

var errKilled = errors.New("killed")

// again throws the engine away and starts a new one from the folder.
func (s *side) again() {
	s.t.Helper()
	s.Close()
	s.open(s.dir)
}

// round is one round of the engine. After a kill, and after an error of the transport,
// a new one starts.
func (s *side) round() {
	s.t.Helper()
	defer func() {
		if p := recover(); p != nil {
			if p != errKilled {
				panic(p)
			}
			s.again()
		}
	}()
	if err := s.Round(s.t.Context()); errors.Is(err, errBroken) {
		s.again()
	} else if err != nil {
		s.t.Fatal(err)
	}
}

func rounds(g *group, n int, sides ...*side) {
	for range n {
		for _, s := range sides {
			s.t.Helper()
			s.round()
		}
		g.step()
	}
}

func (s *side) order(name, input string) string {
	s.t.Helper()
	return must[string](s.t)(place(s.dir, name, json.RawMessage(input), func(*os.File) error { return nil }))
}

func (s *side) answer(id string) (a answerFile) {
	s.t.Helper()
	raw := must[[]byte](s.t)(os.ReadFile(filepath.Join(s.dir, answers, id+".json")))
	if err := json.Unmarshal(raw, &a); err != nil {
		s.t.Fatal(err)
	}
	return a
}

// from makes the text of a message that a side could send.
func (s *side) from(change func(*message.Message)) string {
	s.t.Helper()
	m := message.Message{Version: 1, ID: message.NewID(), Kind: message.Order, Sent: s.clock, Job: job.ReleaseNotes, Input: json.RawMessage(goodRepo)}
	if change != nil {
		change(&m)
	}
	return must[string](s.t)(message.Encode(m))
}

// TestKills kills each side one time at each point. The order is accepted one time and
// has one answer, and the group has the two messages one time.
func TestKills(t *testing.T) {
	for _, point := range points {
		for _, victim := range []string{"asks", "works"} {
			t.Run(point+" "+victim, func(t *testing.T) {
				g, a, b := pair(t, goodList)
				s := a
				if victim == "works" {
					s = b
				}
				killed := false
				s.die = func(at string) bool {
					now := at == point && !killed
					killed = killed || now
					return now
				}
				id := a.order(job.CheckPR, goodPull)
				rounds(g, 8, a, b)
				if b.count("accepted") != 1 || a.st.Orders[id].Status != message.Done || a.answer(id).Text != "a review" {
					t.Errorf("a: %q, b: %q", a.events, b.events)
				}
				never := map[string]string{"written": "works", "ordered": "works", "running": "asks", "ran": "asks", "queued": "asks"}
				if killed == (never[point] == victim) {
					t.Errorf("killed: %v", killed)
				}
				if want := 1; b.runs != want && (point != "ran" || b.runs != 2) {
					t.Errorf("the model ran %d times", b.runs)
				}
				if n := len(g.inbox(keyP, keyA)) + len(g.inbox(keyP, keyB)); n != 2 {
					t.Errorf("%d messages are in the group and not 2", n)
				}
				if len(a.st.Outbox)+len(b.st.Outbox)+len(b.st.Jobs) != 0 {
					t.Error("something still waits")
				}
			})
		}
	}
}

// answersStay fails when an answer that was counted is another one now. first has the
// file of each order from the first time.
func (s *side) answersStay(first map[string]string) {
	s.t.Helper()
	for id, o := range s.st.Orders {
		if o.Status == "" {
			continue
		}
		raw := string(must[[]byte](s.t)(os.ReadFile(filepath.Join(s.dir, answers, id+".json"))))
		if first[id] == "" {
			first[id] = raw
		}
		if first[id] != raw {
			s.t.Fatalf("the order %s has a second answer", id)
		}
	}
}

// TestBadNetwork lets two engines work over a transport that loses, doubles, delays and
// reorders, with kills at any point and saves that fail, in many random orders.
func TestBadNetwork(t *testing.T) {
	seeds := 160
	if more, err := strconv.Atoi(os.Getenv("ORCA_PEER_SEEDS")); err == nil {
		seeds = more // for a long run by hand
	}
	const parts = 8
	var all [parts]counts
	t.Run("all", func(t *testing.T) { badNetworks(t, seeds, all[:]) })
	var sum counts
	for _, c := range all {
		sum.orders += c.orders
		sum.failed += c.failed
		sum.lost += c.lost
		sum.kills += c.kills
		sum.saves += c.saves
	}
	t.Logf("%+v", sum)
	if sum.kills == 0 || sum.saves == 0 || sum.lost == 0 {
		t.Error("a fault never came")
	}
	// Only a job that was killed three times fails.
	if sum.failed > sum.orders/50 {
		t.Errorf("%d of %d orders failed", sum.failed, sum.orders)
	}
}

// counts is what happened in some runs of the bad network.
type counts struct{ orders, failed, lost, kills, saves int }

func badNetworks(t *testing.T, seeds int, all []counts) {
	parts := len(all)
	for part := range parts {
		t.Run(strconv.Itoa(part), func(t *testing.T) {
			t.Parallel()
			for seed := part; seed < seeds; seed += parts {
				t.Run(strconv.Itoa(seed), func(t *testing.T) { badNetwork(t, seed, &all[part]) })
			}
		})
	}
}

func badNetwork(t *testing.T, seed int, c *counts) {
	const each = 4 // orders of each side
	g, a, b := pair(t, goodList)
	sides := []*side{a, b}
	g.rand = rand.New(rand.NewPCG(uint64(seed), 2)) // #nosec G404 G115 -- a test
	g.faults = faults{stuck: 0.2, fail: 0.2, gone: 0.1, broken: 0.1, double: 0.3, late: 6, lost: 0.04}
	calm := false
	for _, s := range sides {
		s.die = func(string) bool {
			now := !calm && g.happens(0.04)
			if now {
				c.kills++
			}
			return now
		}
		s.broken = func() error {
			if calm || !g.happens(0.02) {
				return nil
			}
			c.saves++
			if g.happens(0.5) {
				panic(errKilled)
			}
			return errBroken
		}
	}
	ids, first := map[string]*side{}, map[string]string{}
	for n := range 40 {
		if n%5 == 0 && n/5 < each {
			for _, s := range sides {
				if g.happens(0.5) {
					ids[s.order(job.ReleaseNotes, goodRepo)] = s
				} else {
					ids[s.order(job.CheckPR, goodPull)] = s
				}
			}
		}
		for _, s := range sides {
			if g.happens(0.8) { // one side can be off
				s.clock = s.clock.Add(20 * time.Second)
				s.round()
				s.answersStay(first)
			}
		}
		g.step()
	}
	// A message that the transport forgot is sent again at the next start.
	calm, g.faults = true, faults{}
	a.again()
	b.again()
	for range 20 {
		a.clock, b.clock = a.clock.Add(time.Minute), b.clock.Add(time.Minute)
		rounds(g, 1, a, b)
		a.answersStay(first)
		b.answersStay(first)
	}
	show := func() string { return "\na: " + strings.Join(a.events, "\n") + "\nb: " + strings.Join(b.events, "\n") }
	// An order that passed the relay is accepted, and an answer that passed is counted.
	// For all others the owner gets no_answer in the end.
	accepted, answered := map[string]bool{}, map[string]bool{}
	for _, text := range g.passed {
		if m := must[message.Message](t)(message.Decode(text)); m.Kind == message.Order {
			accepted[m.ID] = true
		} else {
			answered[m.Re] = true
		}
	}
	for _, s := range sides {
		s.clock = s.clock.Add(maxAge)
		s.round()
		s.answersStay(first)
	}
	if len(ids) != 2*each {
		t.Fatalf("%d orders", len(ids))
	}
	for id, s := range ids {
		other := a
		if s == a {
			other = b
		}
		c.orders++
		status := s.st.Orders[id].Status
		_, seen := other.st.Seen[id]
		ok := status == noAnswer
		if answered[id] {
			ok = status == message.Done || status == message.Failed
		} else {
			c.lost++
		}
		if status == message.Failed {
			c.failed++
		}
		if !ok || seen != accepted[id] {
			t.Fatalf("order %s has the status %q, passed: %v, accepted: %v, answered: %v%s", id, status, accepted[id], seen, answered[id], show())
		}
	}
	for _, s := range sides {
		// The caps are saved with the job, so they count each time that one was accepted.
		took := s.st.Used["in "+job.ReleaseNotes] + s.st.Used["in "+job.CheckPR]
		if took != len(s.st.Seen) || len(s.st.Orders) != each || len(s.st.Outbox)+len(s.st.Jobs) != 0 {
			t.Fatalf("%d orders were accepted, %d are in the ledger, %d own ones, %d messages and %d jobs wait%s",
				took, len(s.st.Seen), len(s.st.Orders), len(s.st.Outbox), len(s.st.Jobs), show())
		}
	}
}
