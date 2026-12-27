package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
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
		s := watchScreen(t, person)
		if !echoes(t, program) {
			t.Fatal("the terminal hides from the start, so this proves nothing")
		}
		// typed before the question.
		if _, err := io.WriteString(person, "early\n"); err != nil {
			t.Fatal(err)
		}
		s.sees("early", 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		got := make(chan result, 1)
		go func() {
			text, err := hidden(ctx, program, question)
			got <- result{text, err}
		}()
		s.sees(question, 1)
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
		if strings.Contains(s.shown(), "secret") {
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
