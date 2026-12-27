package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/core/strict"
)

const (
	maxMessage = 64 << 10
	maxAnswer  = 8000 // characters of the text of an answer
)

// The kinds of a message. An answer never starts anything.
const (
	order  = "order"
	answer = "answer"
)

// The states of an answer.
const (
	done      = "done"
	notOnList = "not_on_list"
	badInput  = "bad_input"
	tooLarge  = "too_large"
	overLimit = "limit"
	expired   = "expired"
	failed    = "failed"
)

var statuses = []string{done, notOnList, badInput, tooLarge, overLimit, expired, failed}

// envelope is what the program reads. Who sent it is not in it: only the key says
// that.
type envelope struct {
	Version int             `json:"orca_peer"`
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Sent    time.Time       `json:"sent"`
	Job     string          `json:"job,omitempty"`
	Input   json.RawMessage `json:"input,omitempty"`
	Re      string          `json:"re,omitempty"`
	Status  string          `json:"status,omitempty"`
	Text    string          `json:"text,omitempty"`
}

var idForm = regexp.MustCompile(`^[A-Z2-7]{26}$`)

func newID() string { return rand.Text() }

// encode writes a line for people and a line for the program. Core takes some
// characters that nobody sees out of a text, so the second line is ASCII only.
func encode(m envelope) (string, error) {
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
func peopleLine(m envelope) string {
	if m.Kind == order {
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

// decode reads a message of the peer. The line for people must say what the line
// for the program does.
func decode(text string) (envelope, error) {
	var m envelope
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
	var err error
	switch {
	case m.Version != 1:
		err = errors.New("another version")
	case !idForm.MatchString(m.ID):
		err = errors.New("no valid id")
	case m.Sent.IsZero():
		err = errors.New("no time")
	case m.Kind == order:
		if m.Job == "" || m.Input == nil || m.Re+m.Status+m.Text != "" {
			err = errors.New("not the fields of an order")
		}
	case m.Kind == answer:
		if !idForm.MatchString(m.Re) || !known(m.Status) || m.Job != "" || m.Input != nil ||
			utf8.RuneCountInString(m.Text) > maxAnswer {
			err = errors.New("not the fields of an answer")
		}
	default:
		err = errors.New("another kind")
	}
	if err == nil && people != peopleLine(m) {
		err = errors.New("the line for people says something else")
	}
	return m, err
}

func known(status string) bool {
	for _, s := range statuses {
		if s == status {
			return true
		}
	}
	return false
}

// cut makes a text fit in an answer.
func cut(text string) string {
	const mark = "\n[cut]"
	if r := []rune(text); len(r) > maxAnswer {
		return string(r[:maxAnswer-len(mark)]) + mark
	}
	return text
}
