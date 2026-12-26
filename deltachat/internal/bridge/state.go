package bridge

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// state is state.json, the record of the bridge: everything a restart needs. A
// question's text leaves it when the bot has it, and an answer's when the relay
// has it.
type state struct {
	Owner *Owner `json:"owner"` // nil before the first pairing
	// Each message in the chat with an id up to Floor was handled. Above it,
	// Handled has them, so an id that is in neither is new.
	Floor   uint32    `json:"floor,omitempty"`
	Handled []handled `json:"handled,omitempty"`
	// Queue has the messages that wait for the bot, and Outbox the ones for the
	// owner.
	Queue  []message `json:"queue,omitempty"`
	Outbox []item    `json:"outbox,omitempty"`
	// For the status: the last message of the owner, the last one of the bridge
	// that the relay took, and how many it never took.
	LastMessage  time.Time `json:"last_message,omitzero"`
	LastDelivery time.Time `json:"last_delivery,omitzero"`
	GivenUp      int       `json:"given_up,omitempty"`
}

// handled is a message that needs nothing more. After a power cut core can give
// its id to a new message, and then the time is another one. The time is 0 when
// the message could not be read.
type handled struct {
	ID   uint32 `json:"id"`
	Time int64  `json:"timestamp"`
}

// message is one message of the owner that waits for the bot.
type message struct {
	ID   uint32 `json:"id"`
	Text string `json:"text"`
	Sent int64  `json:"sent"` // when the owner wrote it, in unix seconds
	// Got is when the bridge took it.
	Got       time.Time `json:"got"`
	Quote     string    `json:"quote,omitempty"` // the text that it answers
	Forwarded bool      `json:"forwarded,omitempty"`
	// Partial is true when it has more than its text, such as a file.
	Partial bool `json:"partial,omitempty"`
}

// item is one message or reaction for the owner. A message stays until the relay
// has it.
type item struct {
	Key   string    `json:"key"`
	Text  string    `json:"text"`
	Reply uint32    `json:"reply,omitempty"` // the message that it answers
	React bool      `json:"react,omitempty"` // Text is an emoji
	At    time.Time `json:"at"`
	// Tried is saved before core gets the message. Until the ID is known, core
	// can have it: then it is a message of our own with the same text and an id
	// above Above.
	Tried bool   `json:"tried,omitempty"`
	Above uint32 `json:"above,omitempty"`
	ID    uint32 `json:"id,omitempty"`
	// Failed is when core first gave up on it, and Again when the bridge last
	// told core to go on.
	Failed time.Time `json:"failed,omitzero"`
	Again  time.Time `json:"again,omitzero"`
}

// keepHandled is how many handled messages stay above the floor. A power cut
// takes only the last ones of core.
const keepHandled = 100

func (s *state) handle(id uint32, at int64) {
	for i := range s.Handled {
		if s.Handled[i].ID == id {
			s.Handled[i].Time = at
			return
		}
	}
	s.Handled = append(s.Handled, handled{id, at})
}

// raise moves the floor up, but never to pending, the first id that is not
// handled, or past it. A pending of 0 is none.
func (s *state) raise(pending uint32) {
	slices.SortFunc(s.Handled, func(a, b handled) int { return cmp.Compare(a.ID, b.ID) })
	for len(s.Handled) > keepHandled && (pending == 0 || s.Handled[0].ID < pending) {
		s.Floor = s.Handled[0].ID
		s.Handled = slices.Delete(s.Handled, 0, 1)
	}
}

// enqueue adds messages for the owner, all as replies to one message, or to none
// when reply is 0.
func (s *state) enqueue(reply uint32, now time.Time, texts ...string) {
	for _, t := range texts {
		s.Outbox = append(s.Outbox, item{Key: rand.Text(), Text: t, Reply: reply, At: now})
	}
}

func (s *state) react(id uint32, now time.Time, emoji string) {
	s.Outbox = append(s.Outbox, item{Key: rand.Text(), Text: emoji, Reply: id, React: true, At: now})
}

func (s *state) item(key string) *item {
	for i := range s.Outbox {
		if s.Outbox[i].Key == key {
			return &s.Outbox[i]
		}
	}
	return nil
}

func (s *state) remove(key string) {
	s.Outbox = slices.DeleteFunc(s.Outbox, func(i item) bool { return i.Key == key })
}

// adopt saves the result of a pairing. Another owner gets nothing of the one
// before. The same one keeps what waits, and the code message is the new floor.
func (s *state) adopt(o Owner) {
	if s.Owner == nil || s.Owner.Contact != o.Contact || s.Owner.Chat != o.Chat || s.Owner.Fingerprints != o.Fingerprints {
		*s = state{}
	}
	s.Owner, s.Floor = &o, o.Floor
	s.Handled = slices.DeleteFunc(s.Handled, func(h handled) bool { return h.ID <= o.Floor })
}

func (f *Folder) statePath() string { return filepath.Join(f.dir, "state.json") }

func (f *Folder) loadState() (state, error) {
	var s state
	b, err := readLimited(f.statePath(), 16<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err == nil {
		err = decodeStrict(b, &s)
	}
	if err == nil && s.Owner != nil && !s.Owner.complete() {
		err = errors.New("the pairing is not complete")
	}
	if err != nil {
		return state{}, fmt.Errorf("state.json: %w", err)
	}
	if s.Owner != nil {
		s.Floor = max(s.Floor, s.Owner.Floor)
	}
	return s, nil
}

// saveState writes a new file and gives it the name of the old one, so that a
// crash leaves one of the two and never a part.
func (f *Folder) saveState(s state) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	// CreateTemp makes the file with mode 0600.
	file, err := os.CreateTemp(f.dir, ".state-*")
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(b)
	if err == nil {
		err = f.sync(file)
	}
	if err = errors.Join(err, file.Close()); err == nil {
		err = os.Rename(file.Name(), f.statePath())
	}
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	d, err := os.Open(f.dir)
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	if err = errors.Join(f.sync(d), d.Close()); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	return nil
}

var errRunning = errors.New("another kali-delta works in this folder now")

// lock keeps a second kali-delta out of the folder, until unlock. The kernel
// ends the lock of a process that dies.
func (f *Folder) lock() (unlock func(), err error) {
	file, err := os.OpenFile(filepath.Join(f.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { // #nosec G115 -- a small number
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = errRunning
		}
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}
