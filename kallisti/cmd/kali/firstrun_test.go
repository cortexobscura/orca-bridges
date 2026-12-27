//go:build darwin || linux

package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/bridge"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/service"
)

func (s *screen) in(name string) string { return filepath.Join(filepath.Dir(s.config), name) }

func (s *screen) read(path string) string {
	s.t.Helper()
	b, err := os.ReadFile(path) // #nosec G304 -- a path of the test.
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.t.Fatal(err)
	}
	return string(b)
}

// awaitIn waits until a file has all the texts.
func (s *screen) awaitIn(path string, texts ...string) {
	s.t.Helper()
	for _, want := range texts {
		for try := 0; !strings.Contains(s.read(path), want); try++ {
			if try == 1500 {
				s.t.Fatalf("no %q in\n%s", want, s.read(path))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// kali runs the program with the configuration of the setup until its log has
// all the texts, and then stops it.
func (s *screen) kali(args []string, texts ...string) {
	s.t.Helper()
	log := s.in("stderr")
	f, err := os.Create(log) // #nosec G304 -- a path of the test.
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	// #nosec G204 -- this test binary.
	cmd := exec.Command(os.Args[0], append([]string{"-config", s.config}, args...)...)
	cmd.Env, cmd.Stderr = append(os.Environ(), "KALI_TEST_MAIN=1"), f
	if err = cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	s.awaitIn(log, texts...)
	if err = cmd.Process.Signal(syscall.SIGTERM); err != nil {
		s.t.Fatal(err)
	}
	if err = cmd.Wait(); err != nil {
		s.t.Errorf("%v\n%s", err, s.read(log))
	}
}

func (s *screen) posts() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.messages) }

// The file of the setup, as it is, does the next steps of the readme: the dry
// run, which makes nothing, and the first start, which makes the terminal.
func TestFirstRunAfterTheSetup(t *testing.T) {
	t.Parallel()
	s := newScreen(t)
	s.finish()
	posts := s.posts()
	s.kali([]string{"-dry-run"}, "a start without -dry-run makes one", "bridge started", "event stream open")
	if calls := s.read(s.in("calls")); strings.Contains(calls, "terminal create") || strings.Contains(calls, "orchestration") {
		t.Errorf("the dry run called\n%s", calls)
	}
	if _, err := os.Lstat(s.in("state.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the dry run wrote state: %v", err)
	}
	for range 2 { // The second start keeps the terminal of the first one.
		s.kali(nil, "bridge started", "event stream open")
	}
	if s.posts() != posts {
		t.Error("something was posted")
	}
	s.madeOne()
}

// madeOne looks for the one new terminal, in the calls and in the state.
func (s *screen) madeOne() {
	s.t.Helper()
	calls := s.read(s.in("calls"))
	if strings.Count(calls, "terminal create --worktree path:/a/main ") != 1 {
		s.t.Errorf("the calls are\n%s", calls)
	}
	if state := s.read(s.in("state.json")); !strings.Contains(state, madeTerminal) {
		s.t.Errorf("the state is %s", state)
	}
}

// The stand-in for launchctl starts what the launchd file names. A real one is
// never called.
const startingLaunchctl = `#!/bin/sh
cd "${0%/*}" || exit 9
case "$1" in
print) test -f pid && kill -0 "$(cat pid)" 2>/dev/null ;;
bootstrap)
	set --
	while read -r line; do set -- "$@" "$line"; done <<END
$(sed -n '/<key>ProgramArguments/,/<\/array>/s/.*<string>\(.*\)<\/string>.*/\1/p' test.plist)
END
	KALI_TEST_MAIN=1 "$@" >/dev/null 2>&1 </dev/null &
	echo $! > pid ;;
bootout) kill "$(cat pid)" ;;
esac
`

// kali install with the same file, up to a bridge that runs.
func TestInstallAfterTheSetup(t *testing.T) {
	t.Parallel()
	s := newScreen(t)
	s.finish()
	// #nosec G306 -- the stand-in for launchctl must be executable.
	if err := os.WriteFile(s.in("launchctl"), []byte(startingLaunchctl), 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(self, s.in("kali")); err != nil { // Its own path is one of go run.
		t.Fatal(err)
	}
	var out bytes.Buffer
	a, err := service.New(s.config, &out)
	if err != nil {
		t.Fatal(err)
	}
	a.Label, a.File, a.Log = "test.kali", s.in("test.plist"), s.in("kali.log")
	a.Control, a.Systemd, a.Bin = s.in("launchctl"), false, s.in("kali")
	a.Patience, a.StartWait, a.Poll = 20*time.Second, 20*time.Second, 20*time.Millisecond
	t.Cleanup(func() {
		if pid, running, err := bridge.Running(s.in("state.json")); err == nil && running && pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	if err = a.Install(); err != nil {
		t.Fatalf("%v\n%s", err, s.read(a.Log))
	}
	s.awaitIn(a.Log, "new mailbox terminal", "bridge started", "event stream open")
	s.madeOne()
	if err = a.Stop(); err != nil {
		t.Error(err)
	}
	s.awaitIn(a.Log, "bridge stopped")
	if strings.Contains(s.read(a.Log), "level=ERROR") {
		t.Errorf("the log has\n%s", s.read(a.Log))
	}
}
