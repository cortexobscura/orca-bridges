package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRun has a home of its own, and makes no request.
func TestRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	dir := filepath.Join(home, ".config", "kali-matrix")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(want string, args ...string) {
		t.Helper()
		var out strings.Builder
		err := run(t.Context(), args, &out)
		if err == nil || !strings.Contains(err.Error()+out.String(), want) {
			t.Errorf("%q: got %v: %s", args, err, out.String())
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: the error repeats what could be a password", args)
		}
	}
	run("usage:")
	run("usage:", "service") // with no log
	run("usage:", "restarts")
	run("usage:", "stop", "now")
	run("usage:", "setup", "hunter2")
	run("usage:", "setup", "-password", "hunter2")
	run("usage:", "pair", "-password-file", "x")
	run("no such file", "status", "-dir", home+"/missing")
	run("config.json", "status") // the default folder has none
	config := `{"homeserver":"http://127.0.0.1:1","bot":"@bot:example.org","owner":"@owner:example.org"}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	run("run kali-matrix setup", "status")
	run("not ready", "status")
	run(`"bot_id" is not set`, "status")
	run(`"bot_id" is not set`, "run")
	run("no such file", "setup", "-password-file", home+"/missing")
}
