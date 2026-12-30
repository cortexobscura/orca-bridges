package main

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ergochat/irc-go/ircmsg"
)

// whole shows where the messages end. again gives the text that they came from.
func whole(messages []message) string {
	var all []string
	for _, m := range messages {
		all = append(all, joinPieces(m.pieces))
	}
	return strings.Join(all, "|")
}

func again(messages []message) string {
	var all strings.Builder
	for _, m := range messages {
		all.WriteString(m.before + joinPieces(m.pieces))
	}
	return all.String()
}

// TestSplitKeepsTheNewlineAtACut has two texts that differ only in an empty line at
// the place where a message is full.
func TestSplitKeepsTheNewlineAtACut(t *testing.T) {
	l := limits{line: 469, bytes: 4096, lines: 100}
	full := strings.Repeat("a\n", 100)
	for _, one := range []struct{ text, before string }{{full + "b", "\n"}, {full + "\nb", "\n\n"}, {full + strings.Repeat("\n", 250) + "b", strings.Repeat("\n", 251)}} {
		got := split(one.text, l)
		if len(got) != 2 || got[1].before != one.before || len(got[1].pieces) != 1 || again(got) != one.text {
			t.Errorf("%d messages, before the last one is %q", len(got), got[len(got)-1].before)
		}
	}
	// a cut inside of a line is no newline.
	if got := split("abcdefghijklmnop", limits{5, 12, 3}); len(got) != 2 || got[1].before != "" {
		t.Errorf("got %v", got)
	}
}

func TestClean(t *testing.T) {
	if got := clean("\n\r\na\r\n\rb \x00\xff\n\n c\n\r"); got != "a\n\nb \uFFFD\n\n c" {
		t.Errorf("got %q", got)
	}
}

func TestSplit(t *testing.T) {
	small := limits{line: 5, bytes: 12, lines: 3}
	for _, one := range []struct{ text, want string }{
		{"", ""},
		{"\n\n", ""},
		{"abc", "abc"},
		{"a\nb", "a\nb"},
		{"a\r\nb\rc\x00", "a\nb\nc"},
		{"a\n\n\nb", "a\n\n|b"},
		{"\n\na\n\n", "a"},
		{"ab cd ef", "ab cd ef"},
		{"abcdefgh", "abcdefgh"},
		{"abcdefghijklmnop", "abcdefghij|klmnop"},
		{"aaaa\nbbbb\ncccc", "aaaa\nbbbb|cccc"},
		{"ééé", "ééé"},
		{"a\xffb", "a\uFFFDb"},
	} {
		if got := whole(split(one.text, small)); got != one.want {
			t.Errorf("%q: %q, not %q", one.text, got, one.want)
		}
	}
	// a word is not cut when there is a space before it.
	if got := split("ab cdef", small)[0].pieces; len(got) != 2 || got[0].text != "ab " || got[1].text != "cdef" || !got[1].joined {
		t.Errorf("got %v", got)
	}
	// a limit that is too small for one character still ends.
	if got := whole(split("🙂🙂", limits{1, 1, 1})); got != "🙂|🙂" {
		t.Errorf("got %q", got)
	}
}

// TestSplitLosesNothing has texts of all kinds of characters.
func TestSplitLosesNothing(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- a test with the same texts each time
	parts := []string{"a", "word", " ", "\n", "é", "漢", "🙂", "  ", "\n\n", strings.Repeat("x", 40)}
	for range 3000 {
		var b strings.Builder
		for range random.IntN(120) {
			b.WriteString(parts[random.IntN(len(parts))])
		}
		text, l := b.String(), limits{line: 4 + random.IntN(30), bytes: 40 + random.IntN(100), lines: 1 + random.IntN(10)}
		messages := split(text, l)
		if again(messages) != clean(text) {
			t.Fatalf("%+v: %q became %q", l, clean(text), again(messages))
		}
		for _, one := range messages {
			m := one.pieces
			if len(m) == 0 || len(m) > l.lines || len(joinPieces(m)) > l.bytes || m[0].joined || m[0].text == "" || strings.Trim(one.before, "\n") != "" {
				t.Fatalf("%+v: a bad message %v", l, m)
			}
			for _, p := range m {
				if len(p.text) > l.line || !utf8.ValidString(p.text) || p.joined && p.text == "" {
					t.Fatalf("%+v: a bad line %v", l, p)
				}
			}
		}
	}
}

func TestRoom(t *testing.T) {
	const source, target = "bot!~u@example.irc", "alice"
	n := room(source, target)
	for _, one := range []struct {
		size int
		fits bool
	}{{n, true}, {n + 1, false}} {
		m := ircmsg.MakeMessage(nil, source, "PRIVMSG", target, strings.Repeat("x", one.size))
		m.ForceTrailing()
		if _, err := m.LineBytesStrict(false, 512); (err == nil) != one.fits {
			t.Errorf("%d bytes: %v", one.size, err)
		}
	}
}

func TestMessagesOf(t *testing.T) {
	got := messagesOf("alice", []piece{{"a", false}, {"b", true}})
	if len(got) != 2 || got[0].HasTag(concat) || !got[1].HasTag(concat) || got[1].Params[0] != "alice" || got[1].Params[1] != "b" {
		t.Errorf("got %v", got)
	}
}
