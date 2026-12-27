package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
)

const (
	testToken = "kallisti_pat_not_a_real_token"
	botID     = "00000000-0000-4000-8000-000000000001"
	otherBot  = "00000000-0000-4000-8000-000000000002"
	channel   = 9
	elsewhere = 3
	self      = 500
	person    = 1001
	stranger  = 1002
)

type fakeOrca struct {
	bots    []orca.Bot
	folders []orca.Workspace
	more    bool
	err     error
}

func (f *fakeOrca) Bots(context.Context) ([]orca.Bot, error) { return f.bots, f.err }
func (f *fakeOrca) Workspaces(context.Context) ([]orca.Workspace, bool, error) {
	return f.folders, f.more, f.err
}

// answer is what the person does when the terminal shows a text.
type answer struct{ on, say string }

// world is a fake server, a fake orca and a person at a terminal.
type world struct {
	t      *testing.T
	s      *Setup
	server *httptest.Server
	orca   *fakeOrca
	cancel context.CancelFunc
	ctx    context.Context

	mu       sync.Mutex
	nextID   int64
	messages []map[string]any
	posts    int
	channels string
	postCode int
	readCode int
	stored   map[string]any // changes of the stored form of the bridge's post
	reads    int
	clock    time.Duration

	out     bytes.Buffer
	unread  string
	answers []answer
	keys    *io.PipeWriter
	// onCode runs with the first code that the terminal shows, and onSecond with
	// the second one. Nil posts nothing.
	onCode, onSecond func(code string)
	codes            int
	// onText runs one time when the terminal shows cue.
	cue    string
	onText func()
}

var shownCode = regexp.MustCompile(`\n  (kali-[A-Z2-7]{5}-[A-Z2-7]{5})\n`)

func newWorld(t *testing.T) *world {
	t.Helper()
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	for name, text := range map[string]string{"token": testToken + "\n", "orca": "#!/bin/sh\nexit 1\n"} {
		// #nosec G306 -- the stand-in for orca must be executable.
		if err := os.WriteFile(in(name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w := &world{t: t, nextID: 100, stored: map[string]any{},
		channels: fmt.Sprintf(`{"channels":[{"id":%d,"name":"one"},{"id":%d,"name":"two"}]}`, elsewhere, channel),
		orca: &fakeOrca{
			bots:    []orca.Bot{{ID: otherBot, Name: "first"}, {ID: botID, Name: "second"}},
			folders: []orca.Workspace{{Path: "/a/main", Main: true}, {Path: "/a/side"}},
		},
		answers: []answer{
			{"channel, number or name", "2"}, {"bot, number or name", "2"}, {"workspace, number or name", "1"},
			{"post it?", "yes"}, {"is this you", "yes"},
		},
	}
	w.server = httptest.NewServer(http.HandlerFunc(w.serve))
	t.Cleanup(w.server.Close)
	w.ctx, w.cancel = context.WithCancel(context.Background())
	t.Cleanup(w.cancel)
	keyboard, keys := io.Pipe()
	w.keys = keys
	t.Cleanup(func() { _ = keys.Close() })
	start := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	w.s = &Setup{
		Config: in("config.json"), Server: w.server.URL, TokenFile: in("token"), OrcaBin: in("orca"),
		In: keyboard, Out: w, Orca: w.orca, poll: 2 * time.Millisecond, settle: 3 * time.Millisecond,
		Dial: func(server, token string) (Server, error) { return kallisti.New(server, token) },
		now: func() time.Time {
			w.mu.Lock()
			defer w.mu.Unlock()
			return start.Add(w.clock)
		},
	}
	w.onCode = func(code string) { w.post(person, code, nil) }
	w.onSecond = w.onCode
	return w
}

// Write is the terminal. It answers each question one time, in any order.
func (w *world) Write(p []byte) (int, error) {
	w.out.Write(p)
	w.unread += string(p)
	if at := shownCode.FindStringSubmatchIndex(w.unread); at != nil {
		code := w.unread[at[2]:at[3]]
		w.unread = w.unread[:at[0]] + w.unread[at[1]:]
		do := w.onCode
		if w.codes++; w.codes == 2 {
			do = w.onSecond
		}
		if do != nil {
			do(code)
		}
	}
	if w.cue != "" && strings.Contains(w.unread, w.cue) {
		w.cue = ""
		w.onText()
	}
	for i, a := range w.answers {
		if strings.Contains(w.unread, a.on) {
			w.answers = append(w.answers[:i:i], w.answers[i+1:]...)
			w.unread = ""
			w.key(a.say)
			break
		}
	}
	return len(p), nil
}

func (w *world) key(line string) {
	go func() { _, _ = io.WriteString(w.keys, line+"\n") }()
}

// answerTo changes what the person says to a question.
func (w *world) answerTo(on, say string) {
	for i, a := range w.answers {
		if a.on == on {
			w.answers[i].say = say
			return
		}
	}
	w.answers = append(w.answers, answer{on, say})
}

// post stores a message, as a registered person writes it, with changes.
func (w *world) post(author int, text string, change map[string]any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.nextID++
	m := map[string]any{"id": w.nextID, "channel": channel, "text": text, "verified": true, "authorId": author, "author": "someone"}
	for k, v := range change {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	w.messages = append(w.messages, m)
}

func (w *world) serve(res http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		res.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch path := strings.TrimPrefix(r.URL.Path, "/api/agent/"); {
	case r.Method == http.MethodGet && path == "channels":
		_, _ = io.WriteString(res, w.channels)
	case r.Method == http.MethodPost && path == fmt.Sprintf("channels/%d/messages", channel):
		w.posts++
		if w.postCode != 0 {
			res.WriteHeader(w.postCode)
			return
		}
		w.nextID++
		m := map[string]any{"id": w.nextID, "channel": channel, "text": hello, "verified": true, "authorId": self, "author": "kali", "bot": true}
		for k, v := range w.stored {
			if v == nil {
				delete(m, k)
			} else {
				m[k] = v
			}
		}
		w.messages = append(w.messages, m)
		res.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(res).Encode(map[string]any{"message": m})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/messages"):
		w.reads++
		if w.readCode != 0 {
			res.WriteHeader(w.readCode)
			return
		}
		var before int64
		_, _ = fmt.Sscan(r.URL.Query().Get("before"), &before)
		var in int
		_, _ = fmt.Sscanf(path, "channels/%d/messages", &in)
		list := []map[string]any{}
		for _, m := range w.messages {
			// A message with a mark is one that the server should not give here.
			if (m["channel"] == in || m["leaked"] != nil) && (before == 0 || m["id"].(int64) < before) {
				list = append(list, m)
			}
		}
		more := len(list) > 100
		if more {
			list = list[len(list)-100:]
		}
		_ = json.NewEncoder(res).Encode(map[string]any{"messages": list, "more": more})
	default:
		w.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		res.WriteHeader(http.StatusTeapot)
	}
}

func (w *world) pass(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clock += d
}

func (w *world) run() error {
	w.t.Helper()
	done := make(chan error, 1)
	go func() { done <- w.s.Run(w.ctx) }()
	select {
	case err := <-done:
		if strings.Contains(w.out.String(), testToken) || err != nil && strings.Contains(err.Error(), testToken) {
			w.t.Error("the token was shown")
		}
		return err
	case <-time.After(20 * time.Second):
		w.t.Fatal("the setup did not end")
		return nil
	}
}

// files returns what is in the folder of the configuration and was not there at
// the start.
func (w *world) files() []string {
	w.t.Helper()
	entries, err := os.ReadDir(filepath.Dir(w.s.Config))
	if err != nil {
		w.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		// A lock file says nothing about a configuration.
		if e.Name() != "token" && e.Name() != "orca" && !strings.HasSuffix(e.Name(), ".lock") {
			names = append(names, e.Name())
		}
	}
	return names
}

// refused runs a setup that must fail with a text and write nothing.
func (w *world) refused(want string) {
	w.t.Helper()
	if err := w.run(); err == nil || !strings.Contains(err.Error(), want) {
		w.t.Errorf("got %v, want %q\n%s", err, want, w.out.String())
	}
	if got := w.files(); len(got) != 0 {
		w.t.Errorf("wrote %v", got)
	}
}
