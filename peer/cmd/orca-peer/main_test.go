package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func call(t *testing.T, words ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(t.Context(), words, &out, io.Discard)
	return out.String(), err
}

// TestWords: a command that is not exactly right does nothing but show the usage.
func TestWords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	for _, words := range [][]string{
		{}, {"help"}, {"install", "-dir", dir}, {"run", "-dir", dir, "now"}, {"ask", "-dir", dir, "release-notes"},
		{"allow", "-dir", dir}, {"status", "-join", "-dir", dir}, {"block", "-dir", dir, "all"},
	} {
		if _, err := call(t, words...); err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Errorf("%q: %v", words, err)
		}
	}
	for _, words := range [][]string{{"run"}, {"pair"}, {"status"}, {"block"}, {"allow", "X"}, {"ask", "release-notes", "a/b"}} {
		words = append([]string{words[0], "-dir", dir}, words[1:]...)
		if _, err := call(t, words...); err == nil || !strings.Contains(err.Error(), "run orca-peer setup") {
			t.Errorf("%q with no folder: %v", words, err)
		}
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("a command made the folder")
	}
}

// TestFolder: the commands work on the folder that was named, and refuse an open one.
func TestFolder(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { // #nosec G302 -- the test is about this mode
		t.Fatal(err)
	}
	if _, err := call(t, "status", "-dir", dir); err == nil || !strings.Contains(err.Error(), "chmod 700") {
		t.Errorf("an open folder: %v", err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("a file was made in it: %v, %v", left, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- a folder
		t.Fatal(err)
	}
	if out, err := call(t, "status", "-dir", dir); !errors.Is(err, errNotReady) || !strings.Contains(out, "run orca-peer setup") {
		t.Errorf("%v: %s", err, out)
	}
	if out, err := call(t, "block", "-dir", dir); err != nil || !strings.Contains(out, "blocked.") {
		t.Errorf("%v: %s", err, out)
	}
	for _, words := range [][]string{{"run", "-dir", dir}, {"ask", "-dir", dir, "release-notes", "a/b"}} {
		if _, err := call(t, words...); err == nil || !strings.Contains(err.Error(), "the peer is blocked") {
			t.Errorf("%q: %v", words, err)
		}
	}
}

func TestAskInput(t *testing.T) {
	for name, want := range map[string]string{"release-notes": `{"repo":"a\"b"}`, "check-pr": `{"link":"a\"b"}`, "run-command": ""} {
		if got, err := askInput(name, `a"b`); string(got) != want || (err == nil) != (want != "") {
			t.Errorf("%s: %s, %v", name, got, err)
		}
	}
}
