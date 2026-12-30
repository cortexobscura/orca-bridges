package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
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

func TestOnlyListenAt(t *testing.T) {
	const standard = `server:
    name: ergo.test

    # addresses to listen on
    listeners:
        "127.0.0.1:6667":
        ":6697":
            tls:
                cert: fullchain.pem

    # sets the permissions for Unix listen sockets. on a typical Linux system,
    unix-bind-mode: 0777
`
	got, err := onlyListenAt(standard, "127.0.0.1:1234")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "6697") || strings.Contains(got, "6667") || !strings.Contains(got, `"127.0.0.1:1234":`) ||
		!strings.Contains(got, "name: ergo.test") || !strings.Contains(got, "unix-bind-mode") {
		t.Error(got)
	}
	for _, bad := range []string{"", "server:\n    listeners:\n        \":6697\":\n", standard + standard} {
		if _, err := onlyListenAt(bad, "127.0.0.1:1234"); err == nil {
			t.Errorf("no error for %q", bad)
		}
	}
}

// TestPanicStopsTheServer has a program that would run for a minute.
func TestPanicStopsTheServer(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &server{cmd: cmd}
	l := &lab{ctx: t.Context()}
	err := l.prove(proof{"", func(context.Context, *lab) error {
		l.later(func() { s.stop(syscall.SIGKILL) })
		l.later(func() { panic("in the cleanup") })
		panic("in the proof")
	}})
	if err == nil || !strings.Contains(err.Error(), "in the proof") {
		t.Error(err)
	}
	if s.cmd != nil || cmd.ProcessState == nil {
		t.Error("the server still runs")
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
