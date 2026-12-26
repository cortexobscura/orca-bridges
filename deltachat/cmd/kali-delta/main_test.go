package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".config", "kali-delta")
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
	}
	run("usage:")
	run("usage:", "start")
	run("usage:", "setup", "x")
	run("no such file", "status", "-dir", home+"/missing")
	run("config.json", "status") // the default folder has none

	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"display_name":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run(`"relay" must be`, "setup")
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"relay":"relay.example.org","display_name":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run("run kali-delta setup", "status")
	run("not ready", "status")
	run("run kali-delta pair", "run")
}
