package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/peer/internal/hint"
	"github.com/cortexobscura/orca-bridges/peer/internal/job"
	"github.com/cortexobscura/orca-bridges/peer/internal/message"
)

const (
	stateFile = "state.json"
	listFile  = "jobs.json"
	yesFile   = "yes"
	orders    = "orders"
	answers   = "answers"
)

// state is state.json: all that must survive a crash. Each part of it has a limit, by a
// number or by the caps and an age. So the file stays far below the 16 MB that can be
// read again.
type state struct {
	Version int    `json:"version"`
	Pairing string `json:"pairing"`           // the id of the pairing that it belongs to
	Stopped string `json:"stopped,omitempty"` // why. only a yes makes it empty again
	Stop    string `json:"stop,omitempty"`    // the id of this stop, which the yes must name

	// Past are the former members of the last look. A new one is a stop.
	Past []string `json:"past,omitempty"`

	// All messages up to From are handled, and those in Handled.
	From    uint64   `json:"from"`
	Handled []uint64 `json:"handled,omitempty"`

	// Seen is the ledger: the orders of the peer that got a job or an answer.
	Seen map[string]time.Time `json:"seen"`
	Jobs []accepted           `json:"jobs,omitempty"`
	// Orders has the own orders.
	Orders map[string]own `json:"orders"`
	Outbox []item         `json:"outbox,omitempty"`

	Day  string         `json:"day"`
	Used map[string]int `json:"used"` // what counts for the caps of this day
}

// accepted is an order of the peer that has no answer yet.
type accepted struct {
	Order message.Message `json:"order"`
	Tries int             `json:"tries"` // how often the job began
}

// own is an order for the peer.
type own struct {
	Job    string          `json:"job"`
	Input  json.RawMessage `json:"input"`
	Sent   time.Time       `json:"sent"`
	Status string          `json:"status"` // of the answer. "" is open
}

// item is a message that the relay does not have yet.
type item struct {
	ID   string    `json:"id"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
	Msg  uint64    `json:"msg"`  // its id in the transport, or 0
	Gone int       `json:"gone"` // how often it was gone from there
}

const (
	// keepHandled is how many handled messages are known one by one. A message that is
	// not ready is given up when so many came after it.
	keepHandled = 1000
	// keepNotes is the same during a stop, when notes are handled before the messages
	// that wait.
	keepNotes = 100_000
)

func (s *state) isNew(id uint64) bool {
	_, handled := slices.BinarySearch(s.Handled, id)
	return id > s.From && !handled
}

func (s *state) handle(id uint64) {
	if !s.isNew(id) {
		return
	}
	at, _ := slices.BinarySearch(s.Handled, id)
	s.Handled = slices.Insert(s.Handled, at, id)
	s.forget(keepNotes, id)
}

// forget leaves the last handled messages, and those over upTo.
func (s *state) forget(keep int, upTo uint64) {
	for len(s.Handled) > keep && s.Handled[0] <= upTo {
		s.From, s.Handled = s.Handled[0], s.Handled[1:]
	}
}

func readState(dir string) (state, error) {
	raw, found, err := statefile.Read(filepath.Join(dir, stateFile), stateFile)
	if err != nil {
		return state{}, err
	}
	if !found {
		return state{}, errNoState
	}
	var s state
	if err := strict.Decode(raw, &s); err != nil {
		return s, fmt.Errorf("%w (%w)", errDamaged, err)
	}
	if s.Version != 1 || s.Seen == nil || s.Orders == nil || s.Used == nil {
		return s, errDamaged
	}
	return s, nil
}

const wayBack = ", so nobody knows which orders were done. run %s and then %s"

var (
	errNoState    = hint.Error(stateFile+" is missing"+wayBack, "block", "pair")
	errDamaged    = hint.Error(stateFile+" is damaged, or from another version. delete this file, and then run %s and then %s", "block", "pair")
	errOtherState = hint.Error(stateFile+" belongs to another pairing"+wayBack, "block", "pair")
)

// stateOf returns the state of a pairing, and of no other one.
func stateOf(dir, pairing string) (state, error) {
	s, err := readState(dir)
	if err == nil && (pairing == "" || s.Pairing != pairing) {
		err = errOtherState
	}
	return s, err
}

func save(path string, v any, sync func(*os.File) error) error {
	return statefile.Writer{Sync: sync}.Save(path, v)
}

// request is a file in the folder orders. Its name is the id of the order, so a crash
// cannot order two times.
type request struct {
	Job   string          `json:"job"`
	Input json.RawMessage `json:"input"`
}

// Place leaves an order for the peer and returns its id. The engine sends it.
func Place(dir, name string, input json.RawMessage) (string, error) {
	return place(dir, name, input, (*os.File).Sync)
}

func place(dir, name string, input json.RawMessage, sync func(*os.File) error) (string, error) {
	if err := job.Check(name, input); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dir, orders), 0o700); err != nil {
		return "", err
	}
	id := message.NewID()
	return id, save(filepath.Join(dir, orders, id+".json"), request{name, input}, sync)
}

// Stopped returns why the engine is stopped, and the id of this stop. Both are empty
// when it is not.
func Stopped(dir string) (why, stop string, err error) {
	s, err := readState(dir)
	return s.Stopped, s.Stop, err
}

// Yes is the word of the owner for one stop. stop is the id that the owner saw, so a
// change after that is not in it.
func Yes(dir, stop string) error {
	_, now, err := Stopped(dir)
	if err != nil {
		return err
	}
	if now == "" || stop != now {
		return errors.New("this is not the stop of now")
	}
	return save(filepath.Join(dir, yesFile), stop, (*os.File).Sync)
}

// Begin makes the folder ready for a pairing that the owner has just confirmed. from is
// the last message before it, and past are the former members of now. What waits from
// before goes away: orders, jobs, answers and a stop. The ledger and the caps stay, so
// that nothing runs a second time.
//
// Only this makes a state that is missing. pairing is the id of the pairing from now on.
func Begin(dir, pairing string, from uint64, past []string) error {
	unlock, err := Lock(filepath.Join(dir, "lock"))
	if err != nil {
		return err
	}
	defer unlock()
	s, err := readState(dir)
	if errors.Is(err, errNoState) {
		s, err = state{Version: 1, Seen: map[string]time.Time{}, Orders: map[string]own{}, Used: map[string]int{}}, nil
	}
	if err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(dir, orders, "*.json"))
	if err != nil {
		return err
	}
	for _, file := range files {
		if err := os.Remove(file); err != nil {
			return err
		}
	}
	s.Pairing, s.From, s.Handled, s.Past = pairing, from, nil, past
	s.Jobs, s.Outbox, s.Stopped, s.Stop = nil, nil, "", ""
	return save(filepath.Join(dir, stateFile), s, (*os.File).Sync)
}

// Report is what the state says to the owner.
type Report struct {
	Why, Stop string // of a stop
	Jobs      int    // of the peer, that wait
	Messages  int    // that wait to go out
	Open      int    // own orders with no answer
	Busy      bool   // a job has begun
}

// Look reads the state of a pairing. It works while an engine runs.
func Look(dir, pairing string) (Report, error) {
	s, err := stateOf(dir, pairing)
	r := Report{Why: s.Stopped, Stop: s.Stop, Jobs: len(s.Jobs), Messages: len(s.Outbox)}
	for _, o := range s.Orders {
		if o.Status == "" {
			r.Open++
		}
	}
	placed, _ := filepath.Glob(filepath.Join(dir, orders, "*.json"))
	r.Open += len(placed)
	r.Busy = len(s.Jobs) > 0 && s.Jobs[0].Tries > 0
	return r, err
}

// answerFile is what the owner reads. The text is from the peer.
type answerFile struct {
	Order  string          `json:"order"`
	Job    string          `json:"job"`
	Input  json.RawMessage `json:"input"`
	Status string          `json:"status"`
	Late   bool            `json:"late,omitempty"`
	At     time.Time       `json:"at"`
	Text   plain           `json:"text"`
}

// plain is a text whose json has each character that nobody sees as its number. Some of
// them change the order in which a terminal shows the others.
type plain string

// MarshalJSON writes the text.
func (p plain) MarshalJSON() ([]byte, error) {
	raw, err := json.Marshal(string(p))
	var out []byte
	for _, r := range string(raw) {
		switch {
		case unicode.IsPrint(r):
			out = utf8.AppendRune(out, r)
		case r > 0xFFFF:
			one, two := utf16.EncodeRune(r)
			out = fmt.Appendf(out, `\u%04x\u%04x`, one, two)
		default:
			out = fmt.Appendf(out, `\u%04x`, r)
		}
	}
	return out, err
}
