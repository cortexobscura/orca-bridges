package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLiveRemovesTheContainer has a docker whose server never answers.
func TestLiveRemovesTheContainer(t *testing.T) {
	for _, image := range []string{"", tuwunel + ":latest"} {
		dir := t.TempDir()
		calls := filepath.Join(dir, "calls")
		script := "#!/bin/sh\necho \"$@\" >> '" + calls + "'\necho container-one\n"
		if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o700); err != nil { // #nosec G306 -- a program
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+":/usr/bin:/bin")
		args, want, pull := []string{"live"}, pinned, "--pull missing"
		if image != "" {
			args, want, pull = append(args, "-image", image), image, "--pull always"
		}
		// the first question to the server comes after the start. ctrl-c then.
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			defer cancel()
			asked(ctx, calls)
		}()
		err := run(ctx, args, nil, nil)
		cancel()
		if err == nil {
			t.Error("a server that never answers passes")
		}
		b, err := os.ReadFile(calls) // #nosec G304 -- a file of this test
		if err != nil {
			t.Fatal(err)
		}
		first, rest, _ := strings.Cut(string(b), "\n")
		if !strings.HasSuffix(first, " "+want) || !strings.Contains(first, pull) || !strings.Contains(first, "127.0.0.1:") ||
			!strings.Contains(first, "ALLOW_FEDERATION=false") {
			t.Errorf("the start: %s", first)
		}
		if rest != "rm --force --volumes container-one\n" {
			t.Errorf("after the start: %q", rest)
		}
	}
}

// asked waits until someone calls the port that docker was told to publish.
func asked(ctx context.Context, calls string) {
	for ; ctx.Err() == nil; time.Sleep(10 * time.Millisecond) {
		b, _ := os.ReadFile(calls) // #nosec G304 -- a file of this test
		_, rest, _ := strings.Cut(string(b), "--publish ")
		address, _, found := strings.Cut(rest, ":8008")
		if !found {
			continue
		}
		l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
		if err != nil {
			return
		}
		if c, err := l.Accept(); err == nil {
			_ = c.Close()
		}
		_ = l.Close()
		return
	}
}

func TestLiveRefusesAnotherImage(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no docker
	for _, image := range []string{"", "--privileged", "example.org/other:latest", tuwunel + "-other:latest"} {
		if err := run(t.Context(), []string{"live", "-image", image}, nil, nil); err == nil || !strings.Contains(err.Error(), "must be one of") {
			t.Errorf("%q: %v", image, err)
		}
	}
}
