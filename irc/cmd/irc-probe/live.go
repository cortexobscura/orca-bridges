package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// A proof checks one group of facts. What it measures goes to note.
type proof struct {
	name string
	run  func(ctx context.Context, l *lab) error
}

// A lab is the place of one proof: its servers, its clients and its notes.
type lab struct {
	ctx       context.Context
	ergo, dir string
	notes     []string
	lock      sync.Mutex
	end       []func()
}

func (l *lab) note(format string, args ...any) {
	l.notes = append(l.notes, fmt.Sprintf(format, args...))
}

// later runs f at the end of the proof, the last one first.
func (l *lab) later(f func()) {
	l.lock.Lock()
	defer l.lock.Unlock()
	l.end = append(l.end, f)
}

func (l *lab) close() {
	for i := len(l.end) - 1; i >= 0; i-- {
		_ = safely(func() error { l.end[i](); return nil }) // the others must run too
	}
}

// safely makes an error out of a panic. Without it, the servers would go on after the
// end of the probe. Each goroutine of a proof needs its own.
func safely(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return f()
}

// prove runs one proof, and ends its servers and clients.
func (l *lab) prove(p proof) error {
	defer l.close()
	return safely(func() error { return p.run(l.ctx, l) })
}

func live(ctx context.Context, out io.Writer, ergo, only string) error {
	ergo, err := filepath.Abs(ergo)
	if err != nil {
		return err
	}
	version, err := exec.CommandContext(ctx, ergo, "--version").Output() // #nosec G204 -- the user names the program
	if err != nil {
		return fmt.Errorf("the ergo at this path does not start: %w", err)
	}
	dir, err := os.MkdirTemp("", "irc-probe-")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			_, _ = fmt.Fprintln(out, "remove the folder yourself:", err)
		}
	}()
	_, _ = fmt.Fprintln(out, "the server says:", strings.TrimSpace(string(version)))

	var (
		group         sync.WaitGroup
		lock          sync.Mutex
		number, wrong int
		places        = make(chan bool, 8)
	)
	for i, p := range proofs {
		if !strings.HasPrefix(p.name, only) {
			continue
		}
		places <- true
		group.Go(func() {
			defer func() { <-places }()
			ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			l := &lab{ctx: ctx, ergo: ergo, dir: filepath.Join(dir, fmt.Sprint(i))}
			start := time.Now()
			err := os.Mkdir(l.dir, 0o700)
			if err == nil {
				err = l.prove(p)
			}
			took := time.Since(start)
			lock.Lock()
			defer lock.Unlock()
			number++
			if err != nil {
				wrong++
				_, _ = fmt.Fprintf(out, "FAIL %-58s %v\n", p.name, err)
			} else {
				_, _ = fmt.Fprintf(out, "ok   %-58s %.1fs\n", p.name, took.Seconds())
			}
			for _, n := range l.notes {
				_, _ = fmt.Fprintln(out, "       ", n)
			}
		})
	}
	group.Wait()
	_, _ = fmt.Fprintf(out, "%d proofs, %d failed\n", number, wrong)
	if wrong > 0 || number == 0 {
		return errors.New("not proved")
	}
	return nil
}
