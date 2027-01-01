package bridge

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// question is one message of an owner. It is in exactly one place: the queue, open, or
// late.
type question struct {
	// N is the bridge's own number, for the log.
	N int64 `json:"n"`
	// Owner is the address, as in the configuration. The answer goes there.
	Owner string `json:"owner"`
	// Text is empty when Orca has it.
	Text string `json:"text,omitempty"`
	// At is when it was written, by the clock of the server.
	At time.Time `json:"at"`
	mailbox.Question
}

// answer is what still must go to an owner.
type answer struct {
	N     int64  `json:"n"`
	Owner string `json:"owner"`
	// Text is what did not arrive yet.
	Text string    `json:"text"`
	At   time.Time `json:"at"`
	// Part is the next one. It is there from before the first try until it arrived.
	Part *sending `json:"part,omitempty"`
	// Going is true while the part can be on its way. Then the bridge must look for it in
	// the archive, after a new login.
	Going bool `json:"going,omitempty"`
	// Note is a word of the bridge and not of the bot.
	Note bool `json:"note,omitempty"`
}

// sending is one part. All of it stays the same for each try.
type sending struct {
	ID string `json:"id"`
	// Since is the time of the first try, by the clock of the server.
	Since time.Time `json:"since"`
	// Left is the size of the text after this part.
	Left int `json:"left,omitempty"`
	// Lost counts the tries that the archive does not have.
	Lost int `json:"lost,omitempty"`
}

func (q question) to() string { return q.Owner }

// owner is a person of the configuration.
type owner struct {
	// From is when they became an owner, by the clock of the server. What they wrote before
	// is no question.
	From  time.Time  `json:"from"`
	Inbox chat.Inbox `json:"inbox"`
	// Told has the last time of each word that must not come for each message of many.
	Told map[string]time.Time `json:"told,omitempty"`
	// Recent has the messages of the last minutes, see remember.
	Recent map[string]time.Time `json:"recent,omitempty"`
}

// halt is there after the server said something that a new login can only make worse. Only
// a person takes it away.
type halt struct {
	At  time.Time `json:"at"`
	Why string    `json:"why"`
}

func (h halt) String() string {
	return fmt.Sprintf("stopped at %s: %s. repair this, then run kali-xmpp resume, and start the bridge", h.At.Local().Format("2006-01-02 15:04"), h.Why)
}

// outage is a time in which the bot cannot be reached.
type outage struct {
	Since time.Time `json:"since"`
	// Told and Warned have the owners who know.
	Told   []string `json:"told,omitempty"`
	Warned []string `json:"warned,omitempty"`
}

// link is what the server was like, for the status.
type link struct {
	Online  bool      `json:"online"`
	Since   time.Time `json:"since"`
	Fault   string    `json:"fault,omitempty"`
	Warning string    `json:"warning,omitempty"`
}

// state is everything a restart needs.
type state struct {
	Version int    `json:"version"`
	Account string `json:"account"`
	Halt    *halt  `json:"halt,omitempty"`
	Link    link   `json:"link"`
	// ArchiveOff is true from the moment when the bridge saw that the server keeps no
	// messages, until it turned that on.
	ArchiveOff bool `json:"archive_off,omitempty"`
	// Seen is until when the bridge has read the archive, by the clock of the server. It can
	// be up to a day old.
	Seen time.Time `json:"seen,omitzero"`
	// SeenAt is the same moment by the clock of this computer.
	SeenAt time.Time `json:"seen_at,omitzero"`
	// Owners has the owners by their address, from their first login of the bot on.
	Owners map[string]owner `json:"owners,omitempty"`
	// Full is only in files of an earlier version. Told has this now, for each owner.
	Full    bool       `json:"full,omitempty"`
	Bot     string     `json:"bot_id,omitempty"`
	Chat    string     `json:"chat_id,omitempty"`
	Mailbox string     `json:"mailbox,omitempty"`
	Last    int64      `json:"last,omitempty"`
	Queue   []question `json:"queue,omitempty"`
	Open    *question  `json:"open,omitempty"`
	Late    []question `json:"late,omitempty"`
	Outbox  []answer   `json:"outbox,omitempty"`
	Outage  *outage    `json:"outage,omitempty"`
}

const stateVersion = 1

func loadState(c Config) (state, error) {
	s := state{Version: stateVersion, Account: c.Account}
	b, found, err := statefile.Read(c.StateFile, c.StateFile)
	if err != nil {
		return s, fmt.Errorf("state file: %w", err)
	}
	if !found {
		return s, nil
	}
	var old state
	if strict.Decode(b, &old) != nil || old.Version != stateVersion {
		return s, errors.New("state file: not a state file of this version")
	}
	if old.Account != c.Account {
		return s, errors.New("state file: belongs to another account; use another state_file")
	}
	old.Full = false
	for address, o := range old.Owners {
		// Without these, each message of the archive would be a question.
		if o.From.IsZero() || o.Inbox.Time.Before(o.From) || o.Inbox.With != address {
			return s, errors.New("state file: has an owner with no place in the archive")
		}
	}
	return old, nil
}

// keep forgets all of a person who is no owner any more. Nothing of theirs may reach the
// bot, and no answer may reach them.
func (s *state) keep(owners []string) {
	gone := func(address string) bool { return !slices.Contains(owners, address) }
	maps.DeleteFunc(s.Owners, func(address string, _ owner) bool { return gone(address) })
	s.Queue = slices.DeleteFunc(s.Queue, func(q question) bool { return gone(q.Owner) })
	s.Late = slices.DeleteFunc(s.Late, func(q question) bool { return gone(q.Owner) })
	s.Outbox = slices.DeleteFunc(s.Outbox, func(a answer) bool { return gone(a.Owner) })
	if s.Open != nil && gone(s.Open.Owner) {
		s.Open = nil
	}
}

// store keeps the state on disk. Each save is atomic.
type store struct {
	state
	path string
	lock *os.File
	// write is the one of statefile, or what a test has in its place.
	write func(path string, state any) error
}

func openStore(c Config) (*store, error) {
	if err := os.MkdirAll(filepath.Dir(c.StateFile), 0o700); err != nil {
		return nil, fmt.Errorf("state file: %w", err)
	}
	// #nosec G304 -- the path is operator configuration.
	lock, err := os.OpenFile(c.StateFile+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("state file: %w", err)
	}
	s, err := takeStore(c, lock)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	return s, nil
}

func takeStore(c Config, lock *os.File) (*store, error) {
	if statefile.Lock(lock, func(error) bool { return true }) != nil {
		return nil, errors.New("state file: another bridge uses it")
	}
	// A save replaces the file, so a link would end, and two names of one file would
	// have two locks.
	if info, err := os.Lstat(c.StateFile); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("state file: is not a regular file")
	}
	if err := statefile.Sign(lock, strconv.Itoa(os.Getpid())); err != nil {
		return nil, fmt.Errorf("state file: %w", err)
	}
	s, err := loadState(c)
	s.keep(c.Owners)
	return &store{state: s, path: c.StateFile, lock: lock, write: statefile.Writer{Sync: (*os.File).Sync}.Save}, err
}

func (s *store) save() error { return s.write(s.path, s.state) }

func (s *store) close() { statefile.Release(s.lock) }

// Running reports whether a bridge uses the state file, and its process id, or 0
// when that is not known.
func Running(stateFile string) (pid int, running bool, err error) {
	// #nosec G304 -- the path is operator configuration.
	lock, err := os.Open(stateFile + ".lock")
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = lock.Close() }()
	held, err := statefile.Look(lock)
	if err != nil {
		return 0, false, err
	}
	if !held {
		return 0, false, statefile.Unlock(lock)
	}
	text, err := statefile.Holder(lock)
	if err != nil {
		return 0, true, err
	}
	if pid, err = strconv.Atoi(text); err != nil || pid < 2 {
		pid = 0
	}
	return pid, true, nil
}

// Resume lets a bridge start again that stopped for good. It reports why it did, or ""
// when it did not.
func Resume(c Config) (string, error) {
	s, err := openStore(c)
	if err != nil {
		return "", err
	}
	defer s.close()
	if s.Halt == nil {
		return "", nil
	}
	was := s.Halt.Why
	s.Halt = nil
	return was, s.save()
}

// Report is what a state file says, for a status command.
type Report struct {
	Waiting, Open, Unsent int
	// Known is false before the first login.
	Known, Online bool
	Since         time.Time
	Fault         string
	// Halt says why the bridge stopped for good, or "".
	Halt    string
	Warning string
}

// Look reads the state file for a status command.
func Look(c Config) (Report, error) {
	s, err := loadState(c)
	r := Report{Waiting: len(s.Queue), Unsent: len(s.Outbox), Known: len(s.Owners) > 0, Online: s.Link.Online, Since: s.Link.Since, Fault: s.Link.Fault, Warning: s.Link.Warning}
	for _, q := range s.asked() {
		if !q.Ended {
			r.Open++
		}
	}
	if s.Halt != nil {
		r.Halt = s.Halt.String()
	}
	return r, err
}

func (s *state) asked() []question        { return mailbox.Sent(s.Open, s.Late) }
func (s *state) find(id string) *question { return mailbox.Find(id, s.Open, s.Late) }
func (s *state) settle(id string)         { mailbox.Settle(id, &s.Open, &s.Late) }

// say puts an answer of the bot in the outbox.
func (s *state) say(to string, n int64, text string) {
	s.Outbox = append(s.Outbox, answer{N: n, Owner: to, Text: text, At: wall(time.Now())})
}

// note is say for a word of the bridge, which is enough one time while it waits.
func (s *state) note(to string, n int64, text string) {
	if !slices.ContainsFunc(s.Outbox, func(a answer) bool { return a.Note && a.Owner == to && a.Text == text }) {
		s.Outbox = append(s.Outbox, answer{N: n, Owner: to, Text: text, At: wall(time.Now()), Note: true})
	}
}

// wall leaves out the monotonic clock, which stops on macOS while the computer
// sleeps.
func wall(t time.Time) time.Time { return t.Round(0) }
