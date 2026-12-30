package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLive runs all proofs on a real ergo. Nothing downloads one.
func TestLive(t *testing.T) {
	ergo := os.Getenv("IRC_PROBE_ERGO")
	if ergo == "" {
		t.Skip("IRC_PROBE_ERGO has no path of an ergo")
	}
	var out bytes.Buffer
	err := run(t.Context(), []string{"live", "-ergo", ergo}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
}

func TestArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"echo"}, {"live"}, {"live", "-ergo", "x", "more"}, {"live", "-server", "irc.example.org"}} {
		if err := run(t.Context(), args, nil); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Errorf("%q: %v", args, err)
		}
	}
	missing := filepath.Join(t.TempDir(), "ergo")
	if err := run(t.Context(), []string{"live", "-ergo", missing}, nil); err == nil || !strings.Contains(err.Error(), "does not start") {
		t.Error(err)
	}
}

func TestStartOf(t *testing.T) {
	got, err := startOf(":irc.example.org 003 bot :This server was created Tue, 29 Dec 2026 01:02:03 UTC")
	if got != "Tue, 29 Dec 2026 01:02:03 UTC" || err != nil {
		t.Errorf("%q %v", got, err)
	}
	for _, bad := range []string{"", ":irc.example.org 003 bot", ":irc.example.org 003 bot :hello", "PRIVMSG a :This server was created now"} {
		if got, err := startOf(bad); err == nil {
			t.Errorf("%q gives %q", bad, got)
		}
	}
}
