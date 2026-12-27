package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

// step changes one call of the fake orca, to put a fault at an exact point.
type step struct {
	// Skip leaves out the work of the command.
	Skip bool `json:"skip"`
	// Until names a file. The command does its work and then waits for it.
	Until string `json:"until"`
	// Out replaces the output when Say is set.
	Say bool   `json:"say"`
	Out string `json:"out"`
}

// broken is a call that did its work, but whose output is lost.
var broken = step{Say: true, Out: "{"}

func refusal(code, data string) step {
	return step{Skip: true, Say: true, Out: `{"ok":false,"error":{"code":"` + code + `","message":"private words","data":{` + data + `}}}`}
}

// stepName is the name of a command for steps: show, chats, read, send, and
// wait or all for the two mail checks.
func stepName(args []string) string {
	switch {
	case args[1] != "check":
		return args[1]
	case slices.Contains(args, "--all"):
		return "all"
	}
	return "wait"
}

// In the fake orca process, this runs before TestMain. It records the call and
// takes the next step for it, if any.
func init() {
	dir := os.Getenv(fakeDir)
	if dir == "" || len(os.Args) < 3 {
		return
	}
	args := os.Args[1:]
	line, _ := json.Marshal(args)
	if f, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.Write(append(line, '\n'))
		_ = f.Close()
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "steps", stepName(args)+"-*"))
	for _, path := range paths {
		b, err := os.ReadFile(path)
		// Only one process can remove the file, and that one has the step.
		if err != nil || os.Remove(path) != nil {
			continue
		}
		var s step
		if json.Unmarshal(b, &s) != nil {
			os.Exit(4)
		}
		os.Exit(s.run(dir, args))
	}
}

func (s step) run(dir string, args []string) int {
	stdout, code := os.Stdout, 1
	out := []byte(s.Out)
	if !s.Skip {
		r, w, err := os.Pipe()
		if err != nil {
			return 4
		}
		os.Stdout = w
		done := make(chan []byte)
		go func() { b, _ := io.ReadAll(r); done <- b }()
		code = fakeOrca(dir, args)
		_ = w.Close()
		if b := <-done; !s.Say {
			out = b
		}
	}
	if s.Until != "" {
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, s.Until)); err == nil {
				break
			}
		}
	}
	_, _ = stdout.Write(out)
	return code
}

// steps gives the next calls of one command their steps, in this order.
func (w *world) steps(name string, all ...step) {
	w.t.Helper()
	dir := filepath.Join(w.dir, "steps")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	for i, s := range all {
		b, err := json.Marshal(s)
		if err != nil {
			w.t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%03d", name, i)), b, 0o600); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *world) release(name string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, name), nil, 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// calls returns the arguments of each call of one command.
func (w *world) calls(name string) [][]string {
	w.t.Helper()
	f, err := os.Open(filepath.Join(w.dir, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		w.t.Fatal(err)
	}
	defer f.Close()
	var out [][]string
	for d := json.NewDecoder(f); ; {
		var args []string
		if err = d.Decode(&args); err != nil {
			return out
		}
		if stepName(args) == name {
			out = append(out, args)
		}
	}
}

// seed writes the state that an earlier run left.
func (w *world) seed(change func(*state)) {
	w.t.Helper()
	s, err := openStore(w.cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	defer s.close()
	s.Started = true
	change(&s.state)
	// The server has the messages too. They are so old that the bridge does not
	// take them as new ones.
	qs := slices.Concat(s.Queue, s.Late)
	if s.Open != nil {
		qs = append(qs, *s.Open)
	}
	if s.Outage != nil {
		qs = append(qs, s.Outage.Missed...)
	}
	w.server.mu.Lock()
	defer w.server.mu.Unlock()
	for _, q := range qs {
		for _, m := range q.messages() {
			for _, id := range m.ids() {
				w.server.messages = append(w.server.messages, with(message(id, m.User, m.Text), "at", 1))
			}
		}
	}
	if err = s.save(); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) saved() state {
	w.t.Helper()
	s, err := loadState(w.cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

// front puts f before the chat server. f reports whether it answered. Call it
// before anything uses the address of the server.
func (w *world) front(f func(http.ResponseWriter, *http.Request) bool) {
	s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !f(rw, r) {
			w.server.serve(rw, r)
		}
	}))
	w.t.Cleanup(func() { s.CloseClientConnections(); s.Close() })
	w.cfg.Server = s.URL
}

// The kinds of request, as front sees them.
func isStream(r *http.Request) bool { return r.URL.Path == "/api/agent/events" }
func isHistory(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == "/api/agent/channels/"+strconv.Itoa(channel)+"/messages"
}
func isPost(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/api/agent/channels/"+strconv.Itoa(channel)+"/messages"
}

// flagOf returns the value of one argument.
func flagOf(args []string, name string) string {
	if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func TestStepsAreTakenInOrder(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.steps("show", refusal("first", ""), refusal("second", ""))
	b := w.bridge(false)
	for _, want := range []string{"orca refused: first", "orca refused: second", "<nil>"} {
		if got := fmt.Sprint(b.orca.CheckTerminal(t.Context(), terminal)); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if got := w.calls("show"); len(got) != 3 || flagOf(got[0], "--terminal") != terminal {
		t.Errorf("got %q", got)
	}
}
