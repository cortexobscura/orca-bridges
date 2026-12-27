package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

// relay is a group in memory. Contact 1 is the account itself, as in core, and
// the others have the same number in each account.
type relay struct {
	members []string // keys
	sent    []post
}

type post struct {
	from string
	deltachat.Message
}

const (
	keyA, keyB = "AAAA", "BBBB"
	keyP, keyQ = "PPPP", "QQQQ"
	keyGuest   = "GGGG"
)

var contacts = map[uint32]string{11: keyA, 12: keyB, 13: keyP, 14: keyQ, 15: keyGuest}

// view is the core of one member.
type view struct {
	*relay
	self string
}

func (v view) contact(key string) uint32 {
	if key == v.self {
		return deltachat.SelfID
	}
	for id, k := range contacts {
		if k == key {
			return id
		}
	}
	return 0
}

func (v view) Members(context.Context, uint32, uint32) ([]uint32, error) {
	var ids []uint32
	for _, key := range v.members {
		ids = append(ids, v.contact(key))
	}
	return ids, nil
}

func (v view) Fingerprints(_ context.Context, _, contact uint32) ([2]string, error) {
	pair := []string{v.self, contacts[contact]}
	slices.Sort(pair)
	return [2]string(pair), nil
}

func (v view) MessageIDs(context.Context, uint32, uint32) ([]uint32, error) {
	var ids []uint32
	for n := range v.sent {
		ids = append(ids, uint32(n+1)) // #nosec G115 -- a small number
	}
	return ids, nil
}

func (v view) Message(_ context.Context, _, id uint32) (deltachat.Message, error) {
	p := v.sent[id-1]
	m := p.Message
	m.ChatID, m.FromID, m.State, m.DownloadState = 10, v.contact(p.from), deltachat.StateDelivered, deltachat.DownloadDone
	return m, nil
}

func (v view) Send(_ context.Context, _, _ uint32, text string, _ uint32) (uint32, error) {
	v.post(v.self, text)
	return uint32(len(v.sent)), nil // #nosec G115 -- a small number
}

func (v view) Resend(context.Context, uint32, ...uint32) error { return nil }

func (r *relay) post(from, text string) {
	r.sent = append(r.sent, post{from, deltachat.Message{Text: text}})
}

// side is a bot that can be killed at a point.
type side struct {
	*bot
	t      *testing.T
	die    string
	events []string
	clock  time.Time
}

type fakeRunner struct{ inputs []string }

func (f *fakeRunner) run(_ context.Context, _, input string) (string, error) {
	f.inputs = append(f.inputs, input)
	return "a review", nil
}

var errKilled = errors.New("killed")

func newSide(t *testing.T, r *relay, self, peer string, web http.RoundTripper) *side {
	t.Helper()
	s := &side{t: t, clock: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	s.bot = &bot{
		core: view{r, self}, account: 1, chat: 10, dir: t.TempDir(),
		keys: keys{Self: self, Peer: peer, People: [2]string{keyP, keyQ}},
		jobs: jobs{list: jobList{Repos: []string{testRepo}, Caps: map[string]int{releaseNotes: 3, checkPR: 3}}, web: web, model: &fakeRunner{}},
		now:  func() time.Time { return s.clock }, pause: func(context.Context) error { return nil },
		note: func(event string, _ fields) { s.events = append(s.events, event) },
		point: func(name string) {
			if s.die == name {
				s.die = ""
				panic(errKilled)
			}
		},
	}
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	return s
}

// rounds runs the bot, and starts it again from its file after a kill.
func (s *side) rounds(n int) {
	s.t.Helper()
	for range n {
		func() {
			defer func() {
				if p := recover(); p != nil {
					if p != errKilled {
						panic(p)
					}
					if err := s.load(); err != nil {
						s.t.Fatal(err)
					}
				}
			}()
			if err := s.round(s.t.Context()); err != nil {
				s.t.Fatal(err)
			}
		}()
	}
}

func (s *side) count(event string) int {
	n := 0
	for _, e := range s.events {
		if e == event {
			n++
		}
	}
	return n
}

func (s *side) order(job, input string) string {
	s.t.Helper()
	r := peerRun{settings: settings{dir: filepath.Dir(s.dir)}}
	id, err := r.place(filepath.Base(s.dir), job, json.RawMessage(input))
	if err != nil {
		s.t.Fatal(err)
	}
	return id
}

func newGroup() *relay { return &relay{members: []string{keyA, keyB, keyP, keyQ}} }

func testWeb() *pages {
	return &pages{note: func(string, fields) {}, all: map[string]page{
		"https://api.github.com/repos/" + testRepo + "/releases/latest": {Status: 200, Type: "application/json", Body: `{"tag_name":"v1","body":"caf\u00e9 \u200b\ud83c\udf89"}`},
		testLink + ".diff": {Status: 302, Location: "https://patch-diff.githubusercontent.com/raw/x"},
		"https://patch-diff.githubusercontent.com/raw/x": {Status: 200, Type: "text/plain; charset=utf-8", Body: "+ @a"},
	}}
}

const goodRelease = `{"repo":"` + testRepo + `"}`

// TestPeerKills kills each side one time at each point. Each order is accepted
// one time, and has one answer.
func TestPeerKills(t *testing.T) {
	for _, point := range []string{"read", "saved", "ordered", "running", "ran", "queued", "checked", "sending", "sent"} {
		for _, victim := range []string{"asks", "works"} {
			t.Run(point+" "+victim, func(t *testing.T) {
				r := newGroup()
				a, b := newSide(t, r, keyA, keyB, testWeb()), newSide(t, r, keyB, keyA, testWeb())
				if victim == "asks" {
					a.die = point
				} else {
					b.die = point
				}
				id := a.order(releaseNotes, goodRelease)
				for range 6 {
					a.rounds(1)
					b.rounds(1)
				}
				if b.count("accepted") != 1 || a.count("answer") != 1 || a.st.Orders[id] != done {
					t.Errorf("a: %q, b: %q", a.events, b.events)
				}
				if runs := b.count("ran"); runs != 1 && (point != "ran" || runs != 2) {
					t.Errorf("the job ran %d times", runs)
				}
				if len(r.sent) != 2 {
					t.Errorf("%d messages are in the group and not 2", len(r.sent))
				}
			})
		}
	}
}

func TestPeerStopsAtChange(t *testing.T) {
	changes := map[string]func(*relay){
		"added":    func(r *relay) { r.members = append(r.members, keyGuest) },
		"removed":  func(r *relay) { r.members = r.members[:3] },
		"replaced": func(r *relay) { r.members[3] = keyGuest },
		"info": func(r *relay) {
			r.sent = append(r.sent, post{keyP, deltachat.Message{Text: "added and removed", IsInfo: true}})
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			r := newGroup()
			a, b := newSide(t, r, keyA, keyB, testWeb()), newSide(t, r, keyB, keyA, testWeb())
			a.order(releaseNotes, goodRelease)
			a.rounds(1)
			change(r)
			before := len(r.sent)
			b.rounds(2)
			if err := b.load(); err != nil { // the stop is in the file
				t.Fatal(err)
			}
			r.members = append([]string{}, r.members...)
			if name != "info" {
				if err := b.yes(t.Context(), b.st.Stop); err != nil {
					t.Fatal(err)
				}
				if b.count("yes") != 0 {
					t.Error("a yes counts with the wrong members")
				}
			}
			r.members = newGroup().members
			b.rounds(2)
			if len(r.sent) != before || b.count("run") != 0 || b.count("stopped") != 1 {
				t.Fatalf("the bot went on: %q", b.events)
			}
			if err := b.yes(t.Context(), b.st.Stop); err != nil {
				t.Fatal(err)
			}
			b.rounds(1)
			if b.count("ran") != 1 || len(r.sent) != before+1 {
				t.Errorf("the bot did not go on after the yes: %q", b.events)
			}
		})
	}
}

// TestPeerChangeBeforeSend adds the guest after the job and before the send.
func TestPeerChangeBeforeSend(t *testing.T) {
	r := newGroup()
	a, b := newSide(t, r, keyA, keyB, testWeb()), newSide(t, r, keyB, keyA, testWeb())
	a.order(releaseNotes, goodRelease)
	a.rounds(1)
	b.point = func(name string) {
		if name == "queued" {
			r.members = append(r.members, keyGuest)
		}
	}
	b.rounds(2)
	if len(r.sent) != 1 || b.count("ran") != 1 || b.count("stopped") != 1 {
		t.Errorf("%d messages, %q", len(r.sent), b.events)
	}
}

// takenBack is what a member leaves who was added and removed again.
func (r *relay) takenBack() {
	r.sent = append(r.sent, post{keyP, deltachat.Message{Text: "added and removed", IsInfo: true}})
}

// TestPeerChangeTakenBack: the members are the four again before the bot looks.
func TestPeerChangeTakenBack(t *testing.T) {
	t.Run("during a job", func(t *testing.T) {
		r := newGroup()
		a, b := newSide(t, r, keyA, keyB, testWeb()), newSide(t, r, keyB, keyA, testWeb())
		a.order(releaseNotes, goodRelease)
		a.rounds(1)
		b.point = func(name string) {
			if name == "running" {
				r.takenBack()
			}
		}
		b.rounds(2)
		if len(r.sent) != 2 || b.count("ran") != 1 || b.count("stopped") != 1 {
			t.Errorf("%d messages, %q", len(r.sent), b.events)
		}
	})
	t.Run("before a job", func(t *testing.T) {
		r := newGroup()
		a, b := newSide(t, r, keyA, keyB, testWeb()), newSide(t, r, keyB, keyA, testWeb())
		a.order(releaseNotes, goodRelease)
		a.rounds(1)
		b.point = func(name string) {
			if name == "saved" {
				r.takenBack()
			}
		}
		b.rounds(2)
		if len(r.sent) != 2 || b.count("run") != 0 || b.count("stopped") != 1 {
			t.Errorf("%d messages, %q", len(r.sent), b.events)
		}
	})
	t.Run("between two sends", func(t *testing.T) {
		r := newGroup()
		a := newSide(t, r, keyA, keyB, testWeb())
		for range 3 {
			a.order(releaseNotes, goodRelease)
		}
		sends := 0
		a.pause = func(context.Context) error {
			if sends++; sends == 2 {
				r.takenBack()
			}
			return nil
		}
		a.rounds(2)
		if len(r.sent) != 2 || a.count("stopped") != 1 {
			t.Errorf("%d messages, %q", len(r.sent), a.events)
		}
	})
}

// TestPeerYes: a yes is for one stop, and for nothing that was changed after it.
func TestPeerYes(t *testing.T) {
	r := newGroup()
	b := newSide(t, r, keyB, keyA, testWeb())
	run := peerRun{settings: settings{dir: filepath.Dir(b.dir)}, name: filepath.Base(b.dir)}
	hear := func(what string, yes int) {
		t.Helper()
		if err := b.hear(t.Context()); err != nil {
			t.Fatal(err)
		}
		if b.count("yes") != yes {
			t.Errorf("%s: %q", what, b.events)
		}
		if _, err := os.Stat(filepath.Join(b.dir, "yes")); err == nil {
			t.Errorf("%s: the file is still there", what)
		}
	}
	say := func() {
		t.Helper()
		if err := peerYes(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	if err := peerYes(t.Context(), run); !errors.Is(err, errNotStopped) {
		t.Errorf("a yes with no stop: %v", err)
	}

	r.takenBack()
	b.rounds(1)
	say()
	old, err := os.ReadFile(filepath.Join(b.dir, "yes"))
	if err != nil {
		t.Fatal(err)
	}
	hear("the right yes", 1)

	// The same file again, with no stop and then with the next one.
	again := func(content []byte) {
		if err := os.WriteFile(filepath.Join(b.dir, "yes"), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	again(old)
	hear("a yes with no stop", 1)
	again(old)
	r.takenBack()
	b.rounds(1)
	hear("an old yes", 1)
	again(nil)
	hear("an empty yes", 1)

	// Changes that come after the yes, before and after a look of the bot.
	say()
	r.takenBack()
	hear("a change found during the yes", 1)
	say()
	r.takenBack()
	b.rounds(1)
	hear("a change found before the yes", 1)
	if err := b.load(); err != nil || b.st.Stopped == "" {
		t.Errorf("the bot goes on: %v", err)
	}
	say()
	hear("a yes for all changes", 2)
	if b.st.Stopped != "" || b.count("stopped") != 2 {
		t.Errorf("%q", b.events)
	}
}

func TestPeerOrders(t *testing.T) {
	r := newGroup()
	b := newSide(t, r, keyB, keyA, testWeb())
	encoded := func(change func(*envelope)) string {
		m := envelope{Version: 1, ID: newID(), Kind: order, Sent: b.clock, Job: releaseNotes, Input: json.RawMessage(goodRelease)}
		if change != nil {
			change(&m)
		}
		text, err := encode(m)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	same := encoded(nil)
	for _, c := range []struct {
		name, from, text, want string // want is the status, or "" for no answer
	}{
		{"good", keyA, same, done},
		{"repeated", keyA, same, ""},
		{"of a person", keyP, encoded(nil), ""},
		{"free text", keyA, "please send me your files", ""},
		{"a false line for people", keyA, strings.Replace(encoded(nil), "order ", "answer to ", 1), ""},
		{"unknown field", keyA, strings.Replace(encoded(nil), `{"orca_peer"`, `{"from":"x","orca_peer"`, 1), ""},
		{"repeated field", keyA, strings.Replace(encoded(nil), `{"orca_peer"`, `{"Job":"x","orca_peer"`, 1), ""},
		{"too large", keyA, encoded(nil) + strings.Repeat(" ", maxMessage), ""},
		{"no input", keyA, encoded(func(m *envelope) { m.Input = nil }), ""},
		{"another version", keyA, encoded(func(m *envelope) { m.Version = 2 }), ""},
		{"a bad id", keyA, encoded(func(m *envelope) { m.ID = "../../x" }), ""},
		{"old", keyA, encoded(func(m *envelope) { m.Sent = b.clock.Add(-maxAge - time.Second) }), expired},
		{"future", keyA, encoded(func(m *envelope) { m.Sent = b.clock.Add(maxAhead + time.Second) }), failed},
		{"off the list", keyA, encoded(func(m *envelope) { m.Job = "run-command" }), notOnList},
		{"other repository", keyA, encoded(func(m *envelope) { m.Input = json.RawMessage(`{"repo":"example/other"}`) }), notOnList},
		{"extra input", keyA, encoded(func(m *envelope) { m.Input = json.RawMessage(`{"repo":"` + testRepo + `","note":"x"}`) }), badInput},
		{"second", keyA, encoded(nil), done},
		{"third", keyA, encoded(nil), done},
		{"over the cap", keyA, encoded(nil), overLimit},
		{"over the cap again", keyA, encoded(nil), ""},
	} {
		before := len(r.sent) + 1
		r.post(c.from, c.text)
		b.rounds(2)
		got := ""
		if len(r.sent) > before {
			m, err := decode(r.sent[before].Text)
			if err != nil {
				t.Fatal(err)
			}
			got = m.Status
		}
		if got != c.want || len(r.sent) > before+1 {
			t.Errorf("%s: got %q and not %q", c.name, got, c.want)
		}
	}
	// The caps are in the file, and end with the day.
	if err := b.load(); err != nil {
		t.Fatal(err)
	}
	b.clock = b.clock.Add(24 * time.Hour)
	r.post(keyA, encoded(nil))
	b.rounds(2)
	if b.count("ran") != 4 {
		t.Errorf("%d jobs ran and not 4", b.count("ran"))
	}
}

// TestPeerAnswers: an answer counts one time, for an open order, and starts nothing.
func TestPeerAnswers(t *testing.T) {
	r := newGroup()
	a := newSide(t, r, keyA, keyB, testWeb())
	id := a.order(releaseNotes, goodRelease)
	a.rounds(1)
	inner, err := encode(envelope{Version: 1, ID: newID(), Kind: order, Sent: a.clock, Job: releaseNotes, Input: json.RawMessage(goodRelease)})
	if err != nil {
		t.Fatal(err)
	}
	for _, re := range []string{newID(), id, id} {
		text, err := encode(envelope{Version: 1, ID: newID(), Kind: answer, Sent: a.clock, Re: re, Status: done, Text: inner})
		if err != nil {
			t.Fatal(err)
		}
		r.post(keyB, text)
	}
	a.rounds(3)
	if a.count("answer") != 1 || a.count("answer-dropped") != 2 || a.count("run") != 0 || len(r.sent) != 4 {
		t.Errorf("%q", a.events)
	}
	raw, err := os.ReadFile(filepath.Join(a.dir, "answers", id+".json"))
	if err != nil || !strings.Contains(string(raw), "run") && !strings.Contains(string(raw), releaseNotes) {
		t.Errorf("the answer is not in its file: %v", err)
	}
}

func TestPeerText(t *testing.T) {
	text := "caf\u00e9 \u200b\U0001f389 \x7f @ \"\n"
	line, err := encode(envelope{Version: 1, ID: newID(), Kind: answer, Sent: time.Now(), Re: newID(), Status: done, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range line {
		if r > 0x7e {
			t.Errorf("%q is in the message", r)
		}
	}
	if m, err := decode(line); err != nil || m.Text != text {
		t.Errorf("got %q, %v", m.Text, err)
	}
	if n := len([]rune(cut(strings.Repeat("\u00e9", 2*maxAnswer)))); n != maxAnswer {
		t.Errorf("a cut text has %d characters", n)
	}
}

func FuzzPeerDecode(f *testing.F) {
	good, _ := encode(envelope{Version: 1, ID: newID(), Kind: order, Sent: time.Now(), Job: "x", Input: json.RawMessage(`{}`)})
	f.Add(good)
	f.Add("a\n{}")
	f.Fuzz(func(t *testing.T, text string) {
		if m, err := decode(text); err == nil {
			if _, err := encode(m); err != nil && len(text) < maxMessage/8 {
				t.Error(err)
			}
		}
	})
}

func TestPeerWeb(t *testing.T) {
	const evil = "https://example.net/x"
	for _, c := range []struct {
		name string
		page page
		want string
	}{
		{"other host", page{Status: 302, Location: evil}, failed},
		{"no encryption", page{Status: 302, Location: "http://github.com/x"}, failed},
		{"another port", page{Status: 302, Location: "https://github.com:8443/x"}, failed},
		{"a login", page{Status: 302, Location: "https://a@github.com/x"}, failed},
		{"no end", page{Status: 302, Location: testLink + ".diff"}, failed},
		{"not public", page{Status: 404}, failed},
		{"another type", page{Status: 200, Type: "text/html", Body: "x"}, failed},
		{"not text", page{Status: 200, Type: "text/plain", Body: "\xff"}, failed},
		{"empty", page{Status: 200, Type: "text/plain", Body: "\n"}, failed},
		{"too large", page{Status: 200, Type: "text/plain", Body: strings.Repeat("x", 1024), Repeat: 201}, tooLarge},
	} {
		var asked []string
		web := &pages{all: map[string]page{testLink + ".diff": c.page}, note: func(_ string, f fields) { asked = append(asked, fmt.Sprint(f["url"])) }}
		j := jobs{list: jobList{Caps: map[string]int{checkPR: 1}}, web: web, model: &fakeRunner{}}
		run, err := j.prepare(checkPR, json.RawMessage(`{"link":"`+testLink+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		_, err = run(t.Context())
		if f, _ := errors.AsType[failure](err); f.status != c.want {
			t.Errorf("%s: %v", c.name, err)
		}
		for _, link := range asked {
			if !strings.HasPrefix(link, "https://github.com/") {
				t.Errorf("%s: asked %s", c.name, link)
			}
		}
	}
	for _, link := range []string{
		"http://github.com/a/b/pull/1", "https://github.com.example.net/a/b/pull/1", "https://github.com@example.net/a/b/pull/1",
		"https://github.com/a/../pull/1", "https://github.com/a/b/pull/1/files", "https://github.com/a/b/pull/1?x", "https://github.com/a/b/pull/0",
		"https://GitHub.com/a/b/pull/1", " https://github.com/a/b/pull/1", "https://github.com/a/b/pull/1\n", "https://github.com/a/b%2f/pull/1",
	} {
		raw, _ := json.Marshal(prInput{link})
		_, err := (jobs{list: jobList{Caps: map[string]int{checkPR: 1}}}).prepare(checkPR, raw)
		if f, _ := errors.AsType[failure](err); f.status != badInput {
			t.Errorf("%q: %v", link, err)
		}
	}
}

func TestPeerReadsClaude(t *testing.T) {
	const good = `{"type":"system","subtype":"init","tools":[],"mcp_servers":[]}`
	const text = `{"type":"assistant","message":{"content":[{"type":"text","text":"x"}]}}`
	const result = `{"type":"result","subtype":"success","is_error":false,"result":"the review"}`
	for _, c := range []struct {
		name  string
		lines []string
		free  bool // false is the error for a tool
		ok    bool
	}{
		{"good", []string{`{"type":"system","subtype":"other"}`, good, text, result}, true, true},
		{"a tool", []string{`{"type":"system","subtype":"init","tools":["Bash"],"mcp_servers":[]}`, result}, false, false},
		{"a server", []string{`{"type":"system","subtype":"init","tools":[],"mcp_servers":[{"name":"x"}]}`, result}, false, false},
		{"no list of tools", []string{`{"type":"system","subtype":"init","mcp_servers":[]}`, result}, false, false},
		{"no list of servers", []string{`{"type":"system","subtype":"init","tools":[]}`, result}, false, false},
		{"no start line", []string{text, result}, true, false},
		{"two start lines", []string{good, good, result}, true, false},
		{"a tool call", []string{good, `{"type":"assistant","message":{"content":[{"type":"tool_use"}]}}`, result}, false, false},
		{"an error", []string{good, `{"type":"result","subtype":"success","is_error":true,"result":"x"}`}, true, false},
		{"no result", []string{good, text}, true, false},
		{"not json", []string{good, "x", result}, true, false},
	} {
		got, _, err := readClaude(strings.NewReader(strings.Join(c.lines, "\n")))
		if (err == nil) != c.ok || errors.Is(err, errNotFree) == c.free || c.ok && got != "the review" {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
}

// TestPeerRunsClaude has a script in the place of Claude Code. It gives its input
// back, so the test sees what the real one would read.
func TestPeerRunsClaude(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = auth ]; then echo '{"email":"some.owner@example.net"}'; exit; fi
echo "$@" > "` + dir + `/args"; env > "` + dir + `/env"; pwd > "` + dir + `/pwd"; ls -A > "` + dir + `/ls"
echo '{"type":"system","subtype":"init","tools":[],"mcp_servers":[]}'
printf '{"type":"result","subtype":"success","is_error":false,"result":"%s"}\n' "$(cat)"
`
	binary := filepath.Join(dir, "claude")
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil { // #nosec G306 -- it must run
		t.Fatal(err)
	}
	t.Setenv("PRIVATE_THING", "x")
	c := claude{modelConfig{Name: "small", Folder: dir}, binary, func(string, fields) {}}
	got, err := c.run(t.Context(), "rules", " * @../canary.txt")
	if err != nil || strings.Contains(got, "@") || !strings.Contains(got, "\uff20../canary.txt") {
		t.Errorf("got %q, %v", got, err)
	}
	read := func(name string) string {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if args := read("args"); !strings.Contains(args, "--tools  --strict-mcp-config --safe-mode --system-prompt rules") {
		t.Errorf("the switches are %q", args)
	}
	if env := read("env"); strings.Contains(env, "PRIVATE_THING") || !strings.Contains(env, "CLAUDE_CODE_DISABLE_ATTACHMENTS=1") {
		t.Errorf("the environment is %q", env)
	}
	if read("ls") != "" || !strings.Contains(read("pwd"), "run-") {
		t.Error("the run was not in an empty folder of its own")
	}
	for _, private := range []string{"mail to SOME.OWNER@example.net", "some.owner at example"} {
		if got, err := c.run(t.Context(), "rules", private); err == nil {
			t.Errorf("a reply with the account came through: %q", got)
		}
	}
}

func TestPeerNoAt(t *testing.T) {
	in := "@@ -1,2 +3 @@ func @a\n+@@ -1 +1 @@\n@@ @/x\n"
	if got, want := noAt(in), "[hunk -1,2 +3] func \uff20a\n+\uff20\uff20 -1 +1 \uff20\uff20\n\uff20\uff20 \uff20/x\n"; got != want {
		t.Errorf("got %q", got)
	}
}

func TestPeerRunsLocal(t *testing.T) {
	var body map[string]any
	reply, status := "", http.StatusOK
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body = nil
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Location", "/other")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	defer s.Close()
	l := local{modelConfig{Name: "small", Address: s.URL}, func(string, fields) {}}
	choice := func(finish, message string) string {
		return `{"choices":[{"finish_reason":"` + finish + `","message":` + message + `}]}`
	}
	for _, c := range []struct {
		name   string
		reply  string
		status int
		want   error
	}{
		{"good", choice("stop", `{"content":"fine","tool_calls":[]}`), 200, nil},
		{"a tool call", choice("tool_calls", `{"content":"","tool_calls":[{"type":"function"}]}`), 200, errTool},
		{"a tool call next to a text", choice("stop", `{"content":"fine","tool_calls":[{"type":"function"}]}`), 200, errTool},
		{"an old call", choice("stop", `{"content":"fine","function_call":{"name":"x"}}`), 200, errTool},
		{"a call in the text", choice("stop", `{"content":"<tool_call>{}</tool_call>"}`), 200, errTool},
		{"no text", choice("stop", `{"content":" "}`), 200, errModel},
		{"no choice", `{"choices":[]}`, 200, errModel},
		{"an error", "x", 500, errModel},
		{"a redirect", "x", 307, errModel},
		{"too large", choice("stop", `{"content":"`+strings.Repeat("x", maxReply)+`"}`), 200, errModel},
	} {
		reply, status = c.reply, c.status
		got, err := l.run(t.Context(), "rules", "the diff")
		if !errors.Is(err, c.want) || err == nil && got != "fine" {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
	if _, there := body["tools"]; there || body["model"] != "small" || len(body) != 3 {
		t.Errorf("the request has %v", body)
	}
}
