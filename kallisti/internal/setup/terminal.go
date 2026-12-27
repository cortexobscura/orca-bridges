package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	nameChars = 60
	pathChars = 1024
	// maxTyped bounds what is kept of the input.
	maxTyped = 64 << 10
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

// input is what the person typed and no question took yet. It is read all the
// time, so that ask can drop all that came before its question.
type input struct {
	mu     sync.Mutex
	typed  []byte
	closed bool
	// more gets a value when there is something new.
	more chan struct{}
}

// readInput starts to read. A read cannot be interrupted, so it has a goroutine
// of its own, which ends with the input or with the program.
func readInput(r io.Reader) *input {
	in := &input{more: make(chan struct{}, 1)}
	go func() {
		b := make([]byte, 4<<10)
		for {
			n, err := r.Read(b)
			in.mu.Lock()
			if len(in.typed)+n <= maxTyped {
				in.typed = append(in.typed, b[:n]...)
			}
			in.closed = err != nil
			in.mu.Unlock()
			select {
			case in.more <- struct{}{}:
			default:
			}
			if err != nil {
				return
			}
		}
	}()
	return in
}

// line takes one whole line. ended is true when none comes any more.
func (in *input) line() (text string, ok, ended bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	line, rest, ok := bytes.Cut(in.typed, []byte("\n"))
	if !ok {
		return "", false, in.closed
	}
	in.typed = bytes.Clone(rest)
	return strings.TrimSpace(string(line)), true, false
}

// drop forgets all that was typed, also a line with no end.
func (in *input) drop() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.typed = nil
}

func (s *Setup) say(format string, args ...any) { _, _ = fmt.Fprintf(s.Out, format+"\n", args...) }

// forget drops what was typed until now: what the terminal still holds, and what
// was read from it.
func (s *Setup) forget(ctx context.Context) error {
	for try := range 2 {
		if s.Flush != nil {
			if err := s.Flush(); err != nil {
				return fmt.Errorf("the terminal keeps old input: %w", err)
			}
		}
		s.in.drop()
		if try == 0 {
			// A read that ended just now needs a moment to hand over its text.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.settle):
			}
		}
	}
	return nil
}

// ask returns one line that was typed after the question. No text of the setup
// repeats it.
func (s *Setup) ask(ctx context.Context, question string) (string, error) {
	if err := s.forget(ctx); err != nil {
		return "", err
	}
	_, _ = fmt.Fprintf(s.Out, "%s: ", question)
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		line, ok, ended := s.in.line()
		switch {
		case ok:
			return line, nil
		case ended:
			return "", errClosed
		}
		select {
		case <-ctx.Done():
		case <-s.in.more:
		}
	}
}

// confirm returns errNo for each answer but the whole word.
func (s *Setup) confirm(ctx context.Context, question, word string) error {
	answer, err := s.ask(ctx, fmt.Sprintf(`%s write "%s" or "no"`, question, word))
	if err == nil && !strings.EqualFold(answer, word) {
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

// pause waits for the next look at the channel, and says that nothing typed here
// counts.
func (s *Setup) pause(ctx context.Context) error {
	t := time.NewTimer(s.poll)
	defer t.Stop()
	for {
		_, ok, ended := s.in.line()
		switch {
		case ok:
			s.say("the code belongs in the channel, and not here.")
			continue
		case ended:
			return errClosed
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		case <-s.in.more:
		}
	}
}

// unseen reports whether a character shows nothing, or only an empty place.
func unseen(r rune) bool {
	return !unicode.IsPrint(r) || r == '\u2800' ||
		unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// clean makes one line of a text that is not from the setup itself. A character
// that controls a terminal, or that nobody sees, is shown by its number.
func clean(text string, limit int) string {
	var out strings.Builder
	for _, r := range strings.ToValidUTF8(text, "\uFFFD") {
		switch {
		case r == ' ' || !unseen(r):
			out.WriteRune(r)
		default:
			fmt.Fprintf(&out, "<U+%04X>", r)
		}
	}
	text = out.String()
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit-1]) + "…"
	}
	return text
}

// quote marks where a name starts and ends. No other quotation mark is left in
// it, so that a name cannot look as if it ended earlier.
func quote(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Quotation_Mark, r) {
			return '\''
		}
		return r
	}, strings.Join(strings.Fields(clean(name, nameChars)), " "))
	if strings.TrimSpace(name) == "" {
		return "(a name with nothing to see)"
	}
	return `"` + name + `"`
}
