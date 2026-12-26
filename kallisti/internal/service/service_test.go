package service

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The stand-in for launchctl keeps one agent. A real one is never called.
const launchctl = `#!/bin/sh
cd "$(dirname "$0")" || exit 9
echo "$*" >> calls
case "$1" in
print) test -f loaded ;;
bootstrap) test ! -f refuse && test ! -f loaded && cp "$3" loaded ;;
bootout) test -f loaded && rm loaded; while test -f runs; do sleep 0.01; done; exit 36 ;;
kickstart) test -f loaded ;;
esac
`

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

// bridgeOfLaunchd has the lock of the state file while launchd has the agent, as
// the real bridge does. With a file named crash it does not start.
func bridgeOfLaunchd(t *testing.T, dir string) {
	in := func(name string) string { return filepath.Join(dir, name) }
	end, ended := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(end); <-ended })
	go func() {
		defer close(ended)
		var lock *os.File
		for {
			switch want := exists(in("loaded")) && !exists(in("crash")); {
			case want && lock == nil:
				_ = os.WriteFile(in("runs"), nil, 0o600)
				if f, err := os.OpenFile(in("state.json.lock"), os.O_CREATE|os.O_RDWR, 0o600); err == nil {
					_ = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
					lock = f
				}
			case !want && lock != nil:
				_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
				_ = lock.Close()
				lock = nil
				_ = os.Remove(in("runs"))
			}
			select {
			case <-end:
				if lock != nil {
					_ = lock.Close()
				}
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
}

// agent returns an agent whose files are all in one temporary folder.
func agent(t *testing.T) (*Agent, *bytes.Buffer, string) {
	t.Helper()
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	write(t, in("token"), "kallisti_pat_not_a_real_token", 0o600)
	write(t, in("orca"), "#!/bin/sh\nexit 1\n", 0o700)
	write(t, in("launchctl"), launchctl, 0o700)
	config, err := json.Marshal(map[string]any{
		"server": "http://127.0.0.1:9", "token_file": in("token"), "username": "kali", "channel_id": 9,
		"allowed_user_ids": []int{7}, "bot_id": "00000000-0000-4000-8000-000000000001", "chat_id": "new",
		"mailbox_workspace": "/a/workspace", "state_file": in("state.json"), "orca_bin": in("orca"),
	})
	if err != nil {
		t.Fatal(err)
	}
	write(t, in("config.json"), string(config), 0o600)
	out := &bytes.Buffer{}
	bridgeOfLaunchd(t, dir)
	return &Agent{
		Label: "test.kali", Bin: "/opt/kali & co/<kali>", Config: in("config.json"), Log: in("logs/kali.log"),
		Plist: in("LaunchAgents/test.kali.plist"), Launchctl: in("launchctl"), Out: out,
		Patience: 5 * time.Second, StartWait: 5 * time.Second, Poll: 10 * time.Millisecond,
	}, out, dir
}

func calls(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func TestRender(t *testing.T) {
	a, _, dir := agent(t)
	b, err := a.Render()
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
		"Label|test.kali|", "ProgramArguments|" + a.Bin + "|service|-config|" + a.Config + "|-log|" + a.Log + "|",
		"RunAtLoad|", "KeepAlive|SuccessfulExit|", "ThrottleInterval|30",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %s", want, got)
		}
	}
	if bytes.Contains(b, []byte("ORCA_")) || bytes.Contains(b, []byte("EnvironmentVariables")) {
		t.Error("the agent gets variables")
	}
	if tool, err := exec.LookPath("plutil"); err == nil {
		path := filepath.Join(dir, "x.plist")
		write(t, path, string(b), 0o600)
		// #nosec G204 -- the tool of the system, on a file of this test.
		if out, err := exec.Command(tool, "-lint", path).CombinedOutput(); err != nil {
			t.Errorf("%v: %s", err, out)
		}
	}
}

func TestInstallStopStartUninstall(t *testing.T) {
	a, out, dir := agent(t)
	loaded := filepath.Join(dir, "loaded")
	step := func(name string, do func() error, wantLoaded, wantFile bool) {
		t.Helper()
		if err := do(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if exists(loaded) != wantLoaded || exists(a.Plist) != wantFile {
			t.Fatalf("%s: loaded %v, file %v", name, exists(loaded), exists(a.Plist))
		}
	}
	if err := a.Start(); err == nil {
		t.Error("started what is not installed")
	}
	step("install", a.Install, true, true)
	step("install again", a.Install, true, true)
	step("start twice", a.Start, true, true)
	step("stop", a.Stop, false, true)
	step("stop again", a.Stop, false, true)
	out.Reset()
	if running, err := a.Status(); err != nil || running || !strings.Contains(out.String(), "stopped until the next login") {
		t.Errorf("got %v, %v, %s", running, err, out)
	}
	// The launchd file names the configuration, so start does not need it.
	config := a.Config
	a.Config = filepath.Join(dir, "none.json")
	step("start", a.Start, true, true)
	a.Config = config
	step("uninstall", a.Uninstall, false, false)
	step("uninstall again", a.Uninstall, false, false)
	for _, name := range []string{"config.json", "token"} {
		if !exists(filepath.Join(dir, name)) {
			t.Errorf("uninstall removed %s", name)
		}
	}
	for line := range strings.Lines(calls(t, dir)) {
		if !strings.Contains(line, "gui/") {
			t.Errorf("call outside the domain of the user: %s", line)
		}
	}
}

func TestNoLaunchd(t *testing.T) {
	a, out, dir := agent(t)
	a.Launchctl, a.Plist, a.Log = "", "", ""
	render := func() error { _, err := a.Render(); return err }
	for name, do := range map[string]func() error{"install": a.Install, "uninstall": a.Uninstall, "start": a.Start, "plist": render} {
		if err := do(); err == nil || !strings.Contains(err.Error(), "in the foreground") || !strings.Contains(err.Error(), "service manager") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if err := a.Stop(); err != nil {
		t.Errorf("stop: %v", err)
	}
	if running, err := a.Status(); err != nil || running || !strings.Contains(out.String(), "only on macos") || strings.Contains(out.String(), "log:") {
		t.Errorf("status: %v, %v, %s", running, err, out)
	}
	if exists(filepath.Join(dir, "calls")) {
		t.Error("launchctl was called")
	}
}

func TestInstallRefuses(t *testing.T) {
	for name, spoil := range map[string]func(a *Agent, dir string){
		"no token":         func(_ *Agent, dir string) { _ = os.Remove(filepath.Join(dir, "token")) },
		"no configuration": func(_ *Agent, dir string) { _ = os.Remove(filepath.Join(dir, "config.json")) },
		"go run":           func(a *Agent, _ string) { a.Bin = "/tmp/go-build1/b001/exe/kali" },
	} {
		t.Run(name, func(t *testing.T) {
			a, _, dir := agent(t)
			spoil(a, dir)
			if err := a.Install(); err == nil {
				t.Fatal("installed")
			}
			if exists(a.Plist) || exists(filepath.Join(dir, "calls")) {
				t.Error("something changed")
			}
		})
	}
	t.Run("launchd refuses", func(t *testing.T) {
		a, _, dir := agent(t)
		write(t, filepath.Join(dir, "refuse"), "", 0o600)
		if err := a.Install(); err == nil {
			t.Error("no error")
		}
	})
}

// hold takes the lock of the state file, as a running bridge does.
func hold(t *testing.T, dir, pid string) *os.File {
	t.Helper()
	path := filepath.Join(dir, "state.json.lock")
	write(t, path, pid, 0o600)
	// #nosec G304 -- a file of this test.
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestAnotherBridgeRuns(t *testing.T) {
	a, out, dir := agent(t)
	hold(t, dir, "")
	if err := a.Install(); err == nil || !strings.Contains(err.Error(), "stop it first") {
		t.Errorf("install: %v", err)
	}
	if exists(a.Plist) {
		t.Error("install wrote its file")
	}
	// An older version wrote no process id, so nothing can be guessed.
	if err := a.Stop(); err == nil || !strings.Contains(err.Error(), "ctrl-c") {
		t.Errorf("stop: %v", err)
	}
	if running, err := a.Status(); err != nil || !running || !strings.Contains(out.String(), "older version") {
		t.Errorf("status: %v, %v, %s", running, err, out)
	}
}

func TestLogRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "kali.log")
	l, err := OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	l.max = 100
	for i := range 60 {
		if _, err := l.Write([]byte(strings.Repeat(string(rune('A'+i)), 39) + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1+logOld {
		t.Fatalf("%d files, %v", len(files), err)
	}
	for _, f := range files {
		info, err := f.Info()
		if err != nil || info.Size() > 100 || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", f.Name(), info, err)
		}
	}
	if got := tail(path, 1); got != strings.Repeat(string(rune('A'+59)), 39) {
		t.Errorf("newest line: %q", got)
	}
	// A new start goes on in the same file, with its size.
	if l, err = OpenLog(path); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.size == 0 {
		t.Error("the old size is forgotten")
	}
}

func TestCrashFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crash")
	for range 8 {
		f, err := OpenCrash(path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString("report\n")
		if err = errors.Join(err, f.Close()); err != nil {
			t.Fatal(err)
		}
	}
	files, err := filepath.Glob(path + "*")
	if err != nil || len(files) != 1+logOld {
		t.Errorf("%v, %v", files, err)
	}
}

// launchd takes the agent, but no bridge comes up.
func TestNoBridgeAfterTheStart(t *testing.T) {
	a, out, dir := agent(t)
	a.StartWait = 50 * time.Millisecond
	write(t, filepath.Join(dir, "crash"), "", 0o600)
	for _, do := range []func() error{a.Install, a.Start} {
		if err := do(); err == nil || !strings.Contains(err.Error(), "no bridge runs, see `kali status`") {
			t.Errorf("got %v", err)
		}
	}
	if strings.Contains(out.String(), "started") {
		t.Errorf("printed %s", out)
	}
}

// A wrong edit while the bridge runs must not take away stop and status.
func TestBrokenConfiguration(t *testing.T) {
	for name, c := range map[string]struct {
		spoil func(string) string
		known bool // the state file
	}{
		"wrong value": {func(s string) string { return strings.Replace(s, `"channel_id":9`, `"channel_id":0`, 1) }, true},
		"new field":   {func(s string) string { return strings.Replace(s, `{`, `{"new":1,`, 1) }, true},
		"no json":     {func(s string) string { return s[:len(s)-1] }, false},
	} {
		t.Run(name, func(t *testing.T) {
			a, out, dir := agent(t)
			if err := a.Install(); err != nil {
				t.Fatal(err)
			}
			good, err := os.ReadFile(a.Config)
			if err != nil {
				t.Fatal(err)
			}
			write(t, a.Config, c.spoil(string(good)), 0o600)
			out.Reset()
			running, err := a.Status()
			if err == nil || !strings.Contains(err.Error(), "config") || running != c.known {
				t.Errorf("status: %v, %v", running, err)
			}
			for want, there := range map[string]bool{"bridge: running": c.known, "bridge: not known": !c.known, "automatic start: on": true} {
				if strings.Contains(out.String(), want) != there {
					t.Errorf("%q is %v in %s", want, !there, out)
				}
			}
			if err := a.Start(); err == nil || !strings.Contains(err.Error(), "config") {
				t.Errorf("start: %v", err)
			}
			out.Reset()
			err = a.Stop()
			if exists(filepath.Join(dir, "loaded")) || exists(filepath.Join(dir, "runs")) {
				t.Error("the bridge still runs")
			}
			if c.known && (err != nil || !strings.Contains(out.String(), "stopped\nrepair this before the next start: config")) {
				t.Errorf("stop: %v, %s", err, out)
			}
			if !c.known && (err == nil || !strings.Contains(err.Error(), "can still run")) {
				t.Errorf("stop: %v", err)
			}
		})
	}
}

func TestStatusShowsALogThatCannotBeOpened(t *testing.T) {
	const fault = "cannot be opened for writing"
	for name, c := range map[string]struct {
		prepare func(t *testing.T, a *Agent)
		bad     bool
	}{
		"never started": {func(*testing.T, *Agent) {}, false},
		"good": {func(t *testing.T, a *Agent) {
			l, err := OpenLog(a.Log)
			if err != nil {
				t.Fatal(err)
			}
			_ = l.Close()
		}, false},
		"a folder":        {func(t *testing.T, a *Agent) { mkdir(t, a.Log, 0o700) }, true},
		"no folder there": {func(t *testing.T, a *Agent) { write(t, filepath.Dir(a.Log), "", 0o600) }, true},
		"read only": {func(t *testing.T, a *Agent) {
			mkdir(t, filepath.Dir(a.Log), 0o700)
			write(t, a.Log, "old line\n", 0o400)
		}, true},
		"folder read only": {func(t *testing.T, a *Agent) { mkdir(t, filepath.Dir(a.Log), 0o500) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			if os.Getuid() == 0 && strings.Contains(name, "read only") {
				t.Skip("root can write everywhere")
			}
			a, out, _ := agent(t)
			c.prepare(t, a)
			before := exists(a.Log)
			if _, err := a.Status(); err != nil || strings.Contains(out.String(), fault) != c.bad {
				t.Errorf("%v, %s", err, out)
			}
			if exists(a.Log) != before {
				t.Error("status made the log")
			}
			// The service agrees.
			if l, err := OpenLog(a.Log); (err != nil) != c.bad {
				t.Errorf("open: %v", err)
			} else if err == nil {
				_ = l.Close()
			}
		})
	}
}

func mkdir(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path, mode); err != nil {
		t.Fatal(err)
	}
}

// No line is lost when the old log cannot move.
func TestLogThatCannotRotate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kali.log")
	// A folder with something in it cannot be replaced by a file.
	mkdir(t, filepath.Join(path+".1", "x"), 0o700)
	mkdir(t, filepath.Join(path+".2", "x"), 0o700)
	write(t, path+".3", "oldest\n", 0o600)
	l, err := OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.max = 100
	want := ""
	for i := range 30 {
		line := strings.Repeat(string(rune('A'+i)), 39) + "\n"
		want += line
		if _, err := l.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	// #nosec G304 -- a file of this test.
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Errorf("%d of %d bytes, %v", len(got), len(want), err)
	}
	// It rotates again when it can.
	if err := os.RemoveAll(path + ".2"); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := l.Write([]byte(strings.Repeat("z", 39) + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Stat(path + ".1"); err != nil || info.IsDir() {
		t.Errorf("no rotation: %v, %v", info, err)
	}
}

func TestLogClosesItsMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kali.log")
	write(t, path, "old\n", 0o600)
	// #nosec G302 -- the wrong mode is the test.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}
}
