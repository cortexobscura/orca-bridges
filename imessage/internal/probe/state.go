// Package probe pairs one person with a bot on iMessage, answers the messages of
// this person with a numbered text, and counts what arrives. It has no Orca bot.
package probe

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/imessage/internal/gate"
)

const version = 1

// state is state.json. It has no text of a message.
type state struct {
	Version int          `json:"version"`
	Pairing gate.Pairing `json:"pairing"`
	// File is the identity of the database, and High the highest row number that
	// it ever had. Row numbers mean nothing in another database.
	File string `json:"file"`
	High int64  `json:"high"`
	// After is the end of the rows that are all decided. Decided has the guids,
	// also of the rows after that.
	After    int64     `json:"after"`
	Decided  []decided `json:"decided"`
	Messages []message `json:"messages"`
	Answers  []answer  `json:"answers"`
	Refused  []refused `json:"refused"`
	Flips    []flip    `json:"flips"`
	// Stopped is why the bot must not go on, or "".
	Stopped string `json:"stopped"`
}

type decided struct {
	Row  int64  `json:"row"`
	GUID string `json:"guid"`
}

// message is a text of the owner that passed the gate.
type message struct {
	Row      int64     `json:"row"`
	GUID     string    `json:"guid"`
	Sent     time.Time `json:"sent"`    // as the database has it
	Arrived  time.Time `json:"arrived"` // when the program saw the row first
	Verified string    `json:"verified"`
}

// answer is a text of the bot. Its number is its place in the list, from 1.
type answer struct {
	// Above is the highest row number before the send, and Tried is the time of
	// it. Both are saved before the send. With Tried there is never another send.
	Above int64     `json:"above"`
	Tried time.Time `json:"tried"`
	// Fault is why the send surely did not begin.
	Fault string `json:"fault"`
	// Row and the rest come from the own row in the database.
	Row       int64     `json:"row"`
	GUID      string    `json:"guid"`
	Found     time.Time `json:"found"`
	Changed   bool      `json:"changed"` // Messages changed the text
	Sent      time.Time `json:"sent"`
	Delivered time.Time `json:"delivered"`
	Failed    string    `json:"failed"` // the error number of the row
}

type refused struct {
	Sent time.Time `json:"sent"`
	Why  string    `json:"why"`
}

// flip is a row that first looked like a received one, and then like one that
// this account sent.
type flip struct {
	Row   int64         `json:"row"`
	After time.Duration `json:"after"`
}

// maxDecided is more than all messages of a test.
const maxDecided = 10_000

func (s *state) decide(row int64, guid string) {
	s.Decided = append(s.Decided, decided{row, guid})
}

// forget drops the oldest guids when there are too many. The rows above After
// come again in each look, so their guids must stay.
func (s *state) forget() {
	n := len(s.Decided) - maxDecided
	s.Decided = slices.DeleteFunc(s.Decided, func(d decided) bool {
		drop := n > 0 && d.Row <= s.After
		if drop {
			n--
		}
		return drop
	})
}

func statePath(dir string) string { return filepath.Join(dir, "state.json") }

func load(dir string) (s state, err error) {
	b, found, err := statefile.Read(statePath(dir), "state.json")
	if err != nil {
		return s, err
	}
	if !found {
		return s, errors.New("this folder is not paired: run imessage-probe pair")
	}
	if err = strict.Decode(b, &s); err != nil {
		return s, fmt.Errorf("state.json: %w", err)
	}
	if s.Version != version || s.Pairing.Owner == "" || s.Pairing.Bot == "" || s.Pairing.Chat == "" || s.File == "" {
		return s, errors.New("state.json is not from this program, or not complete")
	}
	return s, nil
}

func (s state) save(dir string) error {
	return statefile.Writer{Sync: (*os.File).Sync}.Save(statePath(dir), s)
}

// lockDir takes a folder for one program. Without that, two of them would answer
// each message.
func lockDir(dir string) (free func(), err error) {
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Stat(dir); err != nil {
		return nil, err
	} else if info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("others can look into the folder: run chmod 700 on it")
	}
	// #nosec G304 -- the operator names the folder
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err = statefile.Lock(f, statefile.IsHeld); err != nil {
		_ = f.Close()
		if statefile.IsHeld(err) {
			return nil, errors.New("another imessage-probe works in this folder")
		}
		return nil, err
	}
	return func() { statefile.Release(f) }, nil
}

// The texts of the bot are fixed. The ends show if Messages changes something.
var ends = [...]string{
	" \U0001F44B\U0001F3FD \U0001F469\u200D\U0001F469\u200D\U0001F467 é",
	"",
	` with "straight", 'single' and “curly” quotes`,
	"\nline two\n\nline four",
}

const (
	name  = "imessage-probe"
	front = name + " answer "
)

func textOf(n int) string { return front + strconv.Itoa(n) + ends[n%len(ends)] }

// ownText reports whether the bot wrote a text, also when Messages changed it. All
// but plain letters and digits is ignored, so no accent, emoji or quote matters.
// Each text of the bot has the name of the program. When that was cut away, a part
// of a text that the bot sent is enough. Less than 8 characters are too few to say.
//
// Only fixed texts allow this. A real bridge needs another way.
func ownText(text string, answers []string) bool {
	rest := plain(text)
	if strings.Contains(rest, plain(name)) {
		return true
	}
	return len(rest) >= 8 && slices.ContainsFunc(answers, func(a string) bool { return strings.Contains(plain(a), rest) })
}

func plain(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(text))
}

// numberOf returns the number in a text of the bot, also when Messages changed
// the rest of it, or 0.
func numberOf(text string) int {
	rest, ok := strings.CutPrefix(strings.TrimSpace(text), front)
	if !ok {
		return 0
	}
	digits := rest[:len(rest)-len(strings.TrimLeft(rest, "0123456789"))]
	n, err := strconv.Atoi(digits)
	if err != nil {
		return 0
	}
	return n
}

// Ready reports whether a bot can start in a folder, and why not.
func Ready(dir string) error {
	s, err := load(dir)
	if err == nil && s.Stopped != "" {
		return fmt.Errorf("%w: %s", ErrStopped, s.Stopped)
	}
	return err
}
