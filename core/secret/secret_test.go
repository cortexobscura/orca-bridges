package secret

import (
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/secret/secrettest"
)

func TestRedact(t *testing.T) {
	f := New()
	for name, token := range secrettest.Secrets() {
		if got := f.Redact("it is " + token + " here"); got != "it is "+Removed+" here" || !f.In(token) {
			t.Errorf("%s: got %q", name, got)
		}
	}
	for _, text := range secrettest.Harmless() {
		if got := f.Redact(text); got != text || f.In(text) {
			t.Errorf("got %q, want %q", got, text)
		}
	}
}

func TestHiddenCharacters(t *testing.T) {
	const token = "kallisti_pat_abcdefgh12345678"
	f := New()
	for _, hidden := range []string{"\x00", "\u200b", "\u2060", "\ufeff", "\u00ad"} {
		if got := f.Redact(Clean(token[:9] + hidden + token[9:])); got != Removed {
			t.Errorf("%q: got %q", hidden, got)
		}
	}
	const family = "a family 👨\u200d👩\u200d👧"
	if got := f.Redact(family); got != family {
		t.Errorf("got %q", got)
	}
}

// The forms of one network are not in the filter of another one.
func TestFormsOfOneNetwork(t *testing.T) {
	with, without := New(`net:\w+`), New()
	if got := with.Redact("a net:word"); got != "a "+Removed || !with.In("net:word") {
		t.Errorf("got %q", got)
	}
	if got := without.Redact("a net:word"); got != "a net:word" || without.In("net:word") {
		t.Errorf("got %q", got)
	}
}

// Many starts with no end must not make the search slow.
func TestSearchIsFast(t *testing.T) {
	f, began := New(), time.Now()
	for _, unit := range []string{"-----BEGIN PRIVATE KEY-----\n", "a://b:", "eyJ2Ijo", "Authorization: ", "aB3/"} {
		f.Redact(strings.Repeat(unit, (1<<17)/len(unit)))
	}
	if d := time.Since(began); d > 20*time.Second {
		t.Errorf("took %s", d)
	}
}
