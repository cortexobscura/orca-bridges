package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	core "github.com/cortexobscura/orca-bridges/core/service"
	"github.com/cortexobscura/orca-bridges/matrix/internal/bridge"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix/matrixtest"
	"github.com/cortexobscura/orca-bridges/matrix/internal/service"
)

// The code of the end is all that launchd and systemd see: they start it again after
// an error, and not after 0.
func TestServiceEnds(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	chat := newChat(t)
	dir, log := chat.Dir(), filepath.Join(home, "logs", "x.log")
	serve := func(what string, again bool, want string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		err := run(ctx, []string{"service", "-dir", dir, "-log", log}, io.Discard)
		b, readErr := os.ReadFile(log) // #nosec G304 -- a file of this test
		if (err != nil) != again || readErr != nil || !strings.Contains(string(b), want) || ctx.Err() != nil {
			t.Errorf("%s: want %q, got %v, %v: %s", what, want, err, readErr, b)
		}
		if strings.Contains(string(b), "@") {
			t.Errorf("%s: the log has a name: %s", what, b)
		}
		if err := os.Truncate(log, 0); err != nil {
			t.Error(err)
		}
	}
	// away moves a file to the side until the returned function.
	away := func(name string) func() {
		path := filepath.Join(dir, name)
		if err := os.Rename(path, path+".away"); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := os.Rename(path+".away", path); err != nil {
				t.Fatal(err)
			}
		}
	}
	chmod := func(mode os.FileMode) {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
	}

	// edit writes config.json with one text in the place of another, until the returned
	// function.
	edit := func(old, text string) func() {
		path := filepath.Join(dir, "config.json")
		b, err := os.ReadFile(path) // #nosec G304 -- a file of this test
		if err != nil || !strings.Contains(string(b), old) {
			t.Fatalf("no %s in config.json: %v", old, err)
		}
		if err = os.WriteFile(path, []byte(strings.Replace(string(b), old, text, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	asked := chat.Requests()

	// a repair of these is enough, with no command.
	back := away("config.json")
	serve("no configuration", true, "config.json")
	back()
	chmod(0o750)
	serve("an open folder", true, "chmod 700")
	chmod(0o700)
	unlock := holdLock(t, filepath.Join(dir, "lock"))
	serve("another bridge in a terminal", true, "works in this folder now")
	unlock()

	// these need a command of the owner.
	back = away("state.json")
	serve("no pairing", false, "run kali-matrix pair")
	back()
	accounts, err := filepath.Glob(filepath.Join(sharedIn(home), "account-*.lock"))
	if err != nil || len(accounts) != 1 {
		t.Fatalf("the locks of the accounts are %q: %v", accounts, err)
	}
	unlock = holdLock(t, accounts[0])
	serve("a copy of the folder runs", false, "another folder works with this bot account")
	unlock()

	// these need only a repair of config.json. another bot has another lock.
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	text, err := os.ReadFile(filepath.Join(dir, "config.json")) // #nosec G304 -- a file of this test
	if err != nil {
		t.Fatal(err)
	}
	homeserver := regexp.MustCompile(`"homeserver":"[^"]*"`).FindString(string(text))
	for _, c := range []struct{ what, old, text, want string }{
		{"no bot_id", `"bot_id"`, `"chat_id"`, "is not set in config.json"},
		{"another owner", `"owner":"@`, `"owner":"@x`, "another owner than config.json says"},
		{"another bot", `"bot":"@`, `"bot":"@x`, "correct config.json"},
		{"another homeserver", homeserver, `"homeserver":"` + other.URL + `"`, "correct config.json"},
	} {
		back = edit(c.old, c.text)
		serve(c.what, true, c.want)
		back()
	}

	// these need setup.
	back = away("login.json")
	serve("no login", false, "run kali-matrix setup")
	back()
	back = away("crypto.db")
	serve("no key store", false, "run kali-matrix setup")
	if err := os.WriteFile(filepath.Join(dir, "crypto.db"), bytes.Repeat([]byte("no "), 5000), 0o600); err != nil {
		t.Fatal(err)
	}
	serve("a damaged key store", false, "when something is lost")
	back()
	if n := chat.Requests(); n != asked || elsewhere.Load() != 0 {
		t.Errorf("the homeserver got %d requests, and the wrong one %d", n-asked, elsewhere.Load())
	}

	// a login that the homeserver refuses is tried again after a pause, and a stop in
	// the pause is a clean end. "11 the homeserver has ended the login" has the rest.
	if err := chat.EndLogin(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- run(ctx, []string{"service", "-dir", dir, "-log", log}, io.Discard) }()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(log); strings.Contains(string(b), "refused the login of the bot") { // #nosec G304 -- a file of this test
			break
		} else if time.Now().After(end) {
			t.Fatalf("no refusal: %s", b)
		}
	}
	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("a stop in the pause: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the stop waits for the end of the pause")
	}

	if info, err := os.Stat(log); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("others can read the log: %v, %v", info.Mode(), err)
	}
}

// sharedIn is the folder for the locks of the accounts in this home.
func sharedIn(home string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Caches", "kali-matrix")
	}
	return filepath.Join(home, ".cache", "kali-matrix")
}

// The exit code is 0 only when all is right and a bridge runs, as in the other bridges.
func TestStatusNeedsABridge(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	chat := newChat(t)
	status := func() (string, error) {
		var out strings.Builder
		err := run(t.Context(), []string{"status", "-dir", chat.Dir()}, &out)
		return out.String(), err
	}
	text, err := status()
	if !errors.Is(err, errNotReady) || !strings.Contains(text, "not running") || !strings.Contains(text, "not installed") && runtime.GOOS == "darwin" {
		t.Errorf("no bridge: %v, %s", err, text)
	}
	unlock := holdLock(t, filepath.Join(chat.Dir(), "lock"))
	defer unlock()
	if text, err = status(); err != nil || !strings.Contains(text, "running, process 1, not started by the service") || strings.Contains(text, "now:") {
		t.Errorf("a bridge in a terminal: %v, %s", err, text)
	}
	chat.Off(true)
	if text, err = status(); !errors.Is(err, errNotReady) || !strings.Contains(text, "running, process 1") {
		t.Errorf("the homeserver is off: %v, %s", err, text)
	}
}

func holdLock(t *testing.T, path string) (unlock func()) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- a file of this test
	if err == nil {
		err = f.Truncate(0)
	}
	if err == nil {
		_, err = f.WriteString("run 1")
	}
	if err == nil {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		t.Fatal(err)
	}
	return func() { _ = f.Close() }
}

func newChat(t *testing.T) *matrixtest.Chat {
	t.Helper()
	server := matrixtest.NewServer()
	t.Cleanup(server.Close)
	chat, err := matrixtest.NewChat(t.Context(), matrixtest.Env{URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(chat.End)
	return chat
}

// realEnv lets TestRealService use the launchd or the systemd of this user.
const realEnv = "KALI_MATRIX_REAL_SERVICE"

// TestRealService has the real launchd or systemd, the real program, and a homeserver
// and an orca of the test. The service has a name that nothing else has, and at the
// end nothing of it is left. On macos its files are in a folder of the test.
func TestRealService(t *testing.T) {
	if os.Getenv(realEnv) == "" {
		t.Skip("make service runs this, because it adds a service to this user for a minute")
	}
	chat := newChat(t)
	home := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// the service manager gives the program the home of the user, and it must use none
	// of that here.
	program := filepath.Join(home, "kali-matrix")
	script := fmt.Sprintf("#!/bin/sh\n%s=1 HOME='%s' XDG_CACHE_HOME='%s/.cache' exec '%s' \"$@\"\n", programEnv, home, home, self)
	if err = os.WriteFile(program, []byte(script), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	name := "kali-matrix-test-" + strings.ToLower(rand.Text()[:10])
	out := &bytes.Buffer{}
	s := &service.Service{Dir: chat.Dir(), Shared: sharedIn(home), Service: core.Service{
		Program: core.Program{Name: name, Description: "a test of kali-matrix", Linux: true, Option: "-dir", NoControl: "no launchd and no systemd", StillOn: "still on"},
		Label:   name, Bin: program, Log: filepath.Join(home, "logs", "x.log"), Out: out,
		Patience: 100 * time.Second, StartWait: 10 * time.Second, Poll: 100 * time.Millisecond,
	}}
	if runtime.GOOS == "darwin" {
		s.Control, s.File = "/bin/launchctl", filepath.Join(home, name+".plist")
	} else {
		user, err := os.UserHomeDir()
		if err == nil {
			s.Control, err = exec.LookPath("systemctl")
		}
		if err != nil {
			t.Fatal(err)
		}
		s.Systemd, s.File = true, filepath.Join(user, ".config", "systemd", "user", name+".service")
	}
	t.Cleanup(func() {
		if err := s.Uninstall(); err != nil {
			t.Errorf("remove the service %s yourself: %v", name, err)
		}
		if on, _ := s.Look(); on || s.Installed() {
			t.Errorf("the service %s is still there", name)
		}
		if t.Failed() {
			t.Logf("the log of the service:\n%s", s.Tail(40))
		}
	})
	do := func(what string, f func() error) {
		t.Helper()
		begin := time.Now()
		if err := f(); err != nil {
			t.Fatalf("%s: %v\n%s", what, err, s.Tail(20))
		}
		t.Logf("%s: %.1fs", what, time.Since(begin).Seconds())
	}
	pid := func() int {
		t.Helper()
		h, err := bridge.Running(s.Dir)
		if _, own := s.Look(); err != nil || !h.Runs() || h.PID != own {
			t.Fatalf("the bridge is process %d and the service %d: %v", h.PID, own, err)
		}
		return h.PID
	}

	// the homeserver is off, as at a login with no network yet.
	chat.Off(true)
	do("install", s.Install)
	first := pid()
	time.Sleep(3 * time.Second)
	if pid() != first {
		t.Error("the bridge ended because the homeserver is off")
	}
	chat.Off(false)

	// a restart in the middle of a question, and the answer comes while no bridge runs.
	one, err := chat.Say(t.Context(), "one")
	if err == nil {
		err = chat.Works(t.Context())
	}
	if err != nil {
		t.Fatal(err)
	}
	do("restart", s.Restart)
	if second := pid(); second == first {
		t.Error("the restart left the old bridge")
	}
	do("stop", s.Stop)
	if on, _ := s.Look(); on || !s.Installed() {
		t.Error("the service is on after the stop, or gone")
	}
	if err = chat.Answer("answer"); err != nil {
		t.Fatal(err)
	}
	do("start", s.Start)
	if err = chat.Got(t.Context(), one, "answer"); err != nil {
		t.Fatal(err)
	}
	do("one more restart", s.Restart)
	if err = chat.Got(t.Context(), one, "answer"); err != nil {
		t.Fatalf("after one more restart: %v", err)
	}

	// something that only the owner can repair ends it. After the repair, start works at
	// once, also right after the end.
	state := filepath.Join(s.Dir, "state.json")
	do("stop", s.Stop)
	do("start", s.Start)
	if err = os.Rename(state, state+".away"); err != nil {
		t.Fatal(err)
	}
	if err = syscall.Kill(pid(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// it comes again by itself after a crash, 30 seconds later, and finds no pairing.
	do("the start after a crash", func() error {
		return s.Until(45*time.Second, "it was not started again", func() (bool, error) {
			return strings.Contains(s.Tail(5), "run kali-matrix pair"), nil
		})
	})
	if h, err := bridge.Running(s.Dir); err != nil || h.Held {
		t.Errorf("a bridge with no pairing runs: %v", err)
	}
	if err = os.Rename(state+".away", state); err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	do("start after the repair", s.Start)
	if took := time.Since(begin); took > 15*time.Second {
		t.Errorf("the start took %v", took)
	}
	pid()
	if running, err := s.Status(); err != nil || !running || !strings.Contains(out.String(), "started by the service") {
		t.Errorf("status: %v, %v, %s", running, err, out)
	}
	do("uninstall", s.Uninstall)
	if h, err := bridge.Running(s.Dir); err != nil || h.Held {
		t.Errorf("a bridge runs after the uninstall: %v", err)
	}
	if b, err := os.ReadFile(s.Log); err != nil || strings.Contains(string(b), "@") || strings.Contains(string(b), "one\"") {
		t.Errorf("the log has a name or a text, or is not there: %v", err)
	}
	if _, err = os.Stat(state); errors.Is(err, os.ErrNotExist) {
		t.Error("uninstall removed data")
	}
}

// TestCommandsWithBrokenConfig: a wrong edit takes neither stop nor status away.
func TestCommandsWithBrokenConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("PATH", home) // no systemctl
	dir := filepath.Join(home, "bot")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock := holdLock(t, filepath.Join(dir, "lock"))
	var out strings.Builder
	err := run(t.Context(), []string{"status", "-dir", dir}, &out)
	if err == nil || !strings.Contains(err.Error(), "config.json") || !strings.Contains(out.String(), "running, process 1, not started by the service") {
		t.Errorf("status: %v, %s", err, out.String())
	}
	unlock()
	out.Reset()
	if err = run(t.Context(), []string{"stop", "-dir", dir}, &out); err != nil || out.String() != "stopped\n" {
		t.Errorf("stop: %v, %s", err, out.String())
	}
}
