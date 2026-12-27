package service

import (
	"bytes"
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
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/logfile"
	"github.com/cortexobscura/orca-bridges/core/service"
	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

// The stand-in for launchctl and systemctl keeps one service. While the service
// is on, a stand-in for the bridge runs. The real programs are never called.
const control = `#!/bin/sh
cd "$(dirname "$0")" || exit 9
echo "$*" >> calls
on() { test ! -f refuse && : > on; }
off() { rm -f on; while test -f pid; do sleep 0.01; done; }
[ "$1" = --user ] && shift
case "$1" in
print) test -f on || exit 113; echo "x = {"; test -f pid && echo "	pid = $(cat pid)"; echo "}" ;;
bootstrap) test ! -f on && test -f "$3" && on ;;
bootout) test -f on && off; exit 36 ;;
kickstart) test -f on ;;
show) if test -f on; then echo ActiveState=active; else echo ActiveState=inactive; fi
	echo "MainPID=$(cat pid 2>/dev/null || echo 0)" ;;
enable) on ;;
stop) off ;;
esac
`

// TestMain lets the test binary be a bridge that has the lock of a folder until
// SIGTERM.
func TestMain(m *testing.M) {
	dir := os.Getenv("KALI_DELTA_TEST_LOCK")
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
			err = errors.Join(f.Truncate(0), os.WriteFile(f.Name(), []byte(os.Getenv("KALI_DELTA_TEST_TEXT")+strconv.Itoa(os.Getpid())), 0o600))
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
	home, err := os.MkdirTemp("", "kali-delta-test-")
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
	cmd.Env = append(os.Environ(), "KALI_DELTA_TEST_LOCK="+dir, "KALI_DELTA_TEST_TEXT="+text)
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
// a file named crash none does.
func supervise(t *testing.T, dir, data string) {
	end, ended := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(end); <-ended })
	go func() {
		defer close(ended)
		pid, gone := 0, (chan struct{})(nil)
		for {
			want := exists(filepath.Join(dir, "on")) && !exists(filepath.Join(dir, "crash"))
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
			mkdir(t, data, 0o700)
			write(t, filepath.Join(data, "config.json"), `{"relay":"relay.example.org","display_name":"x",
				"bot_id":"00000000-0000-4000-8000-000000000001","mailbox_workspace":"/a","orca_bin":"/usr/bin/false"}`, 0o600)
			write(t, filepath.Join(data, "state.json"), `{"owner":{"contact":11,"chat":111,"floor":5,"fingerprints":["BOT","KEY"]}}`, 0o600)
			core, err := deltachat.Path(filepath.Join(data, "core", deltachat.Version()))
			if err != nil {
				t.Fatal(err)
			}
			mkdir(t, filepath.Dir(core), 0o700)
			write(t, core, "", 0o600)
			supervise(t, dir, data)
			out := &bytes.Buffer{}
			test(t, &Service{Dir: data, Service: service.Service{
				Program: program, Label: "test.kali-delta", Bin: "/opt/a & b/<kali>", Log: in("logs/x.log"),
				File: in("agents/test"), Control: in("control"), Systemd: systemd, Out: out,
				Patience: 10 * time.Second, StartWait: 10 * time.Second, Poll: 10 * time.Millisecond,
			}}, out, dir)
		})
	}
}

func TestRenderForLaunchd(t *testing.T) {
	s := &Service{Dir: "/d %h", Service: service.Service{Program: program, Label: "test.kali-delta", Bin: "/opt/a & b/<kali>", Log: "/l", Control: "x"}}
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
		"Label|test.kali-delta|", "ProgramArguments|/opt/a & b/<kali>|service|-dir|/d %h|-log|/l|",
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
	s := &Service{Dir: `/d %h $HOME`, Service: service.Service{Program: program, Bin: `/opt/a b/"kali"`, Log: `/l\x`, Control: "x", Systemd: true}}
	b, err := s.Render()
	want := `ExecStart=:"/opt/a b/\"kali\"" service -dir "/d %%h $HOME" -log "/l\\x"` + "\n"
	if err != nil || !strings.Contains(string(b), want) {
		t.Errorf("%v: no %s in %s", err, want, b)
	}
	s.Dir = "/a\nExecStartPre=/bin/x"
	if _, err := s.Render(); err == nil {
		t.Error("a path with a new line was accepted")
	}
}

func TestEachFolderHasItsOwnService(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	usual := filepath.Join(home, ".config", "kali-delta")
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
	want := map[bool]string{true: "com.github.cortexobscura.kali-delta", false: "kali-delta"}[runtime.GOOS == "darwin"]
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
		if err := s.Start(); err == nil || !strings.Contains(err.Error(), "not installed") {
			t.Errorf("start: %v", err)
		}
		step("uninstall nothing", s.Uninstall, false, false)
		status(false, "not running", "not installed")
		step("install", s.Install, true, true)
		status(true, "started by the service", "service:  on\n")
		step("install again", s.Install, true, true)
		step("start twice", s.Start, true, true)
		step("stop", s.Stop, false, true)
		step("stop again", s.Stop, false, true)
		status(false, "not running", "off until the next login")
		step("start", s.Start, true, true)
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

// A version before the service wrote no process id, and nothing can be guessed.
func TestAnOlderBridgeRuns(t *testing.T) {
	each(t, func(t *testing.T, s *Service, out *bytes.Buffer, _ string) {
		hold(t, s.Dir, "run")
		if err := s.Install(); err == nil || !strings.Contains(err.Error(), "stop it first") {
			t.Errorf("install: %v", err)
		}
		if err := s.Stop(); err == nil || !strings.Contains(err.Error(), "ctrl-c") {
			t.Errorf("stop: %v", err)
		}
		if running, err := s.Status(); err != nil || !running || !strings.Contains(out.String(), "older version") {
			t.Errorf("status: %v, %v, %s", running, err, out)
		}
	})
}

// setup, pair and status have the folder too, and stop must not end them.
func TestAPairingRuns(t *testing.T) {
	each(t, func(t *testing.T, s *Service, _ *bytes.Buffer, _ string) {
		hold(t, s.Dir, " "+strconv.Itoa(os.Getpid()))
		if err := s.Install(); err == nil || !strings.Contains(err.Error(), "another kali-delta") || exists(s.File) {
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

func hold(t *testing.T, dir, text string) {
	t.Helper()
	path := filepath.Join(dir, "lock")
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
		"no owner":         func(s *Service) error { return os.Remove(filepath.Join(s.Dir, "state.json")) },
		"no core":          func(s *Service) error { return os.RemoveAll(filepath.Join(s.Dir, "core")) },
		"an open folder":   func(s *Service) error { return os.Chmod(s.Dir, 0o750) }, // #nosec G302 -- the wrong mode is the test.
		"go run":           func(s *Service) error { s.Bin = "/tmp/go-build1/b001/exe/kali-delta"; return nil },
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
		for _, do := range []func() error{s.Install, s.Start} {
			if err := do(); err == nil || !strings.Contains(err.Error(), "did not start a bridge") {
				t.Errorf("got %v", err)
			}
		}
		if out.Len() != 0 {
			t.Errorf("printed %s", out)
		}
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
		if err := s.Start(); err == nil || !strings.Contains(err.Error(), "config.json") {
			t.Errorf("start: %v", err)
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
		for name, do := range map[string]func() error{"install": s.Install, "uninstall": s.Uninstall, "start": s.Start, "plist": render} {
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
