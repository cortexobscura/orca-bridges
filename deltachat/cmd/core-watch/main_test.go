package main

import (
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"ok: pairing (7 s)":                                       "ok: pairing (7 s)",
		"see https://i.delta.chat/#ABC&a=x%40y.z now":             "see [link] now",
		"OPENPGP4FPR:ABC#a=b":                                     "[link]",
		"dcaccount:cm.dctui.me":                                   "[link]",
		"to abc123@cm.dctui.me: no":                               "to [address] no",
		"open /var/folders/x1/dc.db: denied":                      "open [path]: denied",
		"key AAAABBBBCCCCDDDDEEEEFFFF0000111122223333":            "key [token]",
		"code ABCD2345.":                                          "code [code].",
		"ask @someone":                                            "ask @\u200bsomeone",
		"fixes #12, a/b#3 and GH-4":                               "fixes #\u200b12, a/b#\u200b3 and GH-\u200b4",
		"```\n::error::x":                                         "'''\n:\u200b:error:\u200b:x",
		"##[error]x":                                              "#\u200b#\u200b[error]x",
		"a\x1b[31mb\u202ec\r\n\tok":                               "a[31mbc\n ok",
		strings.Repeat("a b ", 200):                               strings.Repeat("a b ", 100) + " [cut]",
		"contract_test.go:12: Message.showPadlock is gone":        "contract_test.go:12: Message.showPadlock is gone",
		"text, reply and reaction in both directions/after a try": "text, reply and reaction in both directions/after a try",
	} {
		got := clean(in)
		if got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
		if again := clean(got); strings.Contains(again, "@s") || strings.Contains(again, "::") {
			t.Errorf("the second time: %q", again)
		}
	}
	if got := clean(strings.Repeat("a line\n", 10000)); len(got) > maxText+10 || !strings.HasSuffix(got, "\n[cut]") {
		t.Errorf("a long text has %d bytes", len(got))
	}
}

const testLog = `# Changelog
## [2.75.0] - 2027-02-01
- [**breaking**] too new
## [2.74.0] - 2027-01-01
### API-Changes
- [**breaking**] remove x ([#9](https://github.com/chatmail/core/pull/9)) @someone
- add y
## [2.73.1] - 2026-12-30
- [**breaking**] between
## [2.73.0] - 2026-12-21
- [**breaking**] the pin
`

func TestIssue(t *testing.T) {
	got, err := issue("v2.74.0", "v2.73.0", "red", "x\n```\n@someone\n", testLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "core v2.74.0: red\n\n") || strings.Count(got, "```") != 4 {
		t.Errorf("got %s", got)
	}
	for _, want := range []string{"2.74.0\n", "remove x", "between"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not in %s", want, got)
		}
	}
	for _, not := range []string{"too new", "] the pin", "add y", "@someone", "#9", "https:"} {
		if strings.Contains(got, not) {
			t.Errorf("%q is in %s", not, got)
		}
	}
	// A run by hand can name the pinned version.
	if got, err := issue("v2.73.0", "v2.73.0", "green", "x", testLog); err != nil || !strings.Contains(got, "] the pin") {
		t.Errorf("got %s, %v", got, err)
	}
	for _, args := range [][4]string{
		{"v2.99.0", "v2.73.0", "green", "x"},
		{"v2.74.0", "v2.73.0", "yellow", "x"},
		{"v2.74.0", "v2.73.0", "green", "\n"},
		{"v2.74.0\n", "v2.73.0", "green", "x"},
		{"v2.74.0", "main", "green", "x"},
	} {
		if _, err := issue(args[0], args[1], args[2], args[3], testLog); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}
