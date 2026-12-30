package split

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

// whole shows where the messages end. again gives the text that they came from.
func whole(messages []Message) string {
	var all []string
	for _, m := range messages {
		all = append(all, Join(m.Pieces))
	}
	return strings.Join(all, "|")
}

func again(messages []Message) string {
	var all strings.Builder
	for _, m := range messages {
		all.WriteString(m.Before + Join(m.Pieces))
	}
	return all.String()
}

// TestSplitKeepsTheNewlineAtACut has two texts that differ only in an empty line at
// the place where a message is full.
func TestSplitKeepsTheNewlineAtACut(t *testing.T) {
	l := Limits{Line: 469, Bytes: 4096, Lines: 100}
	full := strings.Repeat("a\n", 100)
	for _, one := range []struct{ text, before string }{{full + "b", "\n"}, {full + "\nb", "\n\n"}, {full + strings.Repeat("\n", 250) + "b", strings.Repeat("\n", 251)}} {
		got := Text(one.text, l)
		if len(got) != 2 || got[1].Before != one.before || len(got[1].Pieces) != 1 || again(got) != one.text {
			t.Errorf("%d messages, before the last one is %q", len(got), got[len(got)-1].Before)
		}
	}
	// a cut inside of a line is no newline.
	if got := Text("abcdefghijklmnop", Limits{5, 12, 3}); len(got) != 2 || got[1].Before != "" {
		t.Errorf("got %v", got)
	}
}

func TestClean(t *testing.T) {
	if got := Clean("\n\r\na\r\n\rb \x00\xff\n\n c\n\r"); got != "a\n\nb \uFFFD\n\n c" {
		t.Errorf("got %q", got)
	}
}

func TestSplit(t *testing.T) {
	small := Limits{Line: 5, Bytes: 12, Lines: 3}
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
		if got := whole(Text(one.text, small)); got != one.want {
			t.Errorf("%q: %q, not %q", one.text, got, one.want)
		}
	}
	// a word is not cut when there is a space before it.
	if got := Text("ab cdef", small)[0].Pieces; len(got) != 2 || got[0].Text != "ab " || got[1].Text != "cdef" || !got[1].Joined {
		t.Errorf("got %v", got)
	}
	// a limit that is too small for one character still ends.
	if got := whole(Text("🙂🙂", Limits{1, 1, 1})); got != "🙂|🙂" {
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
		text, l := b.String(), Limits{Line: 4 + random.IntN(30), Bytes: 40 + random.IntN(100), Lines: 1 + random.IntN(10)}
		messages := Text(text, l)
		if again(messages) != Clean(text) {
			t.Fatalf("%+v: %q became %q", l, Clean(text), again(messages))
		}
		for _, one := range messages {
			m := one.Pieces
			if len(m) == 0 || len(m) > l.Lines || len(Join(m)) > l.Bytes || m[0].Joined || m[0].Text == "" || strings.Trim(one.Before, "\n") != "" {
				t.Fatalf("%+v: a bad message %v", l, m)
			}
			for _, p := range m {
				if len(p.Text) > l.Line || !utf8.ValidString(p.Text) || p.Joined && p.Text == "" {
					t.Fatalf("%+v: a bad line %v", l, p)
				}
			}
		}
	}
}
