package service

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/bridge"
)

// The stand-in for launchctl keeps one service, and starts this test binary as its
// bridge. As in the real one, the service is gone only when its process is. The real
// one is never called.
const launchctl = `#!/bin/sh
cd "${0%/*}" || exit 9
echo "$1" >> calls
case "$1" in
print) test -f on || exit 113; test -f pid && kill -0 "$(cat pid)" 2>/dev/null && echo "	pid = $(cat pid)"; exit 0 ;;
bootstrap) : > on
	KALI_FEDI_TEST_LOCK="$PWD/state.json.lock" "$(cat self)" >/dev/null 2>&1 </dev/null &
	echo $! > pid ;;
bootout) kill "$(cat pid)"; rm on
	while test -f pid && kill -0 "$(cat pid)" 2>/dev/null; do sleep 0.01; done ;;
esac
`

// TestMain lets the test binary be a bridge that has the lock of a state file until
// SIGTERM.
func TestMain(m *testing.M) {
	if path := os.Getenv("KALI_FEDI_TEST_LOCK"); path != "" {
		end := make(chan os.Signal, 1)
		signal.Notify(end, syscall.SIGTERM)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 G703 -- a file of a test
		if err != nil || statefile.Lock(f, statefile.IsHeld) != nil || statefile.Sign(f, strconv.Itoa(os.Getpid())) != nil {
			os.Exit(1)
		}
		select {
		case <-end:
		case <-time.After(time.Minute):
		}
		statefile.Release(f)
		_ = os.Remove(filepath.Join(filepath.Dir(path), "pid")) // #nosec G703 -- a file of a test
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

// newAgent returns an agent whose files are all in a folder of the test.
func newAgent(t *testing.T, out *bytes.Buffer) (*Agent, string) {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "launchctl"), launchctl, 0o700)
	write(t, filepath.Join(dir, "self"), self, 0o600)
	write(t, filepath.Join(dir, "orca"), "#!/bin/sh\n", 0o700)
	write(t, filepath.Join(dir, "token"), "fake-token-1\n", 0o600)
	b, err := json.Marshal(map[string]any{
		"server": "https://one.test", "account": "kali@one.test", "token_file": filepath.Join(dir, "token"), "owner_accounts": []string{"alice@two.test"},
		"bot_id": "00000000-0000-4000-8000-000000000001", "mailbox_workspace": "/w", "state_file": filepath.Join(dir, "state.json"), "orca_bin": filepath.Join(dir, "orca"),
	})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config.json")
	write(t, config, string(b), 0o600)
	a, err := New(config, out)
	if err != nil {
		t.Fatal(err)
	}
	a.Label, a.Bin = "test.kali-fedi", filepath.Join(dir, "kali-fedi")
	a.File, a.Log = filepath.Join(dir, "test.plist"), filepath.Join(dir, "log")
	a.Control, a.Systemd = filepath.Join(dir, "launchctl"), false
	a.Patience, a.StartWait, a.Poll = 20*time.Second, 20*time.Second, 10*time.Millisecond
	t.Cleanup(func() { _ = a.Unload() })
	return a, dir
}

func TestLifeOfTheAgent(t *testing.T) {
	var out bytes.Buffer
	a, _ := newAgent(t, &out)
	status := func(want bool, texts ...string) {
		t.Helper()
		out.Reset()
		running, err := a.Status()
		if err != nil || running != want {
			t.Errorf("running %v, %v", running, err)
		}
		for _, text := range texts {
			if !strings.Contains(out.String(), text) {
				t.Errorf("no %q in\n%s", text, out.String())
			}
		}
	}
	status(false, "bridge: not running", "automatic start: not installed", "questions: 0 waiting")
	if err := a.Start(); err == nil {
		t.Error("it starts with no installation")
	}
	if err := a.Install(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(a.File)
	if err != nil || !strings.Contains(string(b), "<string>"+a.Config+"</string>") || !strings.Contains(string(b), "<string>service</string>") {
		t.Errorf("%v\n%s", err, b)
	}
	status(true, "bridge: running", "automatic start: on")
	if err = a.Stop(); err != nil {
		t.Fatal(err)
	}
	status(false, "automatic start: installed, stopped")
	if err = a.Start(); err != nil {
		t.Fatal(err)
	}
	status(true)
	if err = a.Uninstall(); err != nil {
		t.Fatal(err)
	}
	status(false, "automatic start: not installed")
}

// launchd does not know this bridge, so its process comes from the lock.
func TestStopEndsABridgeOfAPerson(t *testing.T) {
	var out bytes.Buffer
	a, dir := newAgent(t, &out)
	state := filepath.Join(dir, "state.json")
	cmd := exec.Command(os.Args[0]) // #nosec G204 -- this test binary.
	cmd.Env = append(os.Environ(), "KALI_FEDI_TEST_LOCK="+state+".lock")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	err := a.Until(a.StartWait, "the bridge does not run", func() (bool, error) {
		pid, _, err := bridge.Running(state)
		return pid == cmd.Process.Pid, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, running, err := bridge.Running(state); running || err != nil {
		t.Errorf("running %v, %v", running, err)
	}
}

func TestInstallChangesNothingWhenItCannotRun(t *testing.T) {
	for name, spoil := range map[string]func(dir string){
		"an open token": func(dir string) { _ = os.Chmod(filepath.Join(dir, "token"), 0o644) }, // #nosec G302 -- the fault of this test
		"no orca":       func(dir string) { _ = os.Remove(filepath.Join(dir, "orca")) },
		"no config":     func(dir string) { _ = os.Remove(filepath.Join(dir, "config.json")) },
	} {
		var out bytes.Buffer
		a, dir := newAgent(t, &out)
		spoil(dir)
		if err := a.Install(); err == nil {
			t.Errorf("%s: installed", name)
		}
		if _, err := os.Stat(filepath.Join(dir, "calls")); err == nil {
			t.Errorf("%s: launchctl was called", name)
		}
	}
}

// A bridge that stopped because of a wrong answer starts again only after resume.
func TestWrongAnswer(t *testing.T) {
	var out bytes.Buffer
	a, dir := newAgent(t, &out)
	write(t, filepath.Join(dir, "state.json"), `{"version":1,"server":"https://one.test","account":"kali@one.test","halt":{"at":"2024-01-01T12:00:00Z","why":"the word","post":"p7"},"link":{"online":false,"since":"2024-01-01T12:00:00Z"},"inbox":{"mark":""}}`, 0o600)
	for name, try := range map[string]func() error{"install": a.Install, "start": a.Start} {
		if err := try(); err == nil {
			t.Errorf("%s works", name)
		}
	}
	if running, err := a.Status(); running || err != nil || !strings.Contains(out.String(), "ATTENTION") || !strings.Contains(out.String(), "the word") || !strings.Contains(out.String(), `STILL THERE, so delete the post "p7"`) {
		t.Errorf("%v, %v\n%s", running, err, out.String())
	}
	if err := a.Resume(); err != nil {
		t.Fatal(err)
	}
	if err := a.Install(); err != nil {
		t.Error(err)
	}
	out.Reset()
	if _, err := a.Status(); err != nil || strings.Contains(out.String(), "ATTENTION") {
		t.Errorf("%v\n%s", err, out.String())
	}
}

func TestStatusOfTheServer(t *testing.T) {
	for want, r := range map[string]bridge.Report{
		"server: answers since":                           {Known: true, Online: true},
		"no good answer since 2024-01-01 12:00: the word": {Known: true, Fault: "the word", Since: time.Date(2024, 1, 1, 12, 0, 0, 0, time.Local)},
		"server: not asked yet":                           {},
		"warning: the word":                               {Known: true, Online: true, Warnings: []string{"the word"}},
	} {
		var out bytes.Buffer
		a, _ := newAgent(t, &out)
		a.report(r, true)
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %s", want, out.String())
		}
		out.Reset()
		if a.report(r, false); strings.Contains(out.String(), "answers since") {
			t.Errorf("with no bridge it says %s", out.String())
		}
	}
}
