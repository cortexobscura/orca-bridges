// Package message has the two messages that the bridges of two people send each
// other: an order, and the answer to it.
package message

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/core/strict"
)

const (
	maxMessage = 64 << 10 // bytes of a whole message
	maxText    = 8000     // characters of the text of an answer
	maxInput   = 1 << 10  // bytes of the input of an order
	// maxEncoded is what the text of an answer can need in the message, where one
	// emoji has 12 bytes. The rest is for the other fields.
	maxEncoded = maxMessage - 1<<10
)

// The kinds of a message. An answer never starts anything.
const (
	Order  = "order"
	Answer = "answer"
)

// The states of an answer.
const (
	Done      = "done"
	NotOnList = "not_on_list"
	BadInput  = "bad_input"
	TooLarge  = "too_large"
	Limit     = "limit"
	Expired   = "expired"
	Failed    = "failed"
)

var statuses = []string{Done, NotOnList, BadInput, TooLarge, Limit, Expired, Failed}

// Refusal is an error that the peer may read: it has nothing of this computer in
// it.
type Refusal struct{ Status, Text string }

func (r Refusal) Error() string { return r.Status + ": " + r.Text }

// Message is what the program reads. Who sent it is not in it: only the key says
// that.
type Message struct {
	Version int             `json:"orca_peer"`
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Sent    time.Time       `json:"sent"`
	Job     string          `json:"job,omitempty"`
	Input   json.RawMessage `json:"input,omitempty"`
	Re      string          `json:"re,omitempty"` // the order of an answer
	Status  string          `json:"status,omitempty"`
	Text    string          `json:"text,omitempty"`
}

var (
	idForm  = regexp.MustCompile(`^[A-Z2-7]{26}$`)
	jobForm = regexp.MustCompile(`^[A-Za-z0-9-]{1,32}$`)
)

// NewID returns 128 random bits or more.
func NewID() string { return rand.Text() }

// ValidID reports whether a text has the form of an ID. It is safe in the name of a
// file then.
func ValidID(id string) bool { return idForm.MatchString(id) }

// Encode writes a line for people and a line for the program. A network can take
// characters that nobody sees out of a text, so the second line is ASCII only.
func Encode(m Message) (string, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	text := peopleLine(m) + "\n" + ascii(raw)
	if len(text) > maxMessage {
		return "", errors.New("the message is too large")
	}
	return text, nil
}

// peopleLine is all that the people in the group easily read of a message.
func peopleLine(m Message) string {
	if m.Kind == Order {
		return "order " + short(m.ID) + ": " + m.Job
	}
	return "answer to " + short(m.Re) + ": " + m.Status
}

func short(id string) string { return id[:min(8, len(id))] }

func ascii(raw []byte) string {
	var b strings.Builder
	for _, r := range string(raw) {
		switch {
		case r < 0x7f:
			b.WriteRune(r)
		case r > 0xffff:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, high, low)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}

// Decode reads a message of the peer. The line for people must say what the line
// for the program does.
func Decode(text string) (Message, error) {
	var m Message
	if len(text) > maxMessage {
		return m, errors.New("too large")
	}
	people, line, two := strings.Cut(text, "\n")
	if !two || strings.Contains(line, "\n") {
		return m, errors.New("not two lines")
	}
	if err := strict.Decode([]byte(line), &m); err != nil {
		return m, err
	}
	switch {
	case m.Version != 1:
		return m, errors.New("another version")
	case !ValidID(m.ID):
		return m, errors.New("no valid id")
	case m.Sent.IsZero():
		return m, errors.New("no time")
	}
	switch m.Kind {
	case Order:
		if !jobForm.MatchString(m.Job) || m.Input == nil || len(m.Input) > maxInput || m.Re+m.Status+m.Text != "" {
			return m, errors.New("not the fields of an order")
		}
	case Answer:
		if !ValidID(m.Re) || !slices.Contains(statuses, m.Status) || m.Job != "" || m.Input != nil ||
			utf8.RuneCountInString(m.Text) > maxText {
			return m, errors.New("not the fields of an answer")
		}
	default:
		return m, errors.New("another kind")
	}
	if people != peopleLine(m) {
		return m, errors.New("the line for people says something else")
	}
	return m, nil
}

// Cut makes a text fit in an answer, by its characters and by its bytes in the
// message.
func Cut(text string) string {
	const mark = "\n[cut]"
	text = strings.ToValidUTF8(text, "\uFFFD")
	if fits(text, maxText, maxEncoded) == len(text) {
		return text
	}
	return text[:fits(text, maxText-len(mark), maxEncoded-2*len(mark))] + mark
}

// fits returns how many bytes of a text are inside of both limits.
func fits(text string, characters, encoded int) int {
	for i, r := range text {
		raw, _ := json.Marshal(string(r)) // a string has no error
		characters--
		encoded -= len(ascii(raw)) - len(`""`)
		if characters < 0 || encoded < 0 {
			return i
		}
	}
	return len(text)
}
