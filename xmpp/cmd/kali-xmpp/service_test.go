package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/bridge"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/service"
)

// TestRealService has the real launchd and the real program. No server answers, as at a
// login with no network yet. The agent has a name that nothing else has, its files are in a
// folder of the test, and at the end nothing of it is left.
func TestRealService(t *testing.T) {
	if os.Getenv("KALI_XMPP_REAL_SERVICE") == "" {
		t.Skip("make service runs this, because it adds an agent to this user for a minute")
	}
	if runtime.GOOS != "darwin" {
		t.Fatal("this needs launchd")
	}
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	program, state := filepath.Join(dir, "kali-xmpp"), filepath.Join(dir, "state.json")
	if b, err := exec.Command("go", "build", "-o", program, ".").CombinedOutput(); err != nil { // #nosec G204 -- a path of this test
		t.Fatalf("%v: %s", err, b)
	}
	b, err := json.Marshal(map[string]any{
		"account": "kali@chat.test", "password_file": write("password", "fake-password-1\n", 0o600), "owner_accounts": []string{"alice@chat.test"},
		"host": "127.0.0.1", "port": 1, "bot_id": "00000000-0000-4000-8000-000000000001", "mailbox_workspace": dir, "state_file": state, "orca_bin": write("orca", "#!/bin/sh\nexit 1\n", 0o700),
	})
	if err != nil {
		t.Fatal(err)
	}
	out := &bytes.Buffer{}
	a, err := service.New(write("config.json", string(b), 0o600), out)
	if err != nil {
		t.Fatal(err)
	}
	a.Label = "kali-xmpp-test-" + strings.ToLower(rand.Text()[:10])
	a.Bin, a.Log, a.File = program, filepath.Join(dir, "logs", "x.log"), filepath.Join(dir, a.Label+".plist")
	t.Cleanup(func() {
		if err := a.Uninstall(); err != nil {
			t.Errorf("remove the agent %s yourself: %v", a.Label, err)
		}
		if on, _ := a.Look(); on || a.Installed() {
			t.Errorf("the agent %s is still there", a.Label)
		}
	})
	do := func(what string, f func() error) {
		t.Helper()
		begin := time.Now()
		if err := f(); err != nil {
			t.Fatalf("%s: %v\n%s", what, err, a.Tail(20))
		}
		t.Logf("%s: %.1fs", what, time.Since(begin).Seconds())
	}
	pid := func() int {
		t.Helper()
		pid, running, err := bridge.Running(state)
		if _, own := a.Look(); err != nil || !running || pid != own {
			t.Fatalf("the bridge is process %d and the agent %d: %v", pid, own, err)
		}
		return pid
	}

	do("install", a.Install)
	first := pid()
	time.Sleep(3 * time.Second)
	if pid() != first {
		t.Error("the bridge ended because no server answers")
	}
	do("stop", a.Stop)
	if on, _ := a.Look(); on || !a.Installed() {
		t.Error("the agent is on after the stop, or gone")
	}
	do("start", a.Start)
	second := pid()

	// launchd starts it again after a crash, and not after a stop for good.
	kill := func(pid int) {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
	}
	kill(second)
	do("the start after a crash", func() error {
		return a.Until(45*time.Second, "it was not started again", func() (bool, error) {
			pid, running, err := bridge.Running(state)
			return running && pid != second, err
		})
	})
	third := pid()
	kill(third)
	write("state.json", `{"version":1,"account":"kali@chat.test","halt":{"at":"2024-01-01T12:00:00Z","why":"not-authorized"},"link":{"online":false,"since":"2024-01-01T12:00:00Z"}}`, 0o600)
	do("the end for good", func() error {
		return a.Until(45*time.Second, "it was not started again", func() (bool, error) {
			return strings.Contains(a.Tail(5), "until its owner repairs this"), nil
		})
	})
	if _, running, err := bridge.Running(state); err != nil || running {
		t.Errorf("a bridge that stopped for good runs: %v", err)
	}
	if err = a.Start(); err == nil || !strings.Contains(err.Error(), "resume") {
		t.Errorf("a start with no resume: %v", err)
	}
	do("resume", a.Resume)
	do("start after the resume", a.Start)
	pid()
	if running, err := a.Status(); err != nil || !running || !strings.Contains(out.String(), "automatic start: on") {
		t.Errorf("status: %v, %v, %s", running, err, out)
	}
	do("uninstall", a.Uninstall)
	if _, running, err := bridge.Running(state); err != nil || running {
		t.Errorf("a bridge runs after the uninstall: %v", err)
	}
	if b, err := os.ReadFile(a.Log); err != nil || strings.Contains(string(b), "fake-password") {
		t.Errorf("the log has the password, or is not there: %v", err)
	}
	if _, err = os.Stat(state); err != nil {
		t.Errorf("uninstall removed data: %v", err)
	}
}
