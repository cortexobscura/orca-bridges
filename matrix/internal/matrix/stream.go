package matrix

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
)

// Strangers write a part of some answers, and there is no limit to how much. So an
// answer is read as a stream: each value of it is looked at alone, and only what
// the bridge can use stays in the memory.
const (
	// maxDepth is how deep a value can be. The parsers have a limit for the whole
	// answer, and one event must not reach it.
	maxDepth = 200
	// maxText is how long one text in an answer can be, and maxDigits one number.
	// What is after it is cut off.
	maxText   = 1 << 20
	maxDigits = 1000
	// maxValue is how big one event or one part of a key can be. An event of Matrix
	// has 64 KB, and what a homeserver adds to it is about as much.
	maxValue = 1 << 20
	// maxKept is how much of one answer the bot keeps. Only the homeserver, or
	// somebody with the password of the owner, can get there.
	maxKept = 64 << 20
)

// The errors of an answer. They do not say what is in it, because that can have the
// names of rooms and people.
var (
	ErrAnswer = errors.New("the answer of the homeserver could not be read")
	ErrBig    = errors.New("the answer of the homeserver is too big")
)

// skim passes a JSON text on with no value that is too deep and no text that is too
// long. So whatever reads it needs little memory. It puts null in the place of each
// value that is too deep.
type skim struct {
	from io.Reader
	in   [32 << 10]byte
	out  []byte
	err  error

	depth   int
	inside  bool // of a text
	escaped bool
	hex     int // digits of \u that must come
	length  int // of the text or the number
	cut     bool
	last    byte // that was passed on outside of a text
}

func (s *skim) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for rest := s.out; len(rest) == 0; rest = s.out {
		if s.err != nil {
			return 0, s.err
		}
		var n int
		n, s.err = s.from.Read(s.in[:])
		s.out = make([]byte, 0, n+n/2)
		for in := s.in[:n]; len(in) > 0; {
			if run := s.plain(in); run > 0 {
				in = in[run:]
				continue
			}
			s.next(in[0])
			in = in[1:]
		}
	}
	n := copy(p, s.out)
	s.out = s.out[n:]
	return n, nil
}

// plain passes on what comes next in a text up to a sign that means something, and
// returns how much that was. It is there because it is fast. It looks at a few bytes
// only, so that a text of nothing but such signs is not slow.
func (s *skim) plain(in []byte) int {
	if !s.inside || s.escaped || s.hex > 0 {
		return 0
	}
	in = in[:min(len(in), 512)]
	for _, sign := range []byte{'"', '\\'} {
		if i := bytes.IndexByte(in, sign); i >= 0 {
			in = in[:i]
		}
	}
	fits := min(len(in), max(0, maxText-s.length))
	s.length += len(in) // the next sign sets cut, when this is too much
	if s.depth <= maxDepth {
		s.out = append(s.out, in[:fits]...)
	}
	return len(in)
}

func (s *skim) next(c byte) {
	if s.inside {
		s.text(c)
		return
	}
	pass := s.depth <= maxDepth
	switch c {
	case '"':
		s.inside, s.length, s.cut = true, 0, false
	case '{', '[':
		if s.depth++; s.depth == maxDepth+1 {
			s.out = append(s.out, "null"...)
		}
		pass = s.depth <= maxDepth
	case '}', ']':
		s.depth--
	case ' ', '\t', '\r', '\n':
		if c = ' '; s.last == ' ' {
			return
		}
	case ',', ':':
	default:
		// a number can be cut between two digits.
		digit := func(c byte) bool { return '0' <= c && c <= '9' }
		if s.length++; s.length > maxDigits && digit(c) && digit(s.last) {
			return
		}
		if pass {
			s.out = append(s.out, c)
		}
		s.last = c
		return
	}
	if !s.inside {
		s.length = 0
	}
	if pass {
		s.out = append(s.out, c)
	}
	s.last = c
}

func (s *skim) text(c byte) {
	whole := !s.escaped && s.hex == 0 // c is not in the middle of a sign with \
	switch {
	case s.escaped:
		if s.escaped = false; c == 'u' {
			s.hex = 4
		}
	case s.hex > 0:
		s.hex--
	case c == '"':
		s.inside, s.length = false, 0
	case c == '\\':
		s.escaped = true
	}
	if s.length++; s.length > maxText && whole {
		s.cut = true
	}
	if s.depth <= maxDepth && (!s.cut || !s.inside) {
		s.out = append(s.out, c)
	}
}

// stream reads the values of an answer one after the other. After an error it does
// nothing any more.
type stream struct {
	dec  *jsontext.Decoder
	kept int
	most int // that can be kept
	err  error
}

func newStream(from io.Reader, most int) *stream {
	// of two fields with one name both are seen here. for an event the parser of the
	// library decides, see reads.
	return &stream{most: most, dec: jsontext.NewDecoder(&skim{from: from}, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))}
}

func (s *stream) kind() jsontext.Kind {
	if s.err != nil {
		return 0
	}
	return s.dec.PeekKind()
}

func (s *stream) token() {
	if s.err == nil {
		_, s.err = s.dec.ReadToken()
	}
}

func (s *stream) skip() {
	if s.err == nil {
		s.err = s.dec.SkipValue()
	}
}

// object calls each with the name of each field, and each must read the value. It
// skips anything but an object, and returns false.
func (s *stream) object(each func(name string)) bool {
	if s.kind() != '{' {
		s.skip()
		return false
	}
	s.token()
	for s.err == nil && s.kind() != '}' {
		if name := text(s.value(maxValue)); s.err == nil {
			each(name)
		}
	}
	s.token()
	return s.err == nil
}

// array is the same for the values of an array.
func (s *stream) array(each func()) bool {
	if s.kind() != '[' {
		s.skip()
		return false
	}
	s.token()
	for s.err == nil && s.kind() != ']' {
		each()
	}
	s.token()
	return s.err == nil
}

// value returns the next value as it is, or nil when it is bigger than most.
func (s *stream) value(most int) raw {
	if s.err != nil {
		return nil
	}
	var b []byte
	big, depth := false, s.dec.StackDepth()
	add := func(more ...byte) {
		if big = big || len(b)+len(more) > most; big {
			b = nil
			return
		}
		b = append(b, more...)
	}
	for {
		kind := s.kind()
		if in, n := s.dec.StackIndex(s.dec.StackDepth()); s.dec.StackDepth() > depth && n > 0 && kind != '}' && kind != ']' {
			if in == '{' && n%2 == 1 {
				add(':')
			} else {
				add(',')
			}
		}
		if kind == '{' || kind == '[' || kind == '}' || kind == ']' {
			s.token()
			add(byte(kind))
		} else {
			var one jsontext.Value
			if one, s.err = s.dec.ReadValue(); s.err == nil {
				add(one...)
			}
		}
		if s.err != nil || big && s.dec.StackDepth() == depth {
			return nil
		}
		if s.dec.StackDepth() == depth {
			return b
		}
	}
}

// count notes that so much stays in the memory.
func (s *stream) count(size int) {
	if s.kept += size + 64; s.kept > s.most && s.err == nil {
		s.err = ErrBig
	}
}

// end makes sure that nothing is after the value.
func (s *stream) end() error {
	if s.err != nil {
		return s.err
	}
	if _, err := s.dec.ReadToken(); !errors.Is(err, io.EOF) {
		return ErrAnswer
	}
	return nil
}
