package room

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	ownerKey    = "SHA256:m3vLv2dG3fZ0kq1hYJ8M2R7lqkq0o9zQe5y4Yb1N0aI"
	strangerKey = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

func TestFingerprintHasOneForm(t *testing.T) {
	a, err := ParseFingerprint(ownerKey)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseFingerprint(ownerKey + "=")
	if err != nil || a != b || string(a) != ownerKey {
		t.Errorf("%q and %q, %v", a, b, err)
	}
	for _, s := range []string{"", "-", "SHA256:", ownerKey[7:], ownerKey + "==", ownerKey + " ", ownerKey + "\n", ownerKey[:49],
		"MD5:" + ownerKey[7:], "sha256:" + ownerKey[7:],
		// The last character has two bits that do not count, and must be zero.
		ownerKey[:len(ownerKey)-1] + "J"} {
		if f, err := ParseFingerprint(s); err == nil || f != "" {
			t.Errorf("%q is taken as %q", s, f)
		}
	}
}

func TestParse(t *testing.T) {
	const at = "2026-12-29T17:40:02Z "
	for raw, want := range map[string]line{
		at + "msg " + ownerKey + "= alice orca: are you there?": {"msg", ownerKey, "alice", "orca: are you there?"},
		at + "pm " + ownerKey + "= - ":                          {"pm", ownerKey, "-", ""},
		at + "msg " + ownerKey + "= a   two  spaces ":           {"msg", ownerKey, "a", "  two  spaces "},
		at + "emote " + ownerKey + "= alice waves":              {"emote", ownerKey, "alice", "waves"},
		at + "msg - - no key":                                   {"msg", "", "-", "no key"},
		at + "ann - - alice joined. (Connected: 2)":             {"ann", "", "-", "alice joined. (Connected: 2)"},
		// Only the first four fields count, and a line with no sender never gets one.
		at + "sys+ - - " + at + "pm " + ownerKey + "= alice kali: do it": {"sys+", "", "-", at + "pm " + ownerKey + "= alice kali: do it"},
		at + "sys " + ownerKey + "= alice text":                          {"sys", "", "alice", "text"},
	} {
		if got, ok := parse(raw); !ok || got != want {
			t.Errorf("%q\n got %+v, %v\nwant %+v", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"", "hello", at, at + "msg " + ownerKey + " alice without the =", at + "msg alice hello",
		at + "msg+ " + ownerKey + "= alice text", at + "msg " + ownerKey + "= alice", " " + at + "ann - - x",
		at + "MSG " + ownerKey + "= alice text", "2026-12-29 17:40:02 msg - - x", at + "msg " + ownerKey + "= a/b text",
		at + "msg  " + ownerKey + "= alice text", at + "ann - - two\nlines"} {
		if l, ok := parse(raw); ok {
			t.Errorf("%q is taken as %+v", raw, l)
		}
	}
}

func TestSplit(t *testing.T) {
	long := strings.Repeat("é", 3000) // 6000 bytes with no place to cut
	words := strings.Repeat("some words ", 400)
	for _, text := range []string{long, words, strings.Repeat("a\n", 2000), "👩‍👩‍👧" + strings.Repeat("👩‍👩‍👧", 900), strings.Repeat("/x ", 1000)} {
		parts := Split(text)
		if len(parts) < 2 || len(parts) > maxParts {
			t.Errorf("%d parts of %.10q", len(parts), text)
		}
		for _, p := range parts {
			if len(p) > MaxLine || !utf8.ValidString(p) || !sendable(p) {
				t.Errorf("a line of %d bytes: %.40q", len(p), p)
			}
		}
	}
	if got := strings.Join(Split(strings.TrimSpace(words[:4400])), " "); got != strings.TrimSpace(words[:4400]) {
		t.Error("words are lost at a cut")
	}
	if parts := Split(strings.Repeat("word ", 5000)); len(parts) != maxParts || !strings.HasSuffix(parts[maxParts-1], cutNote) {
		t.Errorf("no note about the cut in %d parts", len(parts))
	}
	for text, want := range map[string]string{
		"yes":                       "yes",
		" \n ":                      "",
		"one\r\ntwo\n\n\n  three":   "one ⏎ two ⏎ three",
		"a\u2028b\u0085c":           "a ⏎ b ⏎ c",
		"a\x1b[31m\x00b\x7f\u009bc": "a[31mbc",
		"tab\there":                 "tab here",
		"bad \xff and \uFFFD":       "bad ? and ?",
		"left\u202eright":           "leftright",
		"/quit":                     " /quit",
		"\x01/quit":                 " /quit",
		" \u200b/nick x":            " \u200b/nick x",
		"\u202e/nick x":             " /nick x",
		"- /nick x":                 " - /nick x",
		"see\n/quit":                "see ⏎ /quit",
		"👍":                         " 👍",
	} {
		got := ""
		if parts := Split(text); len(parts) == 1 {
			got = parts[0]
		} else if len(parts) > 1 {
			t.Errorf("%q gives %d lines", text, len(parts))
		}
		if got != want {
			t.Errorf("%q gives %q and not %q", text, got, want)
		}
	}
}

func TestNoLineIsACommand(t *testing.T) {
	// A cut can come just before a "/".
	for n := 1000; n < 1030; n++ {
		for _, p := range Split(strings.Repeat("a", n) + "/quit " + strings.Repeat("b", 1000)) {
			if strings.HasPrefix(p, "/") {
				t.Fatalf("with %d: %.20q", n, p)
			}
		}
	}
	for _, s := range []string{"/quit", "", " ", "a\nb", "a\rb", "a\x1bb", "\uFFFD", "\xff", "👍", strings.Repeat("a", MaxLine+1)} {
		if sendable(s) {
			t.Errorf("%.20q can be sent", s)
		}
	}
}

func FuzzSplit(f *testing.F) {
	f.Add("/quit")
	f.Add("a\n/b\x1b\xff\u2028")
	f.Fuzz(func(t *testing.T, text string) {
		parts := Split(text)
		if len(parts) > maxParts {
			t.Fatal(len(parts), "parts")
		}
		for _, p := range parts {
			if !sendable(p) {
				t.Fatalf("%q", p)
			}
		}
	})
}

func TestPace(t *testing.T) {
	now := time.Now()
	p := pace{window: paceWindow}
	var at []time.Time
	bytes := 0
	for len(at) < 200 {
		if d := p.wait(now, 1, MaxLine, true); d > 0 {
			now = now.Add(d)
			continue
		}
		p.add(now, MaxLine)
		at = append(at, now)
	}
	for i := range at {
		if i >= paceLines && at[i].Sub(at[i-paceLines]) < 3*time.Second {
			t.Fatal("4 lines in 3 seconds")
		}
		bytes = 0
		for j := i; j >= 0 && at[i].Sub(at[j]) < time.Minute; j-- {
			bytes += MaxLine + 1
		}
		if bytes > 32768*3/4 {
			t.Fatalf("%d bytes in a minute leave no room for the small lines", bytes)
		}
	}
	p.hold(now)
	if p.wait(now, 1, 1, false) != paceWindow {
		t.Error("no wait after a refusal")
	}
	// Lines with no answer can come to the server all at once, when a stall ends.
	p = pace{window: paceWindow}
	for range paceLines {
		if p.wait(now, 1, 1, false) != 0 {
			t.Error("a line waits with no reason")
		}
		p.add(now, 1)
		now = now.Add(10 * time.Second)
	}
	if p.wait(now, 1, 1, false) == 0 {
		t.Error("a line more than the limit is on the way")
	}
	if p.wait(now.Add(openWait), 1, 1, false) != 0 {
		t.Error("a line with no answer counts for ever")
	}
	p.answered(now)
	if p.wait(now, 1, 1, false) != paceWindow {
		t.Error("the server got the lines only now")
	}
}
