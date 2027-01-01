package bridge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const (
	owner    = 1001
	kali     = 1002
	channel  = 7
	botID    = "00000000-0000-4000-8000-000000000001"
	homeID   = "00000000-0000-4000-8000-000000000002"
	chatID   = "00000000-0000-4000-8000-000000000003"
	terminal = "term_00000000-0000-4000-8000-000000000004"
	goodPAT  = "kallisti_pat_abcdefgh12345678"
)

// fakeDir names the folder of a test's fake orca in the environment.
const fakeDir = "FAKE_DIR"

// The test binary is also the fake orca program: the bridge starts it as a
// separate process, as it does with the real one.
func TestMain(m *testing.M) {
	if dir := os.Getenv(fakeDir); dir != "" {
		os.Exit(fakeOrca(dir, os.Args[1:]))
	}
	if cfg := os.Getenv(childConfig); cfg != "" {
		os.Exit(bridgeProcess(cfg, os.Getenv(childDir)))
	}
	os.Exit(m.Run())
}

type mail struct {
	ID      string `json:"id"`
	From    string `json:"from_handle"`
	Type    string `json:"type"`
	Body    string `json:"body"`
	Thread  string `json:"thread_id"`
	Payload string `json:"payload"`
	WasRead bool   `json:"was_read"`
	// To is the mailbox, or "" for each one.
	To string `json:"to"`
}

// orcaWorld is what the fake program keeps on disk between calls.
type orcaWorld struct {
	// Mode says what happens to a question: answer, silent, notice, thread
	// (an answer for another thread), sender, timeout, offline, or again (each
	// wait gives the same mail).
	Mode      string   `json:"mode"`
	Closed    bool     `json:"closed"`
	Questions []string `json:"questions"`
	Chats     []string `json:"chats"`
	Mail      []mail   `json:"mail"`
	Env       string   `json:"env"`
	// To is the recipient in the receipt, when it is not the chat.
	To string `json:"to"`
	// Made are the terminals that the bridge made. Dead are closed ones, which
	// get no mail. NoWorkspace refuses a new one.
	Made        []string `json:"made"`
	Dead        []string `json:"dead"`
	NoWorkspace bool     `json:"no_workspace"`
	// Truncated says that the list of workspaces is not complete.
	Truncated bool `json:"truncated"`
	// State is what a chat says about its newest turn.
	State string `json:"state"`
	// Text replaces the text of the bot in the chat.
	Text string `json:"text"`
	// NoText leaves the text of the bot out of the chat.
	NoText bool `json:"no_text"`
	// Tools is how many tool calls follow the question in the chat. Approval
	// leaves one of them open for a person.
	Tools    int  `json:"tools"`
	Approval bool `json:"approval"`
	// Answers replaces the text of the first answers.
	Answers []string `json:"answers"`
	// Reads counts the looks at a chat.
	Reads int `json:"reads"`
}

func madeTerminal(n int) string { return fmt.Sprintf("term_00000000-0000-4000-8000-1%011d", n) }

func withWorld(dir string, f func(*orcaWorld)) error {
	path := filepath.Join(dir, "world.json")
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	var w orcaWorld
	if b, err := os.ReadFile(path); err == nil {
		if err = json.Unmarshal(b, &w); err != nil {
			return err
		}
	}
	f(&w)
	b, err := json.Marshal(w)
	if err != nil {
		return err
	}
	// The bridge can kill the fake program at any moment.
	if err = os.WriteFile(path+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func answerMail(n int, body string) mail {
	id := strconv.Itoa(n)
	return mail{ID: "msg_a" + id, From: "orca_session_id:" + chatID, Type: "status", Body: body, Thread: "msg_q" + id, Payload: `{"requestId":"msg_q` + id + `","botAnswer":{}}`}
}

func fakeOrca(dir string, args []string) int {
	flag := func(name string) string {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	has := func(name string) bool {
		for _, a := range args {
			if a == name {
				return true
			}
		}
		return false
	}
	out, code := any(nil), ""
	oldest := !has("--wait")
	stdin := ""
	if flag("--body-file") == "-" {
		b, _ := io.ReadAll(os.Stdin)
		stdin = string(b)
	}
	call := func(w *orcaWorld) {
		if w.Mode == "offline" {
			code = "runtime_unavailable"
			return
		}
		switch args[0] + " " + args[1] {
		case "terminal show":
			switch box := flag("--terminal"); {
			case slices.Contains(w.Dead, box):
				code = "terminal_handle_stale"
			default:
				out = map[string]any{"terminal": map[string]any{"connected": true, "orphaned": w.Closed && box == terminal}}
			}
		case "terminal create":
			if w.NoWorkspace {
				code = "selector_not_found"
				return
			}
			w.Made = append(w.Made, madeTerminal(len(w.Made)+1))
			out = map[string]any{"terminal": map[string]any{"handle": w.Made[len(w.Made)-1]}}
		case "worktree list":
			folders := []map[string]any{{"path": "/a/other"}}
			if !w.NoWorkspace {
				folders = append(folders, map[string]any{"path": "/a/workspace", "isMainWorktree": true})
			}
			out = map[string]any{"worktrees": folders, "truncated": w.Truncated}
		case "bot chats":
			chats := []map[string]any{{"id": homeID, "home": true}}
			for _, c := range w.Chats {
				chats = append(chats, map[string]any{"id": c})
			}
			out = map[string]any{"chats": chats}
		case "agent read":
			text := "[Reply: orca orchestration reply --id msg_q" + strconv.Itoa(len(w.Questions)) + " --body '...']"
			w.Reads++
			entries := []map[string]any{{"kind": "message", "role": "user", "text": "x\n" + text}}
			for range w.Tools {
				entries = append(entries, map[string]any{"kind": "tool", "name": "Bash", "state": "completed"})
			}
			if !w.NoText {
				entries = append(entries, map[string]any{"kind": "message", "role": "assistant", "text": cmp.Or(w.Text, "from the transcript")})
			}
			state := w.State
			if w.Approval {
				entries, state = append(entries, map[string]any{"kind": "approval", "text": "run a command", "pending": true}), ""
			}
			limit, _ := strconv.Atoi(flag("--limit"))
			out = map[string]any{"state": state, "entries": entries[max(0, len(entries)-min(limit, 100)):]}
		case "orchestration send":
			w.Questions = append(w.Questions, stdin)
			w.Env = strings.Join(os.Environ(), "\n")
			if len(w.Chats) == 0 {
				w.Chats = []string{chatID}
			}
			n := len(w.Questions)
			a := answerMail(n, "answer "+strconv.Itoa(n))
			if n <= len(w.Answers) {
				a.Body = w.Answers[n-1]
			}
			a.To = flag("--from")
			to := "orca_session_id:" + chatID
			if w.To != "" {
				to = w.To
			}
			switch w.Mode {
			case "silent":
			case "notice":
				a.From, a.Body, a.Payload = to, "the turn ended", `{"botRequestNotice":"`+a.Thread+`"}`
				w.Mail = append(w.Mail, a)
			case "thread":
				a.Thread = "msg_other"
				w.Mail = append(w.Mail, a)
			case "sender":
				a.From = "orca_session_id:" + homeID
				w.Mail = append(w.Mail, a)
			case "timeout":
				code = "runtime_timeout"
			default:
				w.Mail = append(w.Mail, a)
			}
			out = map[string]any{"message": map[string]any{"id": "msg_q" + strconv.Itoa(n), "to_handle": to}}
		case "orchestration check":
			found := []mail{}
			if slices.Contains(w.Dead, flag("--terminal")) && !has("--all") {
				code = "stable_pane_required"
				return
			}
			if !oldest { // Orca gives new mail to the oldest wait, and to no other.
				oldest = holdsWait(dir, flag("--terminal"))
			}
			if !oldest {
				out = map[string]any{"messages": found}
				return
			}
			for i := range w.Mail {
				if w.Mail[i].To != "" && w.Mail[i].To != flag("--terminal") {
					continue
				}
				if has("--all") || !w.Mail[i].WasRead {
					found = append(found, w.Mail[i])
				}
				if !has("--all") && w.Mode != "again" {
					w.Mail[i].WasRead = true
				}
			}
			out = map[string]any{"messages": found}
		default:
			code = "unknown_command"
		}
	}
	ms, _ := strconv.Atoi(flag("--timeout-ms"))
	for deadline := time.Now().Add(time.Duration(ms) * time.Millisecond); ; time.Sleep(10 * time.Millisecond) {
		if err := withWorld(dir, call); err != nil {
			return 3
		}
		result, _ := out.(map[string]any)
		m, isCheck := result["messages"].([]mail)
		if code != "" || !isCheck || len(m) > 0 || time.Now().After(deadline) {
			break
		}
	}
	if code != "" {
		out = map[string]any{"ok": false, "error": map[string]any{"code": code, "message": "private words"}}
	} else {
		out = map[string]any{"ok": true, "result": out}
	}
	if json.NewEncoder(os.Stdout).Encode(out) != nil {
		return 3
	}
	if code != "" {
		return 1
	}
	return 0
}

// chatServer is a fake Kallisti server.
type chatServer struct {
	*httptest.Server
	mu       sync.Mutex
	messages []map[string]any
	nonces   map[string]int
	posts    []map[string]any
	streams  map[chan string]context.Context
	// opened counts all streams, also those that ended.
	opened  int
	reacted int
	// reactions has each one as "<message id> <emoji>".
	reactions []string
	// failPosts answers this many posts with status, after storing them when
	// lose is set.
	failPosts, status int
	lose              bool
	reactStatus       int
	calls             int
	// down answers each request with this status.
	down int
}

func newChatServer(t *testing.T) *chatServer {
	s := &chatServer{nonces: map[string]int{}, streams: map[chan string]context.Context{}, reactStatus: http.StatusNoContent}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(func() { s.CloseClientConnections(); s.Close() })
	return s
}

func (s *chatServer) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+goodPAT {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	s.calls++
	if s.down != 0 {
		w.WriteHeader(s.down)
		s.mu.Unlock()
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/agent/")
	base := "channels/" + strconv.Itoa(channel) + "/messages"
	switch {
	case path == "channels":
		defer s.mu.Unlock()
		fmt.Fprintf(w, `{"channels":[{"id":%d}]}`, channel)
	case path == "events":
		events := make(chan string, 100)
		ctx, end := context.WithCancel(r.Context())
		s.streams[events] = ctx
		s.opened++
		s.mu.Unlock()
		// The end comes first: a sender can hold the lock until it sees it.
		defer func() { end(); s.mu.Lock(); delete(s.streams, events); s.mu.Unlock() }()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: ready\ndata: {}\n\n")
		for {
			if http.NewResponseController(w).Flush() != nil {
				return
			}
			select {
			case ev, ok := <-events:
				if !ok {
					return
				}
				fmt.Fprint(w, ev)
			case <-ctx.Done():
				return
			}
		}
	case path == base && r.Method == http.MethodGet:
		defer s.mu.Unlock()
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		page := []map[string]any{}
		for _, m := range s.messages {
			if before == 0 || m["id"].(int64) < before {
				page = append(page, m)
			}
		}
		slices.SortStableFunc(page, func(x, y map[string]any) int { return cmp.Compare(x["id"].(int64), y["id"].(int64)) })
		more := len(page) > 100
		if more {
			page = page[len(page)-100:]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"messages": page, "more": more})
	case path == base:
		defer s.mu.Unlock()
		var p map[string]any
		if json.NewDecoder(r.Body).Decode(&p) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fail := s.failPosts > 0
		if fail {
			s.failPosts--
			if !s.lose {
				w.WriteHeader(s.status)
				return
			}
		}
		i, stored := s.nonces[p["nonce"].(string)]
		if !stored {
			i = len(s.posts)
			s.nonces[p["nonce"].(string)] = i
			s.posts = append(s.posts, p)
		}
		if fail {
			w.WriteHeader(s.status)
			return
		}
		m := message(int64(5000+i), kali, p["text"].(string))
		m["bot"] = true
		if !stored {
			s.messages = append(s.messages, m)
			s.sendLocked("message", m)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"message": m})
	case strings.HasSuffix(path, "/reactions"):
		defer s.mu.Unlock()
		var in struct{ Emoji string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		s.reacted++
		s.reactions = append(s.reactions, strings.Split(path, "/")[3]+" "+in.Emoji)
		w.WriteHeader(s.reactStatus)
	default:
		s.mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *chatServer) sendLocked(event string, m map[string]any) {
	b, _ := json.Marshal(map[string]any{"type": event, "message": m})
	for c, ctx := range s.streams {
		select {
		case c <- "event: " + event + "\ndata: " + string(b) + "\n\n":
		case <-ctx.Done(): // Nobody reads a stream that ended.
		}
	}
}

// say stores a message and sends it to the open streams.
func (s *chatServer) say(m map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, m)
	s.sendLocked("message", m)
}

// remove deletes messages, and edit changes one. The bridge hears of neither.
func (s *chatServer) remove(ids ...int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = slices.DeleteFunc(s.messages, func(m map[string]any) bool { return slices.Contains(ids, m["id"].(int64)) })
}

func (s *chatServer) edit(id int64, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.messages {
		if m["id"] == id {
			m["text"], m["edited"] = text, time.Now().UnixMilli()
		}
	}
}

func (s *chatServer) event(event string, m map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sendLocked(event, m)
}

func (s *chatServer) setDown(status int) { s.mu.Lock(); defer s.mu.Unlock(); s.down = status }

func (s *chatServer) cutStreams() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.streams {
		close(c)
		delete(s.streams, c)
	}
}

func (s *chatServer) texts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, p := range s.posts {
		out = append(out, p["text"].(string))
	}
	return out
}

func (s *chatServer) reacts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reactions)
}

func (s *chatServer) open() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.streams) }

func (s *chatServer) openedStreams() int { s.mu.Lock(); defer s.mu.Unlock(); return s.opened }

func message(id int64, author uint32, text string) map[string]any {
	return map[string]any{"id": id, "channel": channel, "author": "someone", "authorId": author, "verified": true, "text": text, "at": time.Now().UnixMilli()}
}

func with(m map[string]any, key string, value any) map[string]any {
	if value == nil {
		delete(m, key)
	} else {
		m[key] = value
	}
	return m
}

// world is one test's chat server, fake orca and configuration.
type world struct {
	t      *testing.T
	server *chatServer
	dir    string
	cfg    Config
	log    *syncBuffer
	// typing keeps each quiet time from its end, see write and wrote.
	typing atomic.Bool
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

func newWorld(t *testing.T, mode string) *world {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, server: newChatServer(t), dir: dir, log: &syncBuffer{}}
	w.set(func(o *orcaWorld) { o.Mode = mode })
	c := defaults()
	c.Server, c.Username, c.Channel, c.Allowed = w.server.URL, "kali", channel, []uint32{owner}
	c.Bot, c.Terminal, c.OrcaBin = botID, terminal, self
	c.Unaddressed = false // The tests of these messages turn it on.
	c.TokenFile, c.StateFile = filepath.Join(dir, "token"), filepath.Join(dir, "state", "state.json")
	if err = os.WriteFile(c.TokenFile, []byte(goodPAT+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.cfg = c
	return w
}

func (w *world) set(f func(*orcaWorld)) {
	w.t.Helper()
	if err := withWorld(w.dir, f); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) questions() []string {
	var q []string
	w.set(func(o *orcaWorld) { q = o.Questions })
	return q
}

func (w *world) bridge(dry bool) *Bridge {
	w.t.Helper()
	b, err := New(w.cfg, goodPAT, slog.New(slog.NewTextHandler(w.log, &slog.HandlerOptions{Level: slog.LevelDebug})), dry)
	if err != nil {
		w.t.Fatal(err)
	}
	// A program built with -race sleeps for a second when it ends.
	b.orca.Env = append(b.orca.Env, fakeDir+"="+w.dir, "GORACE=atexit_sleep_ms=0")
	b.quiet, b.typing = 0, w.typing.Load
	b.mailWait, b.retryMin, b.retryMax, b.tick = 200*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond, 10*time.Millisecond
	b.deniedWaits = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}
	return b
}

func (w *world) eventually(what string, ok func() bool) {
	w.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			w.t.Fatalf("timeout: %s\nposts %q\nlog:\n%s", what, w.server.texts(), w.log)
		}
	}
}

// idle reports whether the saved state holds no more work.
func (w *world) idle() bool {
	s, err := loadState(w.cfg)
	return err == nil && s.Started && len(s.Queue) == 0 && s.Open == nil && len(s.Outbox) == 0
}

var errStopped = errors.New("test stop")

// A bridge that stopped leaves its stream in the server for a moment. A flood
// of messages in that moment must not block the server.
func TestFakeServerSendsToAStreamThatEnds(t *testing.T) {
	t.Parallel()
	s := newChatServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequest(http.MethodGet, "/api/agent/events", nil).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+goodPAT)
	ended := make(chan struct{})
	go func() { defer close(ended); s.serve(httptest.NewRecorder(), r) }()
	for s.open() == 0 {
		time.Sleep(time.Millisecond)
	}
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		s.mu.Lock()
		defer s.mu.Unlock()
		cancel()
		for i := range 1000 {
			s.sendLocked("message", message(int64(i), 2002, "talk"))
		}
	}()
	for what, done := range map[string]chan struct{}{"send": sent, "stream": ended} {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("the %s hangs", what)
		}
	}
}
