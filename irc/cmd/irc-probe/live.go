package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cortexobscura/orca-bridges/irc/internal/lab"
)

// A proof checks one group of facts. What it measures goes to note.
type proof struct {
	name string
	run  func(ctx context.Context, l *lab.Lab) error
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
			l := lab.New(ctx, ergo, filepath.Join(dir, fmt.Sprint(i)))
			start := time.Now()
			err := os.Mkdir(l.Dir, 0o700)
			if err == nil {
				err = l.Run(func() error { return p.run(ctx, l) })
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
			for _, n := range l.Notes {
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
