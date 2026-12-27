package bridge

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
)

// serverPing is what the server takes as a mention of the whole channel. It is
// mentionPattern of kallisti 96465e1, server/internal/sidecar/reads.go, for both
// names.
var serverPing = regexp.MustCompile(`(?i)(?:^|[\s\v\p{Z}\x{FEFF}(\[{,:])@(?:everyone|here)(?:$|[^\p{L}\p{N}_@.-]|[@.](?:$|[^\p{L}\p{N}]))`)

// checkParts also looks at the trimmed part, because the server trims a text
// before it looks for mentions.
func checkParts(t *testing.T, parts []string) {
	t.Helper()
	for i, p := range parts {
		if m := serverPing.FindString(strings.TrimSpace(p)); m != "" {
			t.Errorf("part %d of %d calls the channel with %q", i+1, len(parts), m)
		}
		if n := utf8.RuneCountInString(p); n > kallisti.MaxText {
			t.Errorf("part %d has %d characters", i+1, n)
		}
	}
}

func TestNoPartCallsTheChannel(t *testing.T) {
	// Each word is put at each place around a cut, after each kind of text.
	words := []string{
		"@here", "@everyone", "@HERE", "@EveryOne", "@hereby", "@everyones", "@here_x", "@here2", "@hereé",
		"@here界", "@here\u0301", "@here-x", "@here.x", "@here@x", "@here@everyone", "@here@hereby", "@everyone@hereby",
		"@he\x00re", "@here\x00by", "@\u200bhere",
	}
	const reach = 18 // past the last cut inside the longest word
	for _, word := range words {
		for _, before := range []string{" ", "a", "(", "\u00a0"} {
			for back := range reach {
				// The cut between two parts.
				text := strings.Repeat("é", partChars-back) + before + word + " and more"
				checkParts(t, split(text, 6000))
				// The cut at the end, before the note.
				text = strings.Repeat("é", 100-back) + before + word + " and more"
				checkParts(t, split(text, 100))
				// The cut at the end leaves a last part with the word only.
				text = strings.Repeat("é", partChars-1) + before + word + " and more"
				checkParts(t, split(text, partChars+back))
			}
		}
		if t.Failed() {
			t.Fatalf("with the word %q", word)
		}
	}
}

func TestACutBeforeALongerWordLosesNothing(t *testing.T) {
	text := strings.Repeat("a", partChars-6) + " @hereby " + strings.Repeat("b", 50)
	parts := split(text, 6000)
	if len(parts) != 2 || strings.Join(parts, "") != text || !strings.HasPrefix(parts[1], "@hereby ") {
		t.Errorf("got %q", parts)
	}
	parts = split(strings.Repeat("a", 94)+" @hereby and more", 100)
	if len(parts) != 1 || parts[0] != strings.Repeat("a", 94)+" "+cutNote {
		t.Errorf("got %q", parts)
	}
}

func TestMentionsAtEachPlaceStayInTheLimit(t *testing.T) {
	for _, unit := range []string{"@here ", "@everyone\n", "@hereby", "@here", "@everyones "} {
		checkParts(t, split(strings.Repeat(unit, 5000), 20000))
	}
}

// docs/design.md gives these numbers for the default limit.
func TestMessagesOfTheLongestAnswer(t *testing.T) {
	limit := defaults().Limits.AnswerChars
	if n := len(split(strings.Repeat("a", 2*limit), limit)); n != 4 {
		t.Errorf("%d messages with no line break", n)
	}
	// A cut goes to the last line break in the second half of a message, so
	// these lines give the shortest messages.
	line := strings.Repeat("a", partChars/2) + "\n"
	if n := len(split(strings.Repeat(line, 20), limit)); n != 6 {
		t.Errorf("%d messages with the worst line breaks", n)
	}
}
