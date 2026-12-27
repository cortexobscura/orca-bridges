package orca

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	botA = "00000000-0000-4000-8000-000000000001"
	botB = "00000000-0000-4000-8000-000000000002"
)

func TestParseBots(t *testing.T) {
	for name, c := range map[string]struct {
		raw  string
		want []Bot
		ok   bool
	}{
		"none": {`{"ok":true,"result":{"bots":[],"unreachable":[{"name":"x"}]}}`, nil, true},
		"some": {`{"ok":true,"result":{"bots":[{"id":"` + botA + `","name":"a\u001b[2J","paused":true,"server":null},{"id":"` + botB + `","name":"b"}]}}`,
			[]Bot{{botA, "a\x1b[2J", true}, {botB, "b", false}}, true},
		"of a paired server": {`{"ok":true,"result":{"bots":[{"id":"` + botA + `","name":"a","server":{"name":"s","on":"s"}}]}}`, nil, true},
		"no id":              {`{"ok":true,"result":{"bots":[{"id":"--help","name":"a"}]}}`, nil, true},
		"no field":           {`{"ok":true,"result":{}}`, nil, false},
		"no json":            {`orca`, nil, false},
	} {
		got, err := parseBots([]byte(c.raw))
		if (err == nil) != c.ok || !slices.Equal(got, c.want) {
			t.Errorf("%s: got %+v, %v", name, got, err)
		}
	}
}

func TestParseWorkspaces(t *testing.T) {
	got, more, err := parseWorkspaces([]byte(`{"ok":true,"result":{"truncated":true,"worktrees":[
		{"path":"/w/side","displayName":"side","hostId":"local"},
		{"path":"/w/z","displayName":"z","hostId":"local","isMainWorktree":true},
		{"path":"/w/a","displayName":"a","isMainWorktree":true},
		{"path":"/w/far","hostId":"ssh:x","isMainWorktree":true},
		{"path":"/w/bare","hostId":"local","isBare":true},
		{"path":"/w/old","hostId":"local","isArchived":true},
		{"path":"relative","hostId":"local"}]}}`))
	want := []Workspace{{"/w/a", "a", true}, {"/w/z", "z", true}, {"/w/side", "side", false}}
	if err != nil || !more || !slices.Equal(got, want) {
		t.Errorf("got %+v, %v, %v", got, more, err)
	}
	if _, _, err = parseWorkspaces([]byte(`{"ok":true,"result":{}}`)); err == nil {
		t.Error("accepted a result with no worktrees field")
	}
}

func TestListsAskTheProgram(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "orca")
	script := `#!/bin/sh
case "$*" in
"bot list --json") echo '{"ok":true,"result":{"bots":[{"id":"` + botA + `","name":"a"}]}}' ;;
"worktree list --limit 1000 --json") echo '{"ok":false,"error":{"code":"runtime_unavailable","message":"private words"}}'; exit 1 ;;
esac
`
	// #nosec G306 -- the stand-in for orca must be executable.
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c := New(bin)
	if bots, err := c.Bots(context.Background()); err != nil || len(bots) != 1 {
		t.Errorf("bots: %v, %v", bots, err)
	}
	if _, _, err := c.Workspaces(context.Background()); !NotRunning(err) || strings.Contains(err.Error(), "private") {
		t.Errorf("workspaces: %v", err)
	}
	if NotRunning(&Error{Code: "other"}) || NotRunning(nil) {
		t.Error("another error is not an orca that does not run")
	}
}
