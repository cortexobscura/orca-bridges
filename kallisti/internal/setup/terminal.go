package setup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	nameChars = 60
	pathChars = 1024
)

var (
	errNo     = errors.New("that was no yes, so nothing was written")
	errClosed = errors.New("the terminal gives no more answers, so nothing was written")
	errToken  = errors.New("that is an access token, and not what was asked for. it stays in a file that only you can read. " +
		"if others can see this terminal or its history, remove that token in the settings of the account and make a new one")
)

// holdsToken finds a token where a path or an address belongs, before an error
// can repeat it.
func holdsToken(s string) bool { return strings.Contains(strings.ToLower(s), "kallisti_pat_") }

// readLines passes on what the person types. A read cannot be interrupted, so it
// has a goroutine of its own, which ends with the program at the latest.
func readLines(ctx context.Context, in io.Reader) <-chan string {
	lines := make(chan string)
	go func() {
		defer close(lines)
		for r := bufio.NewScanner(in); r.Scan(); {
			select {
			case lines <- strings.TrimSpace(r.Text()):
			case <-ctx.Done():
				return
			}
		}
	}()
	return lines
}

func (s *Setup) say(format string, args ...any) { _, _ = fmt.Fprintf(s.Out, format+"\n", args...) }

// ask returns one line. No text of the setup repeats it.
func (s *Setup) ask(ctx context.Context, question string) (string, error) {
	_, _ = fmt.Fprintf(s.Out, "%s: ", question)
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case line, ok := <-s.lines:
		if !ok {
			return "", errClosed
		}
		return line, nil
	}
}

// confirm returns errNo for each answer but a whole yes.
func (s *Setup) confirm(ctx context.Context, question string) error {
	answer, err := s.ask(ctx, question+` write "yes" or "no"`)
	if err == nil && !strings.EqualFold(answer, "yes") {
		err = errNo
	}
	return err
}

// choose returns the index of the entry that the person takes. A list with one
// entry is asked about too.
func (s *Setup) choose(ctx context.Context, what string, entries []string) (int, error) {
	s.say("")
	for i, e := range entries {
		s.say("%3d  %s", i+1, e)
	}
	for {
		answer, err := s.ask(ctx, fmt.Sprintf("number of the %s, from 1 to %d", what, len(entries)))
		if err != nil {
			return 0, err
		}
		if n, err := strconv.Atoi(answer); err == nil && n >= 1 && n <= len(entries) {
			return n - 1, nil
		}
		s.say("that is not one of the numbers.")
	}
}

// pause waits for the next look at the channel. It drops what the person types
// in this time, so that no early "yes" answers a question that comes later.
func (s *Setup) pause(ctx context.Context) error {
	t := time.NewTimer(s.poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		case _, ok := <-s.lines:
			if !ok {
				return errClosed
			}
			s.say("the code belongs in the channel, and not here.")
		}
	}
}

// clean makes one line of a text that is not from the setup itself, with no
// character that controls a terminal or that nobody sees.
func clean(text string, limit int) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, "\uFFFD"))
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit-1]) + "…"
	}
	return text
}

// quote marks where a name starts and ends, so that a name cannot look like an
// id that comes after it.
func quote(name string) string {
	return `"` + strings.ReplaceAll(clean(name, nameChars), `"`, "'") + `"`
}
