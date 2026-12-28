package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cortexobscura/orca-bridges/peer/internal/bridge"
	"github.com/cortexobscura/orca-bridges/peer/internal/hint"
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

// TestHints: a shell reads the command in a hint as the program, the command and the folder
// that were given.
func TestHints(t *testing.T) {
	const program = "bin of me/orca-peer"
	hint.Program(program)
	t.Cleanup(func() { hint.Program("orca-peer"); hint.Folder("") })
	// The last one looks like an address, which an error does not show.
	for _, name := range []string{"plain", "it's $HOME; my `bot`", "me@bot.example.org"} {
		dir := filepath.Join(t.TempDir(), name)
		look := func(text, before, after, command string) {
			t.Helper()
			_, rest, ok := strings.Cut(text, before)
			if !ok {
				t.Fatalf("no %q in %q", before, text)
			}
			rest, _, _ = strings.Cut(rest, after)
			out, err := exec.Command("sh", "-c", `printf '%s\n' `+rest).Output() // #nosec G204 -- this is the test
			if want := []string{program, command, "-dir", dir}; err != nil || !slices.Equal(strings.Split(strings.TrimSpace(string(out)), "\n"), want) {
				t.Errorf("the shell reads %q, and not %q: %v", out, want, err)
			}
		}
		_, err := call(t, "run", "-dir", dir)
		look(bridge.CleanError(err), "is not there: run ", "\n", "setup")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		out, _ := call(t, "status", "-dir", dir)
		look(out, "not complete. run ", "\n", "setup")
		_, err = call(t, "ask", "-dir", dir, "release-notes", "a/b")
		look(bridge.CleanError(err), "not paired: run ", "\n", "pair")
		out, _ = call(t, "block", "-dir", dir)
		look(out, "the way back is ", "\n", "pair")
		_, err = call(t, "run", "-dir", dir)
		look(bridge.CleanError(err), "to end that, run ", " and look", "pair")
	}
}

// TestHintsAreMade: no text has a command that is written out, because that one has no
// folder. Only the usage may.
func TestHintsAreMade(t *testing.T) {
	form := regexp.MustCompile(`orca-peer (setup|pair|run|status|ask|allow|block)\b`)
	files := 0
	for _, root := range []string{".", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			raw, err := os.ReadFile(path) // #nosec G304 -- the code of this program
			files++
			for _, found := range form.FindAllString(strings.Replace(string(raw), usage, "", 1), -1) {
				t.Errorf("%s: %q does not come from the package hint", path, found)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 10 {
		t.Errorf("only %d files", files)
	}
}

func TestAskInput(t *testing.T) {
	for name, want := range map[string]string{"release-notes": `{"repo":"a\"b"}`, "check-pr": `{"link":"a\"b"}`, "run-command": ""} {
		if got, err := askInput(name, `a"b`); string(got) != want || (err == nil) != (want != "") {
			t.Errorf("%s: %s, %v", name, got, err)
		}
	}
}
