package bridge

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
	"github.com/cortexobscura/orca-bridges/peer/internal/fakecore"
)

// buffer can be written and read at the same time.
type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.b.Write(p) }
func (b *buffer) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

// side is one owner: the program with its folder, the app, and what the owner does.
type side struct {
	t      *testing.T
	f      *Folder
	bot    *fakecore.Account
	person *fakecore.Account
	app    *fakecore.Conn
	out    buffer
	log    buffer
	shown  buffer

	to, from *way   // the other owner
	paste    string // what the other owner sends after the link
	say      string // yes is the right group, other is a wrong one, and each other word is written as it is
	asked    []int  // the numbers of the groups
	before   func() // runs before that answer
	term     *terminal
	keys     *keyboard
	reads    atomic.Int32
	during   func(context.Context) // while a job reads the web
	die      func(point string) bool
}

// way is how the two owners talk without the group. It keeps the last link.
type way struct {
	mu   sync.Mutex
	link string
}

func (w *way) set(link string) { w.mu.Lock(); defer w.mu.Unlock(); w.link = link }
func (w *way) get() string     { w.mu.Lock(); defer w.mu.Unlock(); return w.link }

// wait returns the link when there is one.
func (w *way) wait(ctx context.Context) (string, error) {
	for w.get() == "" {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return w.get(), nil
}

type world struct {
	net  *fakecore.Net
	a, b *side
}

// fewRounds is in the place of codeRounds, which takes seconds with the race detector.
const fewRounds = 10

var errKilled = errors.New("killed")

func newWorld(t *testing.T) *world {
	w := &world{net: fakecore.New()}
	w.a, w.b = w.side(t, "a"), w.side(t, "b")
	w.a.to = &way{}
	w.b.from = w.a.to
	return w
}

func (w *world) side(t *testing.T, name string) *side {
	t.Helper()
	s := &side{t: t, bot: w.net.Account("bot " + name), say: "yes"}
	s.person, s.app = w.net.Person("person " + name)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- a folder
		t.Fatal(err)
	}
	s.open(dir)
	return s
}

func (s *side) open(dir string) {
	s.t.Helper()
	f, err := Open(dir, &s.out, newLogger(&s.log))
	if err != nil {
		s.t.Fatal(err)
	}
	f.fetch = func(context.Context, string) (string, error) { return "", nil }
	f.start = func(string, string) (Core, error) { return s.bot.Start(), nil }
	f.sync = func(*os.File) error { s.at("save"); return nil }
	f.point = s.at
	f.web, f.rounds = s, fewRounds
	s.f = f
}

// at kills the program at a point.
func (s *side) at(point string) {
	if s.die != nil && s.die(point) {
		s.die = nil
		s.kill()
		panic(errKilled)
	}
}

func (s *side) kill() {
	if s.bot.Running() {
		s.bot.Conn().Kill()
	}
}

func (s *side) RoundTrip(r *http.Request) (*http.Response, error) {
	s.reads.Add(1)
	if s.during != nil {
		s.during(r.Context())
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"tag_name":"v1","body":"new"}`)), Request: r}, nil
}

var (
	linkForm  = regexp.MustCompile(`https://i\.delta\.chat/#\S+`)
	groupForm = regexp.MustCompile(`write group ([1-6]) of the 6,`)
	wordForm  = regexp.MustCompile(`code: (\S+)`)
)

// Show is what the owner reads, and does with it.
func (s *side) Show(text string) error {
	_, _ = s.shown.Write([]byte(text))
	link := linkForm.FindString(text)
	if word := wordForm.FindStringSubmatch(text); word != nil {
		s.hello(link, word[1])
	} else if link != "" {
		s.to.set(link)
	}
	return nil
}

// hello opens the link of the own bot in the app, and sends the code.
func (s *side) hello(link, word string) {
	ctx := s.t.Context()
	chat, err := s.app.Join(ctx, 1, link)
	if err == nil {
		_, err = s.app.Send(ctx, 1, chat, word, 0)
	}
	if err != nil {
		s.t.Error(err)
	}
}

// Ask asks with the real terminal, so that what was written too early comes there too.
func (s *side) Ask(ctx context.Context, question string) (string, error) {
	if s.term == nil {
		s.keys = &keyboard{side: s, typed: make(chan string), gone: make(chan struct{})}
		s.term = newTerminal(s.keys, func() error { return nil })
		s.t.Cleanup(s.hangUp)
	}
	return s.term.Ask(ctx, question)
}

// hangUp ends the terminal of a program that ended.
func (s *side) hangUp() {
	if s.term != nil {
		close(s.keys.gone)
		close(s.term.ended)
		s.term = nil
	}
}

// keyboard is the other end of the terminal: the owner, who reads a question and writes.
type keyboard struct {
	side  *side
	typed chan string
	rest  string
	gone  chan struct{}
}

func (k *keyboard) Read(p []byte) (int, error) {
	if k.rest == "" {
		select {
		case k.rest = <-k.typed:
		case <-k.gone:
			return 0, io.EOF
		}
	}
	n := copy(p, k.rest)
	k.rest = k.rest[n:]
	return n, nil
}

// Write shows a question, and the owner writes the answer to it.
func (k *keyboard) Write(p []byte) (int, error) {
	s, question := k.side, string(p)
	_, _ = s.shown.Write(p)
	link := strings.Contains(question, "paste the invite link")
	word := s.say
	if number := groupForm.FindStringSubmatch(question); number != nil {
		if s.before != nil {
			s.before()
		}
		codes := codeForm.FindAllString(s.shown.String(), -1)
		groups, n := strings.Fields(codes[len(codes)-1]), int(number[1][0]-'0')
		s.asked = append(s.asked, n)
		switch word {
		case "yes":
			word = groups[n-1]
		case "other":
			word = groups[n%codeGroups]
		}
	}
	if word == "-" && !link {
		return len(p), nil // the owner writes nothing
	}
	go func() {
		if link {
			text, err := s.from.wait(s.t.Context())
			if err != nil {
				return
			}
			word = text + s.paste
		}
		select {
		case k.typed <- word + "\n":
		case <-k.gone:
		}
	}()
	return len(p), nil
}

// try runs a command, and returns errKilled when it was killed.
func (s *side) try(run func(context.Context) error) (err error) {
	defer func() {
		if p := recover(); p == errKilled {
			err = errKilled
		} else if p != nil {
			panic(p)
		}
	}()
	s.hangUp() // the terminal of the program before
	// No clock but the one of the test: what hangs ends at once.
	ctx, cancel := context.WithTimeout(s.t.Context(), 24*time.Hour)
	defer cancel()
	return run(ctx)
}

func (s *side) setup() {
	s.t.Helper()
	if err := s.f.Setup(s.t.Context(), s, "relay.example.org", "my bot"); err != nil {
		s.t.Fatal(err)
	}
}

func (s *side) pair(how How) error {
	return s.try(func(ctx context.Context) error { return s.f.Pair(ctx, s, how) })
}

// pairUp pairs both sides. Each one starts again after a kill.
func (w *world) pairUp(t *testing.T) {
	t.Helper()
	var all sync.WaitGroup
	for _, s := range []*side{w.a, w.b} {
		all.Go(func() {
			for try := 0; ; try++ {
				err := s.pair(How{Join: s == w.b})
				if err == nil {
					return
				}
				if err != errKilled || try > 3 {
					t.Error(err)
					return
				}
				p, loadErr := s.f.load()
				if _, err := s.f.ready(); loadErr != nil || (err == nil) != p.complete() {
					t.Errorf("after a kill: %+v, %v, %v", p, loadErr, err)
				}
				s.open(s.f.dir)
			}
		})
	}
	all.Wait()
	if t.Failed() {
		t.FailNow()
	}
	w.same(t)
}

// same checks a pairing: the same four keys on both sides, each one in its place, the same
// code, and no link that works.
func (w *world) same(t *testing.T) {
	t.Helper()
	a, b := w.a.pairing(), w.b.pairing()
	if a.Self != w.a.bot.Key || a.Peer != w.b.bot.Key || a.Owner != w.a.person.Key || a.PeerOwner != w.b.person.Key ||
		b.Self != a.Peer || b.Peer != a.Self || b.Owner != a.PeerOwner || b.PeerOwner != a.Owner {
		t.Fatalf("the keys are wrong: %+v and %+v", a, b)
	}
	if one, two := code(a.keys(), 1), code(b.keys(), 1); one != two {
		t.Errorf("the codes are %s and %s", one, two)
	}
	if w.a.bot.Open(a.Chat) {
		t.Error("the link of the group still works")
	}
}

func (s *side) pairing() pairing {
	s.t.Helper()
	p, err := s.f.load()
	if err != nil {
		s.t.Fatal(err)
	}
	return p
}

// run runs the program for some time, and returns its error.
func (s *side) run(d time.Duration) error {
	ctx, cancel := context.WithTimeout(s.t.Context(), d)
	defer cancel()
	return s.f.Run(ctx)
}

// both runs both programs for some time.
func (w *world) both(t *testing.T, d time.Duration) {
	t.Helper()
	var all sync.WaitGroup
	for _, s := range []*side{w.a, w.b} {
		all.Go(func() {
			if err := s.run(d); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
}

const list = `{"jobs":{"release-notes":{"repos":["example/tool"],"a_day":10}}}`

func (s *side) write(name, text string) {
	s.t.Helper()
	if err := os.WriteFile(s.f.in(name), []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// order orders release notes, and returns what looks for the answer.
func (s *side) order() (answered func() bool) {
	s.t.Helper()
	old := s.files("answers")
	if err := s.f.Ask("release-notes", []byte(`{"repo":"example/tool"}`)); err != nil {
		s.t.Fatal(err)
	}
	return func() bool {
		for _, name := range s.files("answers") {
			if !slices.Contains(old, name) {
				raw, _ := os.ReadFile(s.f.in("answers/" + name))
				return strings.Contains(string(raw), `"status":"done"`)
			}
		}
		return false
	}
}

func (s *side) files(folder string) (names []string) {
	all, _ := os.ReadDir(s.f.in(folder))
	for _, one := range all {
		names = append(names, one.Name())
	}
	return names
}

func (s *side) logged(text string) bool { return strings.Contains(s.log.String(), text) }

// paired is a world after setup and pairing, with a job list on both sides.
func paired(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	for _, s := range []*side{w.a, w.b} {
		s.setup()
		s.write("jobs.json", list)
	}
	w.pairUp(t)
	return w
}

func inBubble(t *testing.T, name string, test func(*testing.T)) {
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, test)
	})
}

var _ Core = (*fakecore.Conn)(nil)
var _ Core = (*deltachat.Client)(nil)
