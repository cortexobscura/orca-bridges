package orca

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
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

// Ctrl-C must also end what the program started, and not wait for it.
func TestCancelEndsTheChildren(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "orca")
	// #nosec G306 -- the stand-in for orca must be executable.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 60 &\necho $! > '"+bin+".tmp'\nmv '"+bin+".tmp' '"+bin+".pid'\nwait\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := New(bin).Bots(ctx); done <- err }()
	child := 0
	for range 1000 {
		if b, err := os.ReadFile(bin + ".pid"); err == nil { // #nosec G304 -- a path of the test.
			child, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if child < 2 {
		t.Fatal("no child")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("no error")
		}
	case <-time.After(4 * time.Second):
		t.Error("waits for the child")
	}
	for range 500 {
		if errors.Is(syscall.Kill(child, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = syscall.Kill(child, syscall.SIGKILL)
	t.Error("the child lives on")
}

func TestErrorCodeIsPlainText(t *testing.T) {
	_, err := parseBots([]byte(`{"ok":false,"error":{"code":"a_b\u001b[2J\r\n\u202e` + strings.Repeat("x", 500) + `"}}`))
	if got := err.Error(); !strings.HasPrefix(got, "orca refused: a_b[2Jxxx") || len(got) > 120 {
		t.Errorf("got %q", got)
	}
}
