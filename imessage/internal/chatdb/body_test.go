package chatdb

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

// body is an attributedBody as Foundation writes it, with the short end that a
// text without attributes has.
func body(form int, text string) []byte {
	b := bytes.Clone(starts[form])
	switch n := len(text); {
	case n < 128:
		b = append(b, byte(n))
	case n < 1<<15:
		b = binary.LittleEndian.AppendUint16(append(b, int16s), uint16(n))
	default:
		b = binary.LittleEndian.AppendUint32(append(b, int32s), uint32(n))
	}
	return append(append(b, text...), endThing, 0x84, 2, 'i', 'I', 1, 0, endThing)
}

var bodies = []string{
	"hello", `"straight" and 'single'`, "“curly” ‘quotes’", "one\ntwo\r\n\nfour", "👋🏽 👩‍👩‍👧 é", "+", "a|b&c",
	strings.Repeat("y", 127), strings.Repeat("y", 128), strings.Repeat("é", 200), strings.Repeat("y", 40000), strings.Repeat("y", 70000),
}

func TestDecodeBody(t *testing.T) {
	for form := range starts {
		for _, text := range bodies {
			if !utf8.ValidString(text) {
				text = strings.ToValidUTF8(text, "?")
			}
			if got, ok := decodeBody(body(form, text)); !ok || got != text {
				t.Errorf("form %d: got %.40q, %v, want %.40q", form, got, ok, text)
			}
		}
	}
}

func TestDecodeBodyRefuses(t *testing.T) {
	good := body(0, "run this")
	cases := map[string][]byte{
		"nothing":                 nil,
		"no text":                 body(0, ""),
		"only space":              body(0, " \n"),
		"a file":                  body(1, "\uFFFClook"),
		"a zero":                  body(0, "a\x00b"),
		"no utf-8":                body(0, "a\xff"),
		"something before":        append([]byte("x"), good...),
		"cut in the start":        good[:20],
		"cut after the start":     good[:len(starts[0])],
		"cut in the text":         good[:len(starts[0])+4],
		"cut after the text":      good[:len(starts[0])+9],
		"no end after the text":   bytes.Replace(good, []byte("this\x86"), []byte("this\x84"), 1),
		"a negative size":         append(bytes.Clone(starts[0]), 0xff, 'a', endThing),
		"a cut size":              append(bytes.Clone(starts[0]), int32s, 1, 0),
		"a negative long size":    append(bytes.Clone(starts[0]), int32s, 0xff, 0xff, 0xff, 0xff, endThing),
		"a huge size":             append(bytes.Clone(starts[0]), int32s, 0xff, 0xff, 0xff, 0x7f, endThing),
		"a text that is too long": body(0, strings.Repeat("y", maxBody+1)),
		"another class":           bytes.Replace(good, []byte("NSString"), []byte("NSNumber"), 1),
	}
	for name, b := range cases {
		if got, ok := decodeBody(b); ok || got != "" {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

func FuzzDecodeBody(f *testing.F) {
	for _, text := range bodies[:8] {
		f.Add(body(0, text))
		f.Add(body(1, text))
	}
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		text, ok := decodeBody(b)
		if !ok {
			if text != "" {
				t.Fatal("a part of a refused text")
			}
			return
		}
		if !utf8.ValidString(text) || strings.TrimSpace(text) == "" || !bytes.Contains(b, []byte(text)) {
			t.Fatalf("got %q", text)
		}
		// The same text goes the way back.
		if again, ok := decodeBody(body(0, text)); !ok || again != text {
			t.Fatalf("got %q, want %q", again, text)
		}
	})
}

// TestDecodeApple lets Foundation itself write the bodies. No app is started.
func TestDecodeApple(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macos has the archiver")
	}
	const script = `use framework "Foundation"
use scripting additions
on run argv
	set out to ""
	repeat with t in argv
		repeat with c in {current application's NSAttributedString, current application's NSMutableAttributedString}
			set s to (c's alloc()'s initWithString:(t as text))
			set d to (current application's NSArchiver's archivedDataWithRootObject:s)
			set out to out & ((d's base64EncodedStringWithOptions:0) as text) & linefeed
		end repeat
	end repeat
	return out
end run`
	out, err := exec.Command("/usr/bin/osascript", append([]string{"-e", script}, bodies...)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(out))
	if len(lines) != 2*len(bodies) {
		t.Fatalf("got %d bodies", len(lines))
	}
	for i, line := range lines {
		b, err := base64.StdEncoding.DecodeString(line)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := decodeBody(b); !ok || got != bodies[i/2] {
			t.Errorf("got %.60q, %v, want %.60q", got, ok, bodies[i/2])
		}
	}
}
