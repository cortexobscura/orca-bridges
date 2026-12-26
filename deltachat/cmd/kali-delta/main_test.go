package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
	run("usage:", "service")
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

// The code of the end is all that launchd and systemd see: they start it again
// after an error, and not after 0.
func TestServiceEnds(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "logs", "x.log")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	serve := func(again bool, want string) {
		t.Helper()
		err := run(t.Context(), []string{"service", "-dir", dir, "-log", log}, io.Discard)
		b, readErr := os.ReadFile(log)
		if (err != nil) != again || readErr != nil || !strings.Contains(string(b), want) {
			t.Errorf("want %q, got %v, %v: %s", want, err, readErr, b)
		}
		if err := os.Truncate(log, 0); err != nil {
			t.Error(err)
		}
	}
	serve(true, "config.json") // a repair of the file is enough
	write("config.json", `{"relay":"relay.example.org","display_name":"x","bot_id":"00000000-0000-4000-8000-000000000001",
		"mailbox_workspace":"/a","orca_bin":"/usr/bin/false"}`)
	serve(false, "run kali-delta pair")

	// Another bridge has the folder: the service takes over when it ends.
	write("state.json", `{"owner":{"contact":11,"chat":111,"floor":5,"fingerprints":["BOT","KEY"]}}`)
	write("lock", "run")
	f, err := os.Open(filepath.Join(dir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	serve(true, "is active in this folder now")
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	serve(false, "run kali-delta setup") // it has the lock now, and there is no core
}
