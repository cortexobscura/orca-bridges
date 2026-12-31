package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
)

const (
	botID  = "00000000-0000-4000-8000-000000000001"
	chatID = "00000000-0000-4000-8000-000000000002"
	boxID  = "term_00000000-0000-4000-8000-000000000003"

	token = "fake-token-1"

	alice = "alice@one.test"
	bob   = "bob@two.test"
)

func offline() error { return &orca.Error{Code: "runtime_unavailable", Unsent: true} }

// sent is a post of the bot.
type sent struct {
	masto.Post
	status  masto.Status
	deleted bool
}

// fakeServer is a server with its accounts and posts. Its ids are numbers, and they start
// just before one with more digits. It stays when a bridge ends.
type fakeServer struct {
	mu       sync.Mutex
	http     *httptest.Server
	accounts []masto.Account // the first one is the bot
	last     int
	notes    []masto.Notification
	hidden   map[string]bool // notifications that take room in a page and are not in it
	out      []*sent
	calls    map[string]int
	types    []string
	limit    int
	// fault says what happens to a call: "" is nothing, a number is this error, "lost" does
	// the work and ends the connection, and "cut" ends it before the work.
	fault func(call string) string
	// spoil changes a post of the bot before the server says how it took it.
	spoil func(s *masto.Status)
}

func newServer(t *testing.T) *fakeServer {
	f := &fakeServer{last: 95, calls: map[string]int{}, hidden: map[string]bool{}, types: []string{"text/plain", markdown}, limit: 500}
	f.http = httptest.NewServer(f)
	t.Cleanup(f.http.Close)
	for _, acct := range []string{"kali", "alice", bob, "mallory", "alice@bad.test"} {
		name, _, _ := strings.Cut(acct, "@")
		f.accounts = append(f.accounts, masto.Account{ID: "id-" + acct, Username: name, Acct: acct, URL: "https://one.test/@" + name})
	}
	return f
}

func (f *fakeServer) set(change func()) { f.mu.Lock(); defer f.mu.Unlock(); change() }

func (f *fakeServer) count(call string) int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls[call] }

func (f *fakeServer) account(acct string) *masto.Account {
	for i := range f.accounts {
		if a := &f.accounts[i]; a.Acct == acct || a.Acct+"@one.test" == acct {
			return a
		}
	}
	return nil
}

func (f *fakeServer) id() string { f.last++; return strconv.Itoa(f.last) }

// write is a direct post to the bot. change can make something else of it.
func (f *fakeServer) write(from, words string, change ...func(*masto.Notification)) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := *f.account(from)
	s := masto.Status{ID: f.id(), Visibility: masto.Direct, Account: a, CreatedAt: time.Now(),
		Content: `<p><a href="https://one.test/@kali" class="mention">@<span>kali</span></a> ` + html.EscapeString(words) + `</p>`}
	n := masto.Notification{ID: f.id(), Type: "mention", Account: a, Status: &s}
	for _, c := range change {
		c(&n)
	}
	f.notes = append(f.notes, n)
	return s.ID
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := map[string]string{"/api/v1/accounts/verify_credentials": "self", "/api/v2/instance": "instance", "/api/v1/accounts/search": "search",
		"/api/v1/notifications": "read", "/api/v1/statuses": "post"}[r.URL.Path]
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/statuses/"), "/context")
	switch {
	case r.Method == "DELETE":
		call = "delete"
	case strings.HasSuffix(r.URL.Path, "/context"):
		call = "look"
	}
	f.calls[call]++
	fault := ""
	if f.fault != nil {
		fault = f.fault(call)
	}
	if r.Header.Get("Authorization") != "Bearer "+token {
		fault = "401"
	}
	if code, err := strconv.Atoi(fault); err == nil {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"error":"no"}`))
		return
	}
	if fault == "cut" {
		panic(http.ErrAbortHandler)
	}
	var answer any
	switch call {
	case "self":
		answer = f.accounts[0]
	case "instance":
		answer = map[string]any{"domain": "one.test", "configuration": map[string]any{"statuses": map[string]any{"max_characters": f.limit, "supported_mime_types": f.types}}}
	case "search":
		found := []masto.Account{}
		name, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Query().Get("q"), "@"), "@")
		for _, a := range f.accounts { // as a real one, it also gives what only looks alike
			if strings.HasPrefix(a.Acct, name) {
				found = append(found, a)
			}
		}
		answer = found
	case "read":
		answer = f.page(w, r)
	case "post":
		var p masto.Post
		_ = json.NewDecoder(r.Body).Decode(&p)
		p.Key = r.Header.Get("Idempotency-Key")
		answer = f.take(p)
	case "look":
		under := []masto.Status{}
		for _, s := range f.out {
			if !s.deleted && s.ReplyTo == id {
				under = append(under, s.status)
			}
		}
		answer = map[string]any{"descendants": under}
	case "delete":
		for _, s := range f.out {
			s.deleted = s.deleted || s.status.ID == id
		}
		answer = map[string]any{}
	}
	if fault == "lost" {
		panic(http.ErrAbortHandler)
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func (f *fakeServer) page(w http.ResponseWriter, r *http.Request) []masto.Notification {
	number := func(name string, or int) int {
		if n, err := strconv.Atoi(r.URL.Query().Get(name)); err == nil {
			return n
		}
		return or
	}
	low, high, page, seen := number("since_id", 0), number("max_id", 1<<30), []masto.Notification{}, 0
	for _, n := range slices.Backward(f.notes) {
		id, _ := strconv.Atoi(n.ID)
		if id <= low || id >= high {
			continue
		}
		if seen == min(number("limit", 20), 4) { // smaller than what the bridge asks for
			break
		}
		if seen++; !f.hidden[n.ID] {
			page = append(page, n)
		}
		w.Header().Set("Link", `<https://one.test/api/v1/notifications?max_id=`+n.ID+`>; rel="next"`)
	}
	return page
}

// bareName finds a name with no backslash in front of its @, as a server with markdown does.
var bareName = regexp.MustCompile(`(^|[^\\\w])@(\w+(?:@[\w.-]+\w)?)`)

var escaped = regexp.MustCompile(`\\([^\w\s])`)

// take makes a status of a post, with the mentions that are in it.
func (f *fakeServer) take(p masto.Post) masto.Status {
	s := masto.Status{ID: f.id(), Visibility: p.Visibility, ReplyTo: p.ReplyTo, Account: f.accounts[0], CreatedAt: time.Now()}
	for _, m := range bareName.FindAllStringSubmatch(p.Text, -1) {
		if a := f.account(m[2]); a != nil {
			s.Mentions = append(s.Mentions, *a)
		}
	}
	words := escaped.ReplaceAllString(strings.ReplaceAll(p.Text, "\\\n", "\n"), "$1")
	s.Content = "<p>" + strings.ReplaceAll(html.EscapeString(words), "\n", "<br>") + "</p>"
	if f.spoil != nil {
		f.spoil(&s)
	}
	f.out = append(f.out, &sent{Post: p, status: s})
	return s
}

// got has the posts of the bot that are still there, as their readers see them.
func (f *fakeServer) got() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []string
	for _, s := range f.out {
		if !s.deleted {
			words := strings.ReplaceAll(strings.ReplaceAll(s.Text, "\\\n", "|"), "\u200b", "")
			all = append(all, escaped.ReplaceAllString(words, "$1"))
		}
	}
	return strings.Join(all, "\n")
}

// fakeOrca has one bot, whose answer is reply. It keeps all when a bridge ends.
type fakeOrca struct {
	mu     sync.Mutex
	bodies []string
	mail   []orca.Message
	read   int
	news   chan struct{}
	gone   bool // the mailbox
	made   int
	looks  int // for the mailbox
	turn   orca.Turn
	// find and send are errors, and hang makes a send wait for the end of the test.
	find, send error
	hang       chan struct{}
	reply      func(n int) string
	notice     string // in place of an answer
	onSend     func()
	turnsErr   error
}

func newOrca() *fakeOrca { return &fakeOrca{news: make(chan struct{}, 1000), gone: true} }

func (o *fakeOrca) set(f func()) { o.mu.Lock(); defer o.mu.Unlock(); f() }

func (o *fakeOrca) CheckTerminal(context.Context, string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.looks++
	if o.find == nil && o.gone {
		return orca.ErrClosed
	}
	return o.find
}

func (o *fakeOrca) CreateTerminal(context.Context, string, string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.looks++
	if o.find != nil {
		return "", o.find
	}
	o.gone = false
	o.made++
	return boxID[:len(boxID)-1] + strconv.Itoa(2+o.made), nil
}

func (o *fakeOrca) Chats(context.Context, string) ([]orca.Chat, error) {
	return []orca.Chat{{ID: chatID}}, nil
}

func (o *fakeOrca) Send(ctx context.Context, _, bot, to, _, body string) (orca.Sent, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if bot != botID || to != chatID && to != orca.NewChat {
		return orca.Sent{}, errors.New("wrong place")
	}
	o.bodies = append(o.bodies, body)
	if o.onSend != nil {
		o.onSend()
	}
	if o.hang != nil {
		<-o.hang
		return orca.Sent{}, ctx.Err()
	}
	if o.send != nil {
		return orca.Sent{}, o.send
	}
	n := len(o.bodies)
	id := "msg_" + strconv.Itoa(n)
	if o.reply != nil {
		o.write(id, o.reply(n))
	} else if o.notice != "" {
		o.note(id, o.notice)
	}
	return orca.Sent{ID: id, Chat: chatID}, nil
}

func (o *fakeOrca) note(question, body string) {
	p, _ := json.Marshal(map[string]string{"botRequestNotice": question})
	o.add(orca.Message{ID: "msg_n" + question, From: "orca_session_id:" + chatID, ThreadID: question, Body: body, Payload: string(p)})
}

func (o *fakeOrca) write(question, body string) {
	o.add(orca.Message{ID: "msg_a" + strconv.Itoa(len(o.mail)), From: "orca_session_id:" + chatID, ThreadID: question, Body: body,
		Payload: `{"requestId":"` + question + `","botAnswer":{}}`})
}

func (o *fakeOrca) add(m orca.Message) {
	o.mail = append(o.mail, m)
	o.news <- struct{}{}
}

func (o *fakeOrca) answer(question, body string) { o.set(func() { o.write(question, body) }) }

func (o *fakeOrca) Wait(ctx context.Context, _ string, d time.Duration) ([]orca.Message, error) {
	for end := time.After(d); ; {
		o.mu.Lock()
		fresh := o.mail[o.read:]
		o.read = len(o.mail)
		o.mu.Unlock()
		if len(fresh) > 0 {
			return fresh, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-end:
			return nil, nil
		case <-o.news:
		}
	}
}

func (o *fakeOrca) All(context.Context, string) ([]orca.Message, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.read = len(o.mail)
	return slices.Clone(o.mail), nil
}

func (o *fakeOrca) Turns(_ context.Context, _ string, ids ...string) (map[string]orca.Turn, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.turnsErr != nil {
		return nil, o.turnsErr
	}
	turns := map[string]orca.Turn{}
	for _, id := range ids {
		turns[id] = o.turn
	}
	return turns, nil
}

// texts are what the bot was asked, in order.
func (o *fakeOrca) texts() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var all []string
	for _, b := range o.bodies {
		lines := strings.Split(strings.TrimSpace(b), "\n")
		var d struct{ Text string }
		_ = json.Unmarshal([]byte(lines[len(lines)-1]), &d)
		all = append(all, d.Text)
	}
	return strings.Join(all, " / ")
}

type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
	on  func(line string) // at the moment of the line
}

func (l *logs) Write(p []byte) (int, error) {
	if l.on != nil {
		l.on(string(p))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}
func (l *logs) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }

// world is what stays when a bridge ends: the server, Orca and the state file.
type world struct {
	t      *testing.T
	cfg    Config
	server *fakeServer
	orca   *fakeOrca
	log    *logs
	stop   func() error
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, server: newServer(t), orca: newOrca(), log: &logs{},
		cfg: Config{Server: "https://one.test", Account: "kali@one.test", Owners: []string{alice, bob}, Bot: botID, Chat: orca.NewChat,
			TokenFile: "/token", Workspace: "/work", StateFile: filepath.Join(t.TempDir(), "state.json"), OrcaBin: "/orca"}}
	if err := w.cfg.validate(); err != nil {
		t.Fatal(err)
	}
	w.orca.reply = func(n int) string { return fmt.Sprint("answer ", n) }
	return w
}

func (w *world) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(w.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func (w *world) bridge() *Bridge {
	b := newBridge(w.cfg, token, masto.New(w.server.http.URL, token, w.server.http.Client()), w.orca, w.logger())
	b.tick, b.retryMin, b.mailWait, b.pollWait, b.lookWait = 5*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond, 10*time.Millisecond, 40*time.Millisecond
	return b
}

// start runs a bridge with short times, until w.stop or the end of the test.
func (w *world) start(change ...func(*Bridge)) {
	w.t.Helper()
	b := w.bridge()
	for _, f := range change {
		f(b)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	w.stop = sync.OnceValue(func() error { cancel(); return <-done })
	w.t.Cleanup(func() { _ = w.stop() })
}

// ready starts a bridge and waits until it reads.
func (w *world) ready(change ...func(*Bridge)) {
	w.t.Helper()
	n := strings.Count(w.log.String(), "bridge started")
	w.start(change...)
	w.until("the start", func() bool { return strings.Count(w.log.String(), "bridge started") > n })
}

// ends runs a bridge that must end by itself with a Stop, and gives its error.
func (w *world) ends() error {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), 8*time.Second)
	defer cancel()
	err := w.bridge().Run(ctx)
	if !errors.As(err, new(Stop)) || ctx.Err() != nil {
		w.t.Fatalf("the bridge ends with %v\n%s", err, w.log)
	}
	return err
}

func (w *world) until(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(8 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("this did not happen: %s\nthe owners have:\n%s\nthe bot has: %s\nthe log:\n%s", what, w.server.got(), w.orca.texts(), w.log)
		}
	}
}

// untilPosts waits until the owners have exactly these posts, and nothing waits.
func (w *world) untilPosts(want ...string) {
	w.t.Helper()
	w.until("the owners have "+strings.Join(want, " / "), func() bool { return w.server.got() == strings.Join(want, "\n") })
	w.until("an empty outbox", func() bool { return len(w.state().Outbox) == 0 })
}

func (w *world) untilAsked(want string) {
	w.t.Helper()
	w.until("the bot has "+want, func() bool { return w.orca.texts() == want })
}

func (w *world) untilLog(want string) {
	w.t.Helper()
	w.until("a line in the log: "+want, func() bool { return strings.Contains(w.log.String(), want) })
}

// reads waits for some more reads of the server.
func (w *world) reads() {
	w.t.Helper()
	n := w.server.count("read")
	w.until("more reads", func() bool { return w.server.count("read") > n+4 })
}

func (w *world) state() state {
	w.t.Helper()
	s, err := loadState(w.cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

// save writes the state of an earlier run, which knew both owners.
func (w *world) save(s state) {
	w.t.Helper()
	s.Version, s.Server, s.Account, s.ID, s.Placed = stateVersion, w.cfg.Server, w.cfg.Account, "id-kali", true
	if s.Owners == nil {
		s.Owners = map[string]owner{alice: {ID: "id-alice"}, bob: {ID: "id-" + bob}}
	}
	if err := (&store{state: s, path: w.cfg.StateFile}).save(); err != nil {
		w.t.Fatal(err)
	}
}
