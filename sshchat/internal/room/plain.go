package room

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxLine is the most bytes that the server takes in one line.
	MaxLine = 1024
	// maxParts is the most lines of one answer.
	maxParts = 6

	breakMark = " ⏎ "
	cutNote   = " [the answer was longer and is cut here]"
)

// Split makes the lines of one answer. A line break cannot be in a line, so it
// becomes a mark that a reader can see. Each line passes sendable.
func Split(text string) []string {
	var kept []string
	for _, l := range strings.Split(plain(text), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			kept = append(kept, l)
		}
	}
	rest := strings.Join(kept, breakMark)
	var parts []string
	for rest != "" {
		// One byte is for guard.
		limit := MaxLine - 1
		last := len(parts) == maxParts-1
		if last && len(rest) > limit {
			parts = append(parts, guard(strings.TrimSpace(rest[:cut(rest, limit-len(cutNote))])+cutNote))
			break
		}
		n := cut(rest, limit)
		parts = append(parts, guard(strings.TrimSpace(rest[:n])))
		rest = strings.TrimSpace(rest[n:])
	}
	return parts
}

// plain keeps the characters that a line can have, and the ends of lines.
func plain(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\u0085', r == '\u2028', r == '\u2029':
			return '\n'
		case r == '\t':
			return ' '
		case r == utf8.RuneError:
			// It stands for text that is broken, and is no text itself.
			return '?'
		case !allowed(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, "?"))
}

// allowed reports whether a line can have a character. The direction marks are not
// control characters for Go, but they change how the rest of a terminal line looks.
func allowed(r rune) bool {
	return !unicode.IsControl(r) && !unicode.Is(unicode.Bidi_Control, r) &&
		r != utf8.RuneError && r != '\u2028' && r != '\u2029'
}

// cut returns where to end a line of at most limit bytes: after a word when it can,
// and never inside a character.
func cut(s string, limit int) int {
	if len(s) <= limit {
		return len(s)
	}
	n := limit
	for !utf8.RuneStart(s[n]) {
		n--
	}
	if at := strings.LastIndexByte(s[:n], ' '); at > n/2 {
		return at
	}
	return n
}

// guard keeps a text from being a command of the server, which is each line that
// starts with "/". So a line starts with a letter or a digit, or with a space. The
// server never drops one of these, so nothing behind them can become the start.
func guard(s string) string {
	if starts(s) {
		return s
	}
	return " " + s
}

func starts(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return r == ' ' || r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

// sendable is the last look before a text goes to the server.
func sendable(s string) bool {
	return len(s) <= MaxLine && utf8.ValidString(s) && strings.TrimSpace(s) != "" && starts(s) &&
		!strings.ContainsFunc(s, func(r rune) bool { return !allowed(r) })
}
