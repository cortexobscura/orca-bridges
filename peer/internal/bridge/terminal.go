package bridge

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
)

// quietTime is how long no line may come before a question. A paste comes line by line.
const quietTime = 300 * time.Millisecond

var errClosed = errors.New("the terminal was closed")

type terminal struct {
	io.ReadWriter
	// flush throws away what was written and not read yet, also a line with no end.
	flush func() error
	lines chan string
	ended chan struct{}
}

// OpenTerminal opens the terminal of the owner, and not stdin and stdout: those can be a
// file or a log, and a link is a secret.
func OpenTerminal() (Terminal, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("this shows secrets and asks you, so it needs a terminal: %w", err)
	}
	return newTerminal(f, func() error { return flushInput(f) }), nil
}

// flushInput is tcflush with TCIFLUSH.
func flushInput(f *os.File) error {
	raw, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var failed syscall.Errno
	if err := raw.Control(func(fd uintptr) { failed = flush(fd) }); err != nil {
		return err
	}
	if failed != 0 {
		return fmt.Errorf("the terminal cannot forget what was written before: %w", failed)
	}
	return nil
}

func newTerminal(rw io.ReadWriter, flush func() error) *terminal {
	t := &terminal{rw, flush, make(chan string), make(chan struct{})}
	go func() {
		defer close(t.lines)
		for r := bufio.NewReader(rw); ; {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			select {
			case t.lines <- strings.TrimSpace(line):
			case <-t.ended:
				return
			}
		}
	}()
	return t
}

func (t *terminal) Show(text string) error {
	_, err := io.WriteString(t, text)
	return err
}

// Ask shows a question and returns the next line. What was written before the question is
// no answer to it, also when it was pasted with an answer to the question before.
func (t *terminal) Ask(ctx context.Context, question string) (string, error) {
	for quiet := false; !quiet; {
		select {
		case _, open := <-t.lines:
			if !open {
				return "", errClosed
			}
		case <-time.After(quietTime):
			quiet = true
		case <-ctx.Done():
			return "", context.Cause(ctx)
		}
	}
	// The program sees only whole lines, so the rest of a paste can still wait here.
	if err := t.flush(); err != nil {
		return "", err
	}
	if err := t.Show(question); err != nil {
		return "", err
	}
	select {
	case line, open := <-t.lines:
		if !open {
			return "", errClosed
		}
		return line, nil
	case <-ctx.Done():
		return "", context.Cause(ctx)
	}
}
