//go:build darwin || linux

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/bridge"
)

const madeTerminal = "term_00000000-0000-4000-8000-000000000007"

const secretToken = "kallisti_pat_not_a_real_token"

// screen is the program in a pseudo-terminal, with a fake server and a fake orca.
type screen struct {
	t      *testing.T
	ptmx   *os.File
	cmd    *exec.Cmd
	config string
	ended  chan error

	mu       sync.Mutex
	shown    string
	messages []map[string]any
	// hold, when set, is called in each look at the channel.
	hold func()
}

func newScreen(t *testing.T) *screen {
	t.Helper()
	home := t.TempDir()
	s := &screen{t: t, config: filepath.Join(home, "config.json"), ended: make(chan error, 1)}
	for name, text := range map[string]string{"token": secretToken, "orca": `#!/bin/sh
echo "$*" >> "${0%/*}/calls"
case "$1 $2" in
"bot list") echo '{"ok":true,"result":{"bots":[{"id":"00000000-0000-4000-8000-000000000001","name":"b"}]}}' ;;
"bot chats") echo '{"ok":true,"result":{"chats":[]}}' ;;
"terminal create") echo '{"ok":true,"result":{"terminal":{"handle":"` + madeTerminal + `"}}}' ;;
"terminal show") echo '{"ok":true,"result":{"terminal":{"connected":true}}}' ;;
"orchestration check") sleep 0.1; echo '{"ok":true,"result":{"messages":[]}}' ;;
"worktree list") echo '{"ok":true,"result":{"worktrees":[{"path":"/a/main","isMainWorktree":true}]}}' ;;
*) echo '{"ok":false,"error":{"code":"unknown_command"}}'; exit 1 ;;
esac
`} {
		// #nosec G306 -- the stand-in for orca must be executable.
		if err := os.WriteFile(filepath.Join(home, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ptmx.Close() })
	s.ptmx = ptmx
	path, err := ttyOf(ptmx)
	if err != nil {
		t.Fatal(err)
	}
	tty, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0) // #nosec G304 -- the pseudo-terminal of the test.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tty.Close() }()
	// #nosec G204 -- this test binary.
	s.cmd = exec.Command(os.Args[0], "setup", "-config", s.config, "-server", server.URL,
		"-token-file", filepath.Join(home, "token"), "-orca-bin", filepath.Join(home, "orca"))
	s.cmd.Env = append(os.Environ(), "KALI_TEST_MAIN=1", "HOME="+home)
	s.cmd.Stdin, s.cmd.Stdout, s.cmd.Stderr = tty, tty, tty
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err = s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.cmd.Process.Kill() })
	go func() { s.ended <- s.cmd.Wait() }()
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := ptmx.Read(b)
			s.mu.Lock()
			s.shown += string(b[:n])
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return s
}

func (s *screen) serve(w http.ResponseWriter, r *http.Request) {
	var answer any
	switch {
	case strings.HasSuffix(r.URL.Path, "/channels"):
		answer = map[string]any{"channels": []any{map[string]any{"id": 9, "name": "c"}}}
	case strings.HasSuffix(r.URL.Path, "/events"):
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: ready\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		return
	case r.Method == http.MethodPost:
		m := s.post(500, "hello", "kali")
		w.WriteHeader(http.StatusCreated)
		answer = map[string]any{"message": m}
	default:
		s.mu.Lock()
		hold := s.hold
		s.mu.Unlock()
		if hold != nil {
			hold()
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		answer = map[string]any{"messages": s.messages, "more": false}
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func (s *screen) post(author int, text, name string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := map[string]any{"id": len(s.messages) + 1, "channel": 9, "text": text, "verified": true, "authorId": author, "author": name}
	s.messages = append(s.messages, m)
	return m
}

func (s *screen) text() string { s.mu.Lock(); defer s.mu.Unlock(); return s.shown }

func (s *screen) typed(text string) {
	s.t.Helper()
	if _, err := io.WriteString(s.ptmx, text); err != nil {
		s.t.Error(err)
	}
}

// await waits until the terminal shows a pattern, and returns its last group.
func (s *screen) await(pattern string) string {
	s.t.Helper()
	re := regexp.MustCompile(pattern)
	for range 1500 {
		if m := re.FindStringSubmatch(s.text()); m != nil {
			return m[len(m)-1]
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatalf("no %s in\n%s", pattern, s.text())
	return ""
}

// untilCode answers all questions until the first code is there.
func (s *screen) untilCode() string {
	s.t.Helper()
	for _, what := range []string{"channel", "bot", "workspace"} {
		s.await(what + ", number or name: ")
		s.typed("1\n")
	}
	s.await(`post it\? .*: `)
	s.typed("yes\n")
	return s.await(`\n  (kali-\w{5}-\w{5})\r?\n`)
}

func (s *screen) end() error {
	s.t.Helper()
	select {
	case err := <-s.ended:
		if strings.Contains(s.text(), secretToken) {
			s.t.Error("the token was shown")
		}
		return err
	case <-time.After(15 * time.Second):
		s.t.Fatalf("the setup did not end\n%s", s.text())
		return nil
	}
}

const secondCode = `second code(?s:.*)\n  (kali-\w{5}-\w{5})\r?\n`

// finish does the whole setup, with no start at the end.
func (s *screen) finish() {
	s.t.Helper()
	s.post(1001, s.untilCode(), "someone")
	s.post(1001, s.await(secondCode), "someone")
	s.await(`  id 1001\r?\n  name "someone"(?s:.*)is this you.*: `)
	s.typed("yes\n")
	s.await("the configuration is written")
	if strings.Contains(s.await(`(start the bridge (?:now|with))`), "now") {
		s.typed("no\n")
	}
	if err := s.end(); err != nil {
		s.t.Fatalf("%v\n%s", err, s.text())
	}
}

func TestSetupInATerminal(t *testing.T) {
	t.Parallel()
	s := newScreen(t)
	s.finish()
	if c, err := bridge.LoadConfig(s.config); err != nil || len(c.Users) != 1 || c.Users[0].ID != 1001 {
		t.Errorf("got %+v, %v", c.Users, err)
	}
}

// What was typed during a request answers nothing, also a word with no end that
// only the terminal itself holds.
func TestEarlyYesInATerminal(t *testing.T) {
	for name, x := range map[string]struct{ early, late string }{
		"a line": {"yes\n", "no\n"}, "a part of a line": {"ye", "s\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScreen(t)
			s.post(1001, s.untilCode(), "someone")
			second := s.await(secondCode)
			looks, out := make(chan struct{}, 100), make(chan struct{})
			s.mu.Lock()
			s.hold = func() { looks <- struct{}{}; <-out }
			s.mu.Unlock()
			<-looks
			s.typed(x.early)
			s.post(1001, second, "someone")
			time.Sleep(200 * time.Millisecond) // the terminal gets the text by itself
			close(out)
			s.await(`is this you.*: `)
			time.Sleep(300 * time.Millisecond)
			if strings.Contains(s.text(), "is written") {
				t.Fatalf("an early answer counted\n%s", s.text())
			}
			s.typed(x.late)
			if err := s.end(); err == nil {
				t.Errorf("no error\n%s", s.text())
			}
			if _, err := os.Lstat(s.config); !os.IsNotExist(err) {
				t.Errorf("a configuration is there: %v", err)
			}
		})
	}
}

func TestInterruptInATerminal(t *testing.T) {
	for name, stop := range map[string]func(s *screen){
		"ctrl-c":            func(s *screen) { s.typed("\x03") },
		"a closed terminal": func(s *screen) { _ = s.cmd.Process.Signal(syscall.SIGHUP) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScreen(t)
			s.untilCode()
			stop(s)
			if err := s.end(); err == nil || !strings.Contains(s.text(), "stopped, and nothing was written") || !strings.Contains(s.text(), "stay in the channel") {
				t.Errorf("%v\n%s", err, s.text())
			}
			if _, err := os.Lstat(s.config); !os.IsNotExist(err) {
				t.Errorf("a configuration is there: %v", err)
			}
		})
	}
}
