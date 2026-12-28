package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/logfile"
	"github.com/cortexobscura/orca-bridges/core/service"
	"github.com/cortexobscura/orca-bridges/matrix/internal/bridge"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix/matrixtest"
)

// The stand-in for launchctl and systemctl keeps one service. While the service
// is on, a stand-in for the bridge runs. The real programs are never called.
const control = `#!/bin/sh
cd "$(dirname "$0")" || exit 9
echo "$*" >> calls
on() { test ! -f refuse && : > on; }
off() { rm -f on held; while test -f pid; do sleep 0.01; done; }
[ "$1" = --user ] && shift
case "$1" in
print) test -f on || exit 113; echo "x = {"; test -f pid && echo "	pid = $(cat pid)"; echo "}" ;;
bootstrap) test ! -f on && test -f "$3" && on ;;
bootout) test -f on && off; exit 36 ;;
kickstart) test -f on && sleep 30 ;;
show) if test -f on; then echo ActiveState=active; else echo ActiveState=inactive; fi
	echo "MainPID=$(cat pid 2>/dev/null || echo 0)" ;;
enable) on ;;
stop) off ;;
esac
`

// TestMain lets the test binary be a bridge that has the lock of a folder until
// SIGTERM.
func TestMain(m *testing.M) {
	matrixtest.Child()
	dir := os.Getenv("KALI_MATRIX_TEST_LOCK")
	if dir == "" {
		os.Exit(inNewHome(m))
	}
	end := make(chan os.Signal, 1)
	signal.Notify(end, syscall.SIGTERM)
	// #nosec G304 G703 -- a folder of a test.
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err == nil {
		// The kernel gives the lock one time only, as for a real bridge. And as a
		// real one it tries again, because a look of status has the lock for a moment.
		for try := 1; ; try++ {
			err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			if !errors.Is(err, syscall.EWOULDBLOCK) || try == 4 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err == nil {
			err = errors.Join(f.Truncate(0), os.WriteFile(f.Name(), []byte(os.Getenv("KALI_MATRIX_TEST_TEXT")+strconv.Itoa(os.Getpid())), 0o600))
		}
	}
	if err != nil {
		os.Exit(1)
	}
	<-end
	os.Exit(0)
}

// inNewHome keeps the tests out of the real home, and lets them run in parallel.
func inNewHome(m *testing.M) int {
	home, err := os.MkdirTemp("", "kali-matrix-test-")
	if err == nil {
		defer func() { _ = os.RemoveAll(home) }()
		err = os.Setenv("HOME", home)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path, mode); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// startBridge starts the stand-in for a bridge. ended is closed at its end.
func startBridge(t *testing.T, dir, text string) (pid int, ended chan struct{}) {
	t.Helper()
	cmd := exec.Command(os.Args[0]) // #nosec G204 -- this test binary.
	cmd.Env = append(os.Environ(), "KALI_MATRIX_TEST_LOCK="+dir, "KALI_MATRIX_TEST_TEXT="+text)
	if err := cmd.Start(); err != nil {
		t.Error(err)
		return 0, nil
	}
	ended = make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-ended })
	return cmd.Process.Pid, ended
}

// supervise does the work of launchd: a bridge runs while the service is on. With
// a file named crash none does. With one named held, launchd holds the next start back
// for 30 seconds after the last one, until the service is off.
func supervise(t *testing.T, dir, data string) {
	end, ended := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(end); <-ended })
	go func() {
		defer close(ended)
		pid, gone := 0, (chan struct{})(nil)
		for {
			want := exists(filepath.Join(dir, "on")) && !exists(filepath.Join(dir, "crash")) && !exists(filepath.Join(dir, "held"))
			switch {
			case want && pid == 0:
				pid, gone = startBridge(t, data, "run ")
				_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(pid)), 0o600)
			case !want && pid != 0:
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
			select {
			case <-gone:
				pid, gone = 0, nil
				_ = os.Remove(filepath.Join(dir, "pid"))
			case <-end:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
}

// paired is a folder after a real setup and a real pairing, on a homeserver in this
// process. Its files are read one time.
var paired = sync.OnceValues(func() (map[string][]byte, error) {
	server := matrixtest.NewServer()
	defer server.Close()
	chat, err := matrixtest.NewChat(context.Background(), matrixtest.Env{URL: server.URL})
	if err != nil {
		return nil, err
	}
	defer chat.End()
	files := map[string][]byte{}
	entries, err := os.ReadDir(chat.Dir())
	for _, e := range entries {
		if err == nil && e.Name() != "lock" {
			files[e.Name()], err = os.ReadFile(filepath.Join(chat.Dir(), e.Name()))
		}
	}
	return files, err
})

// copyFolder makes a data folder that is ready for run.
func copyFolder(t *testing.T, dir string) {
	t.Helper()
	files, err := paired()
	if err != nil {
		t.Fatal(err)
	}
	mkdir(t, dir, 0o700)
	for name, b := range files {
		write(t, filepath.Join(dir, name), string(b), 0o600)
	}
}

// each runs a test with the stand-ins for launchd and for systemd. The files of
// the service are in dir, and the data folder is ready for run.
func each(t *testing.T, test func(t *testing.T, s *Service, out *bytes.Buffer, dir string)) {
	for _, systemd := range []bool{false, true} {
		t.Run(map[bool]string{false: "launchd", true: "systemd"}[systemd], func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			in := func(name string) string { return filepath.Join(dir, name) }
			// #nosec G306 -- it must be executable.
			write(t, in("control"), control, 0o700)
			data := in("data")
			copyFolder(t, data)
			supervise(t, dir, data)
			out := &bytes.Buffer{}
			test(t, &Service{Dir: data, Shared: in("shared"), Service: service.Service{
				Program: program, Label: "test.kali-matrix", Bin: "/opt/a & b/<kali>", Log: in("logs/x.log"),
				File: in("agents/test"), Control: in("control"), Systemd: systemd, Out: out,
				Patience: 10 * time.Second, StartWait: 10 * time.Second, Poll: 10 * time.Millisecond,
			}}, out, dir)
		})
	}
}

func TestRenderForLaunchd(t *testing.T) {
	s := &Service{Dir: "/d %h", Service: service.Service{Program: program, Label: "test.kali-matrix", Bin: "/opt/a & b/<kali>", Log: "/l", Control: "x"}}
	b, err := s.Render()
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for d := xml.NewDecoder(bytes.NewReader(b)); ; {
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if c, ok := token.(xml.CharData); ok && strings.TrimSpace(string(c)) != "" {
			texts = append(texts, string(c))
		}
	}
	got := strings.Join(texts, "|")
	for _, want := range []string{
		"Label|test.kali-matrix|", "ProgramArguments|/opt/a & b/<kali>|service|-dir|/d %h|-log|/l|",
		"RunAtLoad|", "KeepAlive|SuccessfulExit|", "ThrottleInterval|30",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %s", want, got)
		}
	}
	if bytes.Contains(b, []byte("EnvironmentVariables")) {
		t.Error("the service gets variables")
	}
	if tool, err := exec.LookPath("plutil"); err == nil {
		path := filepath.Join(t.TempDir(), "x.plist")
		write(t, path, string(b), 0o600)
		// #nosec G204 -- the tool of the system, on a file of this test.
		if out, err := exec.Command(tool, "-lint", path).CombinedOutput(); err != nil {
			t.Errorf("%v: %s", err, out)
		}
	}
}

func TestRenderForSystemd(t *testing.T) {
	s := &Service{Dir: `/d %h $HOME`, Service: service.Service{Program: program, Bin: `/opt/a b%/$kali`, Log: `/l\x`, Control: "x", Systemd: true}}
	b, err := s.Render()
	want := `ExecStart=:"/opt/a b%%/$kali" service -dir "/d %%h $HOME" -log "/l\\x"` + "\n"
	if err != nil || !strings.Contains(string(b), want) {
		t.Errorf("%v: no %s in %s", err, want, b)
	}
	s.Dir = "/a\nExecStartPre=/bin/x"
	if _, err := s.Render(); err == nil {
		t.Error("a path with a new line was accepted")
	}
	// systemd refuses these in the path of a program, however they are written. launchd
	// takes them.
	for _, bin := range []string{`/opt/"kali"`, "/opt/it's/kali", `/opt/a\b`} {
		s.Dir, s.Bin, s.Systemd = "/d", bin, true
		if _, err := s.Render(); err == nil || !strings.Contains(err.Error(), "systemd") {
			t.Errorf("systemd gets the program %s: %v", bin, err)
		}
		s.Systemd = false
		if _, err := s.Render(); err != nil {
			t.Errorf("launchd does not get the program %s: %v", bin, err)
		}
	}
}

func TestEachFolderHasItsOwnService(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	usual := filepath.Join(home, ".config", "kali-matrix")
	mkdir(t, usual, 0o700)
	link := filepath.Join(home, "link")
	if err := os.Symlink(usual, link); err != nil {
		t.Fatal(err)
	}
	label := func(dir string) string {
		s, err := New(dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(s.Log, home) || !strings.HasPrefix(s.File, home) && s.File != "" {
			t.Errorf("outside of the home: %s, %s", s.Log, s.File)
		}
		return s.Label
	}
	want := map[bool]string{true: "com.github.cortexobscura.kali-matrix", false: "kali-matrix"}[runtime.GOOS == "darwin"]
	if got := label(usual); got != want {
		t.Errorf("the default folder: %s", got)
	}
	if got := label(link); got != want {
		t.Errorf("a link to the default folder: %s", got)
	}
	a, b := label(filepath.Join(home, "a")), label(filepath.Join(home, "b"))
	if a == want || b == want || a == b || !strings.HasPrefix(a, want+"-") {
		t.Errorf("other folders: %s, %s", a, b)
	}
}

// pid is the bridge that runs now.
func (s *Service) pid(t *testing.T) int {
	t.Helper()
	h, err := bridge.Running(s.Dir)
	if err != nil || !h.Runs() {
		t.Fatalf("no bridge runs: %v", err)
	}
	return h.PID
}

func TestInstallStopStartUninstall(t *testing.T) {
	each(t, func(t *testing.T, s *Service, out *bytes.Buffer, dir string) {
		step := func(name string, do func() error, wantOn, wantFile bool) {
			t.Helper()
			if err := do(); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if exists(filepath.Join(dir, "on")) != wantOn || exists(s.File) != wantFile {
				t.Fatalf("%s: on %v, file %v", name, !wantOn, exists(s.File))
			}
		}
		status := func(want bool, texts ...string) {
			t.Helper()
			out.Reset()
			running, err := s.Status()
			if err != nil || running != want {
				t.Errorf("status: %v, %v", running, err)
			}
			for _, text := range texts {
				if !strings.Contains(out.String(), text) {
					t.Errorf("no %q in %s", text, out)
				}
			}
		}
		for _, do := range []func() error{s.Start, s.Restart} {
			if err := do(); err == nil || !strings.Contains(err.Error(), "not installed") {
				t.Errorf("start: %v", err)
			}
		}
		step("uninstall nothing", s.Uninstall, false, false)
		status(false, "not running", "not installed")
		step("install", s.Install, true, true)
		status(true, "started by the service", "service:    on\n")
		step("install again", s.Install, true, true)
		first := s.pid(t)
		step("start twice", s.Start, true, true)
		if s.pid(t) != first {
			t.Error("a second start made another bridge")
		}
		step("restart", s.Restart, true, true)
		if s.pid(t) == first {
			t.Error("the restart left the old bridge")
		}
		step("stop", s.Stop, false, true)
		step("stop again", s.Stop, false, true)
		status(false, "not running", "off until the next login")
		step("start", s.Start, true, true)
		step("stop", s.Stop, false, true)
		step("restart after a stop", s.Restart, true, true)
		step("uninstall", s.Uninstall, false, false)
		step("uninstall again", s.Uninstall, false, false)
		if !exists(filepath.Join(s.Dir, "state.json")) || !exists(filepath.Join(s.Dir, "config.json")) {
			t.Error("uninstall removed data")
		}
		b, err := os.ReadFile(filepath.Join(dir, "calls"))
		if err != nil {
			t.Fatal(err)
		}
		mine := map[bool]string{false: "gui/", true: "--user "}[s.Systemd]
		for line := range strings.Lines(string(b)) {
			if !strings.Contains(line, mine) {
				t.Errorf("a call that is not for this user: %s", line)
			}
		}
	})
}

// The program was moved to a path that systemd cannot have. That must not end the
// service that works.
func TestInstallFromAPathThatSystemdRefuses(t *testing.T) {
	each(t, func(t *testing.T, s *Service, _ *bytes.Buffer, _ string) {
		if err := s.Install(); err != nil {
			t.Fatal(err)
		}
		first := s.pid(t)
		s.Bin = "/opt/it's/kali"
		err := s.Install()
		if s.Systemd && (err == nil || s.pid(t) != first) {
			t.Errorf("the service was ended, or installed: %v", err)
		}
		if !s.Systemd && err != nil {
			t.Error(err)
		}
	})
}

func TestAnotherBridgeRuns(t *testing.T) {
	each(t, func(t *testing.T, s *Service, out *bytes.Buffer, dir string) {
		refuses := func(what string, do func() error) {
			t.Helper()
			if err := do(); err == nil || !strings.Contains(err.Error(), "stop it first") {
				t.Errorf("%s: %v", what, err)
			}
		}
		pid, ended := startBridge(t, s.Dir, "run ")
		if err := s.Until(s.Patience, "no bridge", func() (bool, error) { ok, err := s.Status(); return ok, err }); err != nil {
			t.Fatal(err)
		}
		refuses("install", s.Install)
		if exists(s.File) || exists(filepath.Join(dir, "on")) {
			t.Error("install changed something")
		}

		// The service is on already, as after a login. Its own bridge gets no lock
		// and ends, and a bridge that runs is no success.
		mkdir(t, filepath.Dir(s.File), 0o700)
		write(t, s.File, "", 0o600)
		write(t, filepath.Join(dir, "crash"), "", 0o600)
		write(t, filepath.Join(dir, "on"), "", 0o600)
		refuses("install over a service", s.Install)
		refuses("start", s.Start)
		refuses("restart", s.Restart)
		out.Reset()
		if running, err := s.Status(); err != nil || !running ||
			!strings.Contains(out.String(), fmt.Sprintf("process %d, not started by the service", pid)) || !strings.Contains(out.String(), "takes over") {
			t.Errorf("status: %v, %v, %s", running, err, out)
		}
		select {
		case <-ended:
			t.Fatal("the other bridge ended")
		default:
		}

		// Stop ends both.
		if err := s.Stop(); err != nil {
			t.Fatal(err)
		}
		<-ended
		if exists(filepath.Join(dir, "on")) {
			t.Error("the service is on after a stop")
		}
	})
}

// A copy of the folder has a lock of its own, and the same account.
func TestACopyRuns(t *testing.T) {
	each(t, func(t *testing.T, s *Service, _ *bytes.Buffer, dir string) {
		if err := s.Install(); err != nil {
			t.Fatal(err)
		}
		pid := s.pid(t)
		// the stand-in for a bridge takes only the lock of the folder.
		account := filepath.Join(s.Shared, accountLock(t, s.Dir))
		mkdir(t, s.Shared, 0o700)
		holdFile(t, account, "run "+strconv.Itoa(pid))
		if err := s.Start(); err != nil {
			t.Errorf("the own bridge has the account: %v", err)
		}
		write(t, account, "run 1", 0o600)
		for _, do := range []func() error{s.Start, s.Restart, s.Install} {
			if err := do(); err == nil || !strings.Contains(err.Error(), "another folder") {
				t.Errorf("got %v", err)
			}
		}
		if s.pid(t) != pid {
			t.Error("the running bridge was ended")
		}
	})
}

// accountLock is the name that bridge.Folder gives the lock of its account.
func accountLock(t *testing.T, dir string) string {
	t.Helper()
	var c struct{ Bot string }
	b, err := os.ReadFile(filepath.Join(dir, "config.json")) // #nosec G304 -- a file of this test
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(c.Bot))
	return "account-" + hex.EncodeToString(sum[:8]) + ".lock"
}

// setup, pair and status have the folder too, and stop must not end them.
func TestAPairingRuns(t *testing.T) {
	each(t, func(t *testing.T, s *Service, _ *bytes.Buffer, _ string) {
		hold(t, s.Dir, "pair "+strconv.Itoa(os.Getpid()))
		if err := s.Install(); err == nil || !strings.Contains(err.Error(), "another kali-matrix") || exists(s.File) {
			t.Errorf("install: %v", err)
		}
		if err := s.Stop(); err != nil {
			t.Errorf("stop: %v", err)
		}
		if running, err := s.Status(); err != nil || running {
			t.Errorf("status: %v, %v", running, err)
		}
	})
}

func hold(t *testing.T, dir, text string) { t.Helper(); holdFile(t, filepath.Join(dir, "lock"), text) }

func holdFile(t *testing.T, path, text string) {
	t.Helper()
	write(t, path, text, 0o600)
	f, err := os.Open(path) // #nosec G304 -- a file of this test.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
}

func TestInstallRefuses(t *testing.T) {
	for name, spoil := range map[string]func(s *Service) error{
		"no configuration": func(s *Service) error { return os.Remove(filepath.Join(s.Dir, "config.json")) },
		"no pairing":       func(s *Service) error { return os.Remove(filepath.Join(s.Dir, "state.json")) },
		"no login":         func(s *Service) error { return os.Remove(filepath.Join(s.Dir, "login.json")) },
		"no key store":     func(s *Service) error { return os.Remove(filepath.Join(s.Dir, "crypto.db")) },
		"a damaged store": func(s *Service) error {
			return os.WriteFile(filepath.Join(s.Dir, "crypto.db"), bytes.Repeat([]byte("no "), 5000), 0o600)
		},
		"an open file":   func(s *Service) error { return os.Chmod(filepath.Join(s.Dir, "login.json"), 0o640) }, // #nosec G302 -- the same
		"an open folder": func(s *Service) error { return os.Chmod(s.Dir, 0o750) },                              // #nosec G302 -- the wrong mode is the test.
		"go run":         func(s *Service) error { s.Bin = "/tmp/go-build1/b001/exe/kali-matrix"; return nil },
	} {
		t.Run(name, func(t *testing.T) {
			each(t, func(t *testing.T, s *Service, _ *bytes.Buffer, dir string) {
				if err := spoil(s); err != nil {
					t.Fatal(err)
				}
				if err := s.Install(); err == nil {
					t.Fatal("installed")
				}
				if exists(s.File) || exists(filepath.Join(dir, "on")) {
					t.Error("something changed")
				}
			})
		})
	}
	t.Run("launchd refuses", func(t *testing.T) {
		each(t, func(t *testing.T, s *Service, _ *bytes.Buffer, dir string) {
			write(t, filepath.Join(dir, "refuse"), "", 0o600)
			if err := s.Install(); err == nil {
				t.Error("no error")
			}
		})
	})
}

// launchd takes the service, but no bridge comes up.
func TestNoBridgeAfterTheStart(t *testing.T) {
	each(t, func(t *testing.T, s *Service, out *bytes.Buffer, dir string) {
		s.StartWait = 100 * time.Millisecond
		write(t, filepath.Join(dir, "crash"), "", 0o600)
		for _, do := range []func() error{s.Install, s.Start, s.Restart} {
			if err := do(); err == nil || !strings.Contains(err.Error(), "did not start a bridge") {
				t.Errorf("got %v", err)
			}
		}
		if out.Len() != 0 {
			t.Errorf("printed %s", out)
		}
	})
}

// Somebody starts a bridge in a terminal right after the look of install. That a bridge
// runs is then no success of the service.
func TestAnotherBridgeWasFaster(t *testing.T) {
	each(t, func(t *testing.T, s *Service, _ *bytes.Buffer, dir string) {
		s.StartWait = 2 * time.Second
		write(t, filepath.Join(dir, "crash"), "", 0o600)
		other := make(chan int, 1)
		go func() {
			_ = s.Until(s.Patience, "", func() (bool, error) { return exists(filepath.Join(dir, "on")), nil })
			pid, _ := startBridge(t, s.Dir, "run ")
			other <- pid
		}()
		if err := s.Install(); err == nil || !strings.Contains(err.Error(), "did not start a bridge") {
			t.Errorf("got %v", err)
		}
		if pid := <-other; s.pid(t) != pid {
			t.Error("the other bridge does not run, so this proves nothing")
		}
	})
}

// The bridge ended because the owner had to repair something. The service can still be on.
func TestStartAfterARepair(t *testing.T) {
	each(t, func(t *testing.T, s *Service, _ *bytes.Buffer, dir string) {
		if err := s.Install(); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "held"), "", 0o600)
		err := s.Until(s.Patience, "the bridge did not end", func() (bool, error) { _, pid := s.Look(); return pid == 0, nil })
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Start(); err != nil {
			t.Fatal(err)
		}
		s.pid(t)
	})
}

// A wrong edit while the bridge runs must not take away stop and status.
func TestBrokenConfiguration(t *testing.T) {
	each(t, func(t *testing.T, s *Service, out *bytes.Buffer, dir string) {
		if err := s.Install(); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(s.Dir, "config.json"), "{", 0o600)
		if running, err := s.Status(); err != nil || !running {
			t.Errorf("status: %v, %v", running, err)
		}
		pid := s.pid(t)
		for _, do := range []func() error{s.Start, s.Restart, s.Install} {
			if err := do(); err == nil || !strings.Contains(err.Error(), "config.json") {
				t.Errorf("start: %v", err)
			}
			if s.pid(t) != pid {
				t.Error("the running bridge was ended for a start that cannot work")
			}
		}
		if err := s.Stop(); err != nil || exists(filepath.Join(dir, "pid")) {
			t.Errorf("stop: %v", err)
		}
	})
}

func TestNoControl(t *testing.T) {
	each(t, func(t *testing.T, s *Service, out *bytes.Buffer, dir string) {
		s.Control, s.File = "", ""
		render := func() error { _, err := s.Render(); return err }
		for name, do := range map[string]func() error{"install": s.Install, "uninstall": s.Uninstall, "start": s.Start, "restart": s.Restart, "plist": render} {
			if err := do(); err == nil || !strings.Contains(err.Error(), "needs launchd or systemd") {
				t.Errorf("%s: %v", name, err)
			}
		}
		_, ended := startBridge(t, s.Dir, "run ")
		if err := s.Until(s.Patience, "no bridge", s.Status); err != nil {
			t.Fatal(err)
		}
		if err := s.Stop(); err != nil {
			t.Errorf("stop: %v", err)
		}
		<-ended
		if !strings.Contains(out.String(), "no launchd and no systemd") || exists(filepath.Join(dir, "calls")) {
			t.Errorf("status: %s", out)
		}
	})
}

func TestStatusShowsALogThatCannotBeOpened(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(t *testing.T, log string)
		bad     bool
	}{
		"never started":   {func(*testing.T, string) {}, false},
		"good":            {func(t *testing.T, log string) { mkdir(t, filepath.Dir(log), 0o700); write(t, log, "a line\n", 0o600) }, false},
		"a folder":        {func(t *testing.T, log string) { mkdir(t, log, 0o700) }, true},
		"no folder there": {func(t *testing.T, log string) { write(t, filepath.Dir(log), "", 0o600) }, true},
		"read only": {func(t *testing.T, log string) {
			mkdir(t, filepath.Dir(log), 0o700)
			write(t, log, "a line\n", 0o400)
		}, true},
		"folder read only": {func(t *testing.T, log string) { mkdir(t, filepath.Dir(log), 0o500) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			if os.Getuid() == 0 && strings.Contains(name, "read only") {
				t.Skip("root can write everywhere")
			}
			out := &bytes.Buffer{}
			dir := t.TempDir()
			s := &Service{Dir: dir, Service: service.Service{Log: filepath.Join(dir, "logs", "x.log"), Out: out}}
			c.prepare(t, s.Log)
			before := exists(s.Log)
			if _, err := s.Status(); err != nil || strings.Contains(out.String(), "cannot be opened") != c.bad {
				t.Errorf("%v, %s", err, out)
			}
			if exists(s.Log) != before {
				t.Error("status made the log")
			}
			// The service agrees.
			if l, err := logfile.Open(s.Log); (err != nil) != c.bad {
				t.Errorf("open: %v", err)
			} else if err == nil {
				_ = l.Close()
			}
		})
	}
}
