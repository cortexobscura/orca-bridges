package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// tty makes a terminal. The first file is the side of the person.
func tty(t *testing.T) (person, program *os.File) {
	t.Helper()
	person, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	path, err := ttyOf(person)
	if err != nil {
		t.Fatal(err)
	}
	program, err = os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0) // #nosec G304 -- the terminal of the test
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = program.Close(); _ = person.Close() })
	return person, program
}

func echoes(t *testing.T, terminal *os.File) bool {
	t.Helper()
	var now syscall.Termios
	if err := settings(terminal, getSettings, &now); err != nil {
		t.Fatal(err)
	}
	return now.Lflag&syscall.ECHO != 0
}

func TestHidden(t *testing.T) {
	const question = "password: "
	for _, stop := range []bool{false, true} {
		person, program := tty(t)
		var lock sync.Mutex
		var shown strings.Builder
		screen := func() string { lock.Lock(); defer lock.Unlock(); return shown.String() }
		go func() {
			b := make([]byte, 256)
			for {
				n, err := person.Read(b)
				lock.Lock()
				shown.Write(b[:n])
				lock.Unlock()
				if err != nil {
					return
				}
			}
		}()
		until := func(text string) {
			t.Helper()
			for end := time.Now().Add(10 * time.Second); !strings.Contains(screen(), text); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("the screen never had %q: %q", text, screen())
				}
			}
		}
		if !echoes(t, program) {
			t.Fatal("the terminal hides from the start, so this proves nothing")
		}
		// typed before the question.
		if _, err := io.WriteString(person, "early\n"); err != nil {
			t.Fatal(err)
		}
		until("early")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		type result struct {
			text string
			err  error
		}
		got := make(chan result, 1)
		go func() {
			text, err := hidden(ctx, program, question)
			got <- result{text, err}
		}()
		until(question)
		if echoes(t, program) {
			t.Fatal("the terminal shows the password")
		}
		if stop {
			cancel()
		} else if _, err := io.WriteString(person, "secret word\n"); err != nil {
			t.Fatal(err)
		}
		r := <-got
		if stop && !errors.Is(r.err, context.Canceled) || !stop && (r.err != nil || r.text != "secret word") {
			t.Errorf("stopped %v: got %q, %v", stop, r.text, r.err)
		}
		if !echoes(t, program) {
			t.Error("the terminal still hides what is typed")
		}
		if strings.Contains(screen(), "secret") {
			t.Error("the password is on the screen")
		}
	}
	file, err := os.Create(t.TempDir() + "/file")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err = hidden(t.Context(), file, question); err == nil {
		t.Error("a file is taken for a terminal")
	}
}
