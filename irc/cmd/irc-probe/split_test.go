package main

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ergochat/irc-go/ircmsg"
)

func whole(messages [][]piece) string {
	var all []string
	for _, m := range messages {
		all = append(all, joinPieces(m))
	}
	return strings.Join(all, "|")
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
	if got := split("ab cdef", small)[0]; len(got) != 2 || got[0].text != "ab " || got[1].text != "cdef" || !got[1].joined {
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
	bare := strings.NewReplacer("\n", "", "|", "")
	for range 3000 {
		var b strings.Builder
		for range random.IntN(120) {
			b.WriteString(parts[random.IntN(len(parts))])
		}
		text, l := b.String(), limits{line: 4 + random.IntN(30), bytes: 40 + random.IntN(100), lines: 1 + random.IntN(10)}
		messages := split(text, l)
		if bare.Replace(whole(messages)) != bare.Replace(text) {
			t.Fatalf("%+v: %q became %q", l, text, whole(messages))
		}
		for _, m := range messages {
			if len(m) == 0 || len(m) > l.lines || len(joinPieces(m)) > l.bytes || m[0].joined || strings.Trim(joinPieces(m), "\n") == "" {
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
