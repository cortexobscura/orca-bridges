// Package room is the bridge's connection to one ssh-chat room, in the bot mode of
// ssh-chat-v2. It decides who wrote a line, which lines are old, and which name the
// bridge has. It is the only package here that knows SSH.
package room

import (
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
)

// The kinds of a line that the bridge looks at.
const (
	kindPublic   = "msg"
	kindPrivate  = "pm"
	kindSystem   = "sys"
	kindAnnounce = "ann"
)

// Fingerprint names a key. It has one form only, the one of ssh-keygen -l, so two
// of them can be compared with ==. The zero value is no key.
type Fingerprint string

const fingerprintStart = "SHA256:"

// ParseFingerprint takes the form of ssh-keygen -l, and the one of the server, which
// has a "=" at the end.
func ParseFingerprint(s string) (Fingerprint, error) {
	code, ok := strings.CutPrefix(s, fingerprintStart)
	code = strings.TrimSuffix(code, "=")
	// Strict: two different texts are never the same key.
	sum, err := base64.RawStdEncoding.Strict().DecodeString(code)
	if !ok || err != nil || len(sum) != 32 || strings.ContainsAny(code, "\r\n") {
		return "", errors.New("a fingerprint is SHA256: and 43 characters, as ssh-keygen -l prints it")
	}
	return Fingerprint(fingerprintStart + code), nil
}

// line is one line of the server.
type line struct {
	kind string
	// from is the key of the sender. It is empty for a line with no sender.
	from Fingerprint
	// name can change hands, so it never says who the sender is.
	name string
	text string
}

// The form is the one of "bot mode" in the README of ssh-chat-v2.
var lineForm = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ (msg|pm|emote|sys\+?|ann\+?|other\+?) (-|SHA256:[A-Za-z0-9+/]{43}=) (-|[A-Za-z0-9_.-]{1,16}) (.*)$`)

// parse reads a line without its end. The time is not kept: it is of another
// computer, and nothing here may depend on it.
func parse(raw string) (line, bool) {
	m := lineForm.FindStringSubmatch(raw)
	if m == nil {
		return line{}, false
	}
	l := line{kind: m[1], name: m[3], text: m[4]}
	switch l.kind {
	case kindPublic, kindPrivate, "emote":
		// A sender with no key stays without one, and is nobody.
		l.from, _ = ParseFingerprint(m[2])
	}
	return l, true
}
