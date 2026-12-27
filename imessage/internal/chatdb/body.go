package chatdb

import (
	"bytes"
	"encoding/binary"
	"strings"
	"unicode/utf8"
)

// maxBody is the longest text in bytes that this package reads.
const maxBody = 256 << 10

// Messages keeps most texts only in attributedBody: an attributed string that
// Apple's NSArchiver wrote. Such an archive names the classes of the string,
// from the class itself up to NSObject, and then has the characters. These are
// the only two starts that Foundation writes for a string with no text before
// it, so everything else is refused, and nothing searches for text in it.
var starts = [][]byte{
	start([]string{"NSAttributedString"}, []string{"NSString"}),
	start([]string{"NSMutableAttributedString", "NSAttributedString"}, []string{"NSMutableString", "NSString"}),
}

const (
	newThing = 0x84 // a new object, class or type follows
	noThing  = 0x85
	endThing = 0x86
	firstRef = 0x92 // a thing that was there before. the next one is 0x93
	int16s   = 0x81 // a number of 2 bytes follows
	int32s   = 0x82
)

func start(outer, inner []string) []byte {
	b := append([]byte{4, 11}, "streamtyped"...)
	b = append(b, int16s, 0xe8, 0x03) // the version of the system, 1000
	b = append(b, newThing, 1, '@')
	class := func(name string, version byte) {
		b = append(b, newThing, newThing, byte(len(name))) // #nosec G115 -- the names are above
		b = append(append(b, name...), version)
	}
	b = append(b, newThing)
	for _, name := range outer {
		class(name, 0)
	}
	class("NSObject", 0)
	b = append(b, noThing, firstRef, newThing)
	for _, name := range inner {
		class(name, 1)
	}
	// The object itself is number 0, then its classes, then NSObject.
	b = append(b, firstRef+byte(len(outer))+1) // #nosec G115 -- one or two
	return append(b, newThing, 1, '+')
}

// decodeBody returns the text of an attributedBody, or false when it has
// another form than the known one.
func decodeBody(b []byte) (string, bool) {
	for _, s := range starts {
		if rest, ok := bytes.CutPrefix(b, s); ok {
			return characters(rest)
		}
	}
	return "", false
}

func characters(b []byte) (string, bool) {
	if len(b) == 0 {
		return "", false
	}
	n, b := int64(int8(b[0])), b[1:] // #nosec G115 -- a signed byte is meant
	switch {
	case byte(n) == int16s && len(b) >= 2: // #nosec G115 -- the byte from above
		n, b = int64(int16(binary.LittleEndian.Uint16(b))), b[2:] // #nosec G115 -- a signed number is meant
	case byte(n) == int32s && len(b) >= 4: // #nosec G115 -- the byte from above
		n, b = int64(int32(binary.LittleEndian.Uint32(b))), b[4:] // #nosec G115 -- a signed number is meant
	}
	if n < 0 || n > maxBody || n >= int64(len(b)) || b[n] != endThing {
		return "", false
	}
	return whole(b[:n])
}

// whole returns a text that has something to read and no damage. U+FFFC is the
// place of a file.
func whole(b []byte) (string, bool) {
	text := string(b)
	if !utf8.ValidString(text) || strings.ContainsAny(text, "\x00\uFFFC") || strings.TrimSpace(text) == "" {
		return "", false
	}
	return text, true
}
