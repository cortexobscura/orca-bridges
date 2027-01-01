package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunRefuses(t *testing.T) {
	for name, args := range map[string][]string{
		"no config":       {},
		"extra words":     {"-config", "/nonexistent", "now"},
		"no such file":    {"-config", "/nonexistent"},
		"the example":     {"-config", "../../config.example.json", "-check-config"},
		"no such command": {"setup"},
		"no log":          {"service", "-config", "/nonexistent"},
		"a log":           {"stop", "-log", "/nonexistent", "-config", "/nonexistent"},
	} {
		if err := run(args, io.Discard); err == nil || strings.Contains(err.Error(), "configuration ok") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// The end of the service command is all that launchd sees: it starts the bridge again after
// an error, and not after none. A bridge that stopped for good must not come back.
func TestServiceEnds(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	state, log := filepath.Join(dir, "state.json"), filepath.Join(dir, "logs", "x.log")
	b, err := json.Marshal(map[string]any{
		"account": "kali@chat.test", "password_file": write("password", "fake-password-1\n", 0o600), "owner_accounts": []string{"alice@chat.test"},
		"host": "127.0.0.1", "port": 1, "bot_id": "00000000-0000-4000-8000-000000000001", "mailbox_workspace": dir, "state_file": state, "orca_bin": write("orca", "#!/bin/sh\n", 0o700),
	})
	if err != nil {
		t.Fatal(err)
	}
	config := write("config.json", string(b), 0o600)
	service := func(want string) error {
		t.Helper()
		err := run([]string{"service", "-config", config, "-log", log}, io.Discard)
		if b, _ := os.ReadFile(log); !strings.Contains(string(b), want) || strings.Contains(string(b), "fake-password") { // #nosec G304 -- a file of this test
			t.Errorf("the log is %s", b)
		}
		return err
	}
	if err = run([]string{"-config", config, "-check-config"}, io.Discard); err != nil {
		t.Error(err)
	}
	write("state.json", `{"version":1,"account":"kali@chat.test","halt":{"at":"2024-01-01T12:00:00Z","why":"not-authorized"},"link":{"online":false,"since":"2024-01-01T12:00:00Z"}}`, 0o600)
	if err = service("until its owner repairs this"); err != nil {
		t.Errorf("launchd starts it again: %v", err)
	}
	write("state.json", "{", 0o600)
	if err = service("launchd starts it again"); err == nil {
		t.Error("launchd does not start it again")
	}
}
