package orca

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mailbox is a cli stand-in with the newest mail first, as orca gives it.
// `check` prints all mails and `inbox` as many as --limit says.
func mailbox(t *testing.T, sizes ...int) (*Client, string) {
	t.Helper()
	dir := t.TempDir()
	for i, size := range sizes {
		row := fmt.Sprintf(`{"id":"msg_%d","body":"%s"}`, i+1, strings.Repeat("x", size))
		if i > 0 {
			row = "," + row
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("row%03d", i+1)), []byte(row), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
cd '` + dir + `' || exit 1
echo "$*" >> calls
limit=100
if [ "$2" = inbox ]; then limit=$6; fi
printf '{"ok":true,"result":{"messages":['
cat $(ls row* | head -n "$limit")
printf ']}}'
`
	bin := filepath.Join(dir, "orca")
	// #nosec G306 -- the stand-in must be executable.
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return &Client{Bin: bin, Env: Env(os.Getenv)}, dir
}

func callsOf(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestLargeMailDoesNotBlockTheMailbox(t *testing.T) {
	const mib = 1<<20 - 1000 // about the most that orca takes in one mail
	c, dir := mailbox(t, 10, mib, mib, mib, mib, mib, 10)
	mail, err := c.All(context.Background(), "term_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(mail) != 3 || mail[0].ID != "msg_1" || len(mail[0].Body) != 10 {
		t.Errorf("got %d mails", len(mail))
	}
	for i, call := range callsOf(t, dir) {
		if i > 0 && !strings.HasPrefix(call, "orchestration inbox --terminal term_1 --limit ") {
			t.Errorf("call %d is %q", i+1, call)
		}
	}
}

func TestMailboxOfNormalSizeIsReadOnce(t *testing.T) {
	c, dir := mailbox(t, 700, 700, 700)
	mail, err := c.All(context.Background(), "term_1")
	if err != nil || len(mail) != 3 || len(callsOf(t, dir)) != 1 {
		t.Errorf("%d mails in %d calls, %v", len(mail), len(callsOf(t, dir)), err)
	}
}

func TestOneMailOverTheLimitEnds(t *testing.T) {
	c, dir := mailbox(t, maxOutput)
	if _, err := c.All(context.Background(), "term_1"); !errors.Is(err, errTooLarge) {
		t.Errorf("got %v", err)
	}
	if n := len(callsOf(t, dir)); n != 7 {
		t.Errorf("%d calls", n)
	}
}
