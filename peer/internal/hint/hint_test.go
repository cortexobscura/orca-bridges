package hint

import (
	"errors"
	"strings"
	"testing"
)

func TestCommand(t *testing.T) {
	t.Cleanup(func() { program, folder = "orca-peer", "" })
	err := Error("run %s and then %s", "block", "pair -new")
	if got := err.Error(); got != "run orca-peer block and then orca-peer pair -new" {
		t.Error(got)
	}
	Program("bin/orca-peer")
	Folder("/it's")
	if got, want := err.Error(), `run bin/orca-peer block -dir '/it'\''s' and then bin/orca-peer pair -dir '/it'\''s' -new`; got != want {
		t.Error(got)
	}
	if got, want := Command("allow", "X Y"), `bin/orca-peer allow -dir '/it'\''s' 'X Y'`; got != want {
		t.Error(got)
	}
	if !errors.Is(errors.Join(err), err) || errors.Is(err, Error("run %s and then %s", "block", "pair -new")) {
		t.Error("an error is only itself")
	}
}

// TestClean: the folder of a command stays, and a short one does not hide a part of a secret.
func TestClean(t *testing.T) {
	t.Cleanup(func() { Folder("") })
	change := func(s string) string { return strings.ReplaceAll(s, "a/b", "-") }
	for folder, want := range map[string]string{"": "- - orca-peer run -", "a/b": "- - orca-peer run -dir a/b -", "/": "- - orca-peer run -dir / -"} {
		Folder(folder)
		if got := Clean("a/b a/b "+Command("run")+" a/b", change); got != want {
			t.Errorf("%q: %q", folder, got)
		}
	}
}
