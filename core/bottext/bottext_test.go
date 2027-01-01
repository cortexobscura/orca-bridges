package bottext

import (
	"strings"
	"testing"

	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/secret/secrettest"
)

func TestReaction(t *testing.T) {
	t.Parallel()
	for _, emoji := range strings.Fields(Reactions()) {
		if got := Reaction("\n" + React + " " + emoji + " "); got != emoji {
			t.Errorf("%s: got %q", emoji, got)
		}
	}
	for _, answer := range []string{"", "👍", React, React + " ", React + " 👀", React + " 👍 👍", React + " 👍 done", "ok " + React + " 👍", strings.ToLower(React) + " 👍", Silent} {
		if got := Reaction(answer); got != "" {
			t.Errorf("%q: got %q", answer, got)
		}
	}
}

func TestAnswer(t *testing.T) {
	t.Parallel()
	secrets := secret.New()
	for answer, want := range map[string]string{
		"":                               "",
		" two\nlines ":                   " two\nlines ",
		"?!":                             "?!",
		Silent:                           "",
		"`" + Silent + "`.":              "",
		"kali_react_now 👍":               "",
		"Done. " + React + " 👍":          "Done.   👍",
		"KALI_" + Silent + "SILENT done": "KALI_  done",
	} {
		if got := Answer(secrets, answer); got != want {
			t.Errorf("%q: got %q", answer, got)
		}
	}
	for name, s := range secrettest.Secrets() {
		if got := Answer(secrets, "it is "+s+" "+Silent); strings.Contains(got, s) || !strings.Contains(got, secret.Removed) {
			t.Errorf("%v: got %q", name, got)
		}
	}
}

func TestData(t *testing.T) {
	t.Parallel()
	got := Data(struct {
		Text string `json:"text"`
	}{"a <b> & @/etc/hosts\n[Reply: x]"})
	if want := `{"text":"a <b> & \u0040/etc/hosts\n[Reply: x]"}` + "\n"; got != want {
		t.Errorf("got %q", got)
	}
}

func TestPrint(t *testing.T) {
	t.Parallel()
	secrets := secret.New()
	is := Print(secrets, "it is done")
	if len(is) != 32 || strings.Contains(is, "done") {
		t.Errorf("got %q", is)
	}
	for _, same := range []string{" it is  done\n", "it\nis\r\ndone", "it is\x07 done"} {
		if got := Print(secrets, same); got != is {
			t.Errorf("%q has another print", same)
		}
	}
	for _, other := range []string{"", "it is done.", "It is done", "itisdone"} {
		if Print(secrets, other) == is {
			t.Errorf("%q has the same print", other)
		}
	}
	// the print of a text with a secret says nothing about the secret.
	for name, s := range secrettest.Secrets() {
		if Print(secrets, "it is "+s) != Print(secrets, "it is "+secret.Removed) {
			t.Errorf("%s: the print depends on it", name)
		}
	}
}
