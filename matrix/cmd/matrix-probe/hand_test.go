package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix/matrixtest"
)

type screen struct {
	lock sync.Mutex
	text bytes.Buffer
}

func (s *screen) Write(b []byte) (int, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.text.Write(b)
}

func (s *screen) String() string {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.text.String()
}

func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatal("this did not happen:", what)
}

// TestPairAndEcho goes the way of docs/hand-test.md, with the library as the
// client of the owner.
func TestPairAndEcho(t *testing.T) {
	server := matrixtest.NewServer()
	defer server.Close()
	for _, right := range []bool{false, true} {
		owner, bot, password, err := matrixtest.NewOwner(t.Context(), matrixtest.Env{URL: server.URL})
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(t.TempDir(), "bot")
		file := filepath.Join(t.TempDir(), "password")
		if err = os.WriteFile(file, []byte(password+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		in, keyboard := io.Pipe()
		var out screen
		ended := make(chan error, 1)
		go func() {
			ended <- run(t.Context(), []string{"pair", "-homeserver", server.URL, "-bot", bot, "-owner", owner.ID(),
				"-password-file", file, "-dir", dir}, in, &out)
		}()
		until(t, "the bot waits", func() bool { return strings.Contains(out.String(), "waiting for the invite") })
		if err = owner.Invite(t.Context()); err != nil {
			t.Fatal(err)
		}
		until(t, "the bot asks for the key", func() bool { return strings.Contains(out.String(), "paste it here") })
		key := owner.MasterKey()
		if !right {
			key = key[:42]
		}
		if _, err = io.WriteString(keyboard, key+"\n"); err != nil {
			t.Fatal(err)
		}
		err = <-ended
		if !right {
			if err == nil {
				t.Fatal("a short key pairs")
			}
			if alone, err := owner.Alone(t.Context()); err != nil || !alone {
				t.Fatal("the bot stays in the room after a failed pairing", err)
			}
			if err = run(t.Context(), []string{"echo", "-dir", dir}, nil, &out); err == nil {
				t.Fatal("echo runs with no pairing")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), password) {
			t.Fatal("the password is on the screen")
		}
		ctx, stop := context.WithCancel(t.Context())
		go func() { ended <- run(ctx, []string{"echo", "-dir", dir}, nil, &out) }()
		if err = owner.Say(t.Context(), "hello"); err != nil {
			t.Fatal(err)
		}
		until(t, "an answer", func() bool {
			texts, err := owner.Reads(t.Context())
			return err == nil && texts["echo: hello"] == 1
		})
		stop()
		if err = <-ended; err != nil {
			t.Fatal(err)
		}
	}
}

func TestPasswordFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(file, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readPassword(file); err != nil || got != "secret" {
		t.Fatal(got, err)
	}
	if err := os.Chmod(file, 0o644); err != nil { // #nosec G302 -- the test needs an open file
		t.Fatal(err)
	}
	if _, err := readPassword(file); err == nil {
		t.Fatal("a password file that others can read is accepted")
	}
}
