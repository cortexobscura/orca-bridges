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
