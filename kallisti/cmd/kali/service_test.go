package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	core "github.com/cortexobscura/orca-bridges/core/service"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/bridge"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/service"
)

// TestMain lets the test binary be the program itself.
func TestMain(m *testing.M) {
	if os.Getenv("KALI_TEST_MAIN") != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type child struct {
	*exec.Cmd
	dir, config, state, log string
	done                    chan error
}

func setup(t *testing.T, server string) child {
	t.Helper()
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	config, err := json.Marshal(map[string]any{
		"server": server, "token_file": in("token"), "username": "kali", "channel_id": 9,
		"allowed_user_ids": []int{7}, "bot_id": "00000000-0000-4000-8000-000000000001", "chat_id": "new",
		"mailbox_workspace": "/a/workspace", "state_file": in("state.json"), "orca_bin": in("orca"),
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"token": "kallisti_pat_not_a_real_token", "orca": "#!/bin/sh\nexit 1\n", "config.json": string(config),
	} {
		// #nosec G306 -- the stand-in for orca must be executable.
		if err := os.WriteFile(in(name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return child{dir: dir, config: in("config.json"), state: in("state.json"), log: in("logs/kali.log")}
}

func (c *child) start(t *testing.T) {
	t.Helper()
	// #nosec G204 -- this test binary.
	c.Cmd = exec.Command(os.Args[0], "service", "-config", c.config, "-log", c.log)
	c.Env = append(os.Environ(), "KALI_TEST_MAIN=1", "ORCA_TEST=1")
	c.done = make(chan error, 1)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { c.done <- c.Wait() }()
	t.Cleanup(func() { _ = c.Process.Kill() })
}

func (c *child) end(t *testing.T) error {
	t.Helper()
	select {
	case err := <-c.done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the process did not end")
		return nil
	}
}

func (c *child) running(t *testing.T) int {
	t.Helper()
	for range 500 {
		if pid, running, err := bridge.Running(c.state); err == nil && running && pid != 0 {
			return pid
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the bridge did not start")
	return 0
}

// manager is an agent that launchd does not know. It never calls launchctl.
func (c *child) manager(out io.Writer) *service.Agent {
	return &service.Agent{Config: c.config, Service: core.Service{
		Label: "test.kali", Log: c.log, File: filepath.Join(c.dir, "no.plist"),
		Control: "/usr/bin/false", Out: out, Patience: 20 * time.Second, Poll: 20 * time.Millisecond,
	}}
}

func TestStopAndStatusOfARealProcess(t *testing.T) {
	c := setup(t, "http://127.0.0.1:9") // Nothing listens there.
	c.start(t)
	pid := c.running(t)
	if pid != c.Process.Pid {
		t.Errorf("the lock names process %d, not %d", pid, c.Process.Pid)
	}
	var out bytes.Buffer
	if running, err := c.manager(&out).Status(); err != nil || !running {
		t.Errorf("status: %v, %v", running, err)
	}
	// A second one ends with an error and leaves the first alone.
	second := c
	second.start(t)
	if err := second.end(t); err == nil {
		t.Error("two bridges ran on one state file")
	}
	if c.running(t) != pid {
		t.Error("the lock changed its owner")
	}
	if err := c.manager(&out).Stop(); err != nil {
		t.Fatal(err)
	}
	if err := c.end(t); err != nil {
		t.Errorf("a clean stop must end with code 0, or launchd starts it again: %v", err)
	}
	if running, err := c.manager(&out).Status(); err != nil || running {
		t.Errorf("status: %v, %v", running, err)
	}
	log, err := os.ReadFile(c.log)
	if err != nil || !strings.Contains(string(log), "bridge stopped") {
		t.Errorf("log: %s, %v", log, err)
	}
}

// The commands that need no launchd find and stop a bridge that a person or
// another service manager started. The configuration names no orca.
func TestStopAndStatusWithoutLaunchd(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("these commands ask the real launchd on macos")
	}
	c := setup(t, "http://127.0.0.1:9")
	c.start(t)
	c.running(t)
	b, err := os.ReadFile(c.config)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err = json.Unmarshal(b, &config); err != nil {
		t.Fatal(err)
	}
	delete(config, "orca_bin")
	if b, err = json.Marshal(config); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(c.config, b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	var out bytes.Buffer
	if err = command("status", []string{"-config", c.config}, &out); err != nil ||
		!strings.Contains(out.String(), "bridge: running, process") || !strings.Contains(out.String(), "only on macos") {
		t.Errorf("status: %v, %s", err, out.String())
	}
	if err = command("stop", []string{"-config", c.config}, &out); err != nil {
		t.Fatal(err)
	}
	if err = c.end(t); err != nil {
		t.Errorf("stop: %v", err)
	}
	if err = command("status", []string{"-config", c.config}, &out); !errors.Is(err, errNotRunning) {
		t.Errorf("status after the stop: %v", err)
	}
	if err = run([]string{"-config", c.config, "-check-config"}); err == nil || !strings.Contains(err.Error(), "orca_bin") {
		t.Errorf("a start with no orca: %v", err)
	}
}

// After a crash the lock is free and the next start works.
func TestStartAfterACrash(t *testing.T) {
	c := setup(t, "http://127.0.0.1:9")
	c.start(t)
	c.running(t)
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := c.end(t); err == nil {
		t.Error("launchd must see a crash as a failure")
	}
	c.start(t)
	if pid := c.running(t); pid != c.Process.Pid {
		t.Errorf("process %d has the lock", pid)
	}
	if err := c.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := c.end(t); err != nil {
		t.Error(err)
	}
}

// launchd must not repeat a start that only the owner can repair. A refused
// token ends it in the same way, but only after some minutes.
func TestUnseenChannelEndsTheService(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"channels":[]}`))
	}))
	defer server.Close()
	c := setup(t, server.URL)
	c.start(t)
	if err := c.end(t); err != nil {
		t.Errorf("got %v", err)
	}
	log, err := os.ReadFile(c.log)
	if err != nil || !strings.Contains(string(log), "until its owner repairs this") {
		t.Errorf("log: %s, %v", log, err)
	}
}

func TestCommandsRefuse(t *testing.T) {
	c := setup(t, "http://127.0.0.1:9")
	for _, args := range [][]string{
		{"restart"}, {"service", "-config", c.config}, {"plist", "-log", "/x"}, {"plist", "now"}, {"plist", "-force"},
	} {
		if err := run(args); err == nil {
			t.Errorf("%v: accepted", args)
		}
	}
	var out bytes.Buffer
	if runtime.GOOS != "darwin" {
		for _, name := range []string{"install", "uninstall", "start", "plist"} {
			if err := command(name, []string{"-config", c.config}, &out); err == nil || !strings.Contains(err.Error(), "in the foreground") {
				t.Errorf("%s: got %v", name, err)
			}
		}
		if out.Len() != 0 {
			t.Errorf("printed %s", out.String())
		}
		return
	}
	if err := command("plist", []string{"-config", c.config}, &out); err != nil || !strings.Contains(out.String(), c.config) {
		t.Errorf("plist: %v, %s", err, out.String())
	}
}
