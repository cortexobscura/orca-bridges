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
	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
)

// question is one post of an owner. It is in exactly one place: the queue, open, or
// late.
type question struct {
	// N is the bridge's own number, for the log.
	N int64 `json:"n"`
	// Owner is the full address, as in the configuration.
	Owner string `json:"owner"`
	// Post is the id of the post. The answer is a reply to it.
	Post string `json:"post"`
	// Text is empty when Orca has it.
	Text string `json:"text,omitempty"`
	// At is when it was written.
	At time.Time `json:"at"`
	// Files is how many files it had, which nobody reads.
	Files int `json:"files,omitempty"`
	mailbox.Question
}

// answer is what still must go to an owner.
type answer struct {
	N     int64  `json:"n"`
	Owner string `json:"owner"`
	Post  string `json:"post"`
	// Text is all of it, until the first try. From then on it is in Parts, and Next is
	// the first part that did not arrive yet.
	Text  string    `json:"text,omitempty"`
	Parts []string  `json:"parts,omitempty"`
	Next  int       `json:"next,omitempty"`
	At    time.Time `json:"at"`
	// Going is true while the next part can be on its way. Then the bridge must look if
	// it arrived. Key is the same for each try of one part.
	Going bool   `json:"going,omitempty"`
	Key   string `json:"key,omitempty"`
	// Note is a word of the bridge and not of the bot.
	Note bool `json:"note,omitempty"`
}

// route is where a word for an owner goes. It comes from the question and from nothing
// else, so an answer cannot go to another person or into another thread.
type route struct{ Owner, Post string }

func (q question) to() route { return route{q.Owner, q.Post} }
func (a answer) to() route   { return route{a.Owner, a.Post} }

// owner is a person of the configuration, as the server knows them.
type owner struct {
	// ID is what the gate compares.
	ID string `json:"id"`
	// From is the newest notification from before they were an owner.
	From string `json:"from,omitempty"`
}

// halt is there after an answer went out wrong. Only a person takes it away.
type halt struct {
	At  time.Time `json:"at"`
	Why string    `json:"why"`
	// Post is the wrong one. Deleted says if the server took it back.
	Post    string `json:"post"`
	Deleted bool   `json:"deleted,omitempty"`
}

func (h halt) String() string {
	what := "it is deleted"
	if !h.Deleted {
		what = "IT IS STILL THERE, so delete the post " + strconv.Quote(h.Post) + " yourself"
	}
	return fmt.Sprintf("stopped, because an answer went out wrong at %s: %s. %s. find out why, and then run kali-fedi resume", h.At.Local().Format("2006-01-02 15:04"), h.Why, what)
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
	Online   bool      `json:"online"`
	Since    time.Time `json:"since"`
	Fault    string    `json:"fault,omitempty"`
	Warnings []string  `json:"warnings,omitempty"`
}

// state is everything a restart needs.
type state struct {
	Version int    `json:"version"`
	Server  string `json:"server"`
	Account string `json:"account"`
	// ID is the one of the bot's account.
	ID   string `json:"id,omitempty"`
	Halt *halt  `json:"halt,omitempty"`
	Link link   `json:"link"`
	// Owners has the owners by their address.
	Owners map[string]owner `json:"owners,omitempty"`
	// Placed is true when Inbox has a place, which can be the one before all.
	Placed bool        `json:"placed,omitempty"`
	Inbox  masto.Inbox `json:"inbox"`
	// Taken has the newest posts of the owners that were handled, and Posted the newest
	// ones of the bot.
	Taken   []string   `json:"taken,omitempty"`
	Posted  []string   `json:"posted,omitempty"`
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
	s := state{Version: stateVersion, Server: c.Server, Account: c.Account}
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
	if old.Server != c.Server || old.Account != c.Account {
		return s, errors.New("state file: belongs to another server or account; use another state_file")
	}
	return old, nil
}

// keep forgets all of a person who is no owner any more. Nothing of theirs may reach the
// bot, and no answer may reach them.
func (s *state) keep(owners []string) {
	gone := func(r route) bool { return !slices.Contains(owners, r.Owner) }
	maps.DeleteFunc(s.Owners, func(address string, _ owner) bool { return gone(route{Owner: address}) })
	s.Queue = slices.DeleteFunc(s.Queue, func(q question) bool { return gone(q.to()) })
	s.Late = slices.DeleteFunc(s.Late, func(q question) bool { return gone(q.to()) })
	s.Outbox = slices.DeleteFunc(s.Outbox, func(a answer) bool { return gone(a.to()) })
	if s.Open != nil && gone(s.Open.to()) {
		s.Open = nil
	}
}

// store keeps the state on disk. Each save is atomic.
type store struct {
	state
	path string
	lock *os.File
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
	return &store{state: s, path: c.StateFile, lock: lock}, err
}

func (s *store) save() error {
	return statefile.Writer{Sync: (*os.File).Sync}.Save(s.path, s.state)
}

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

// Resume lets a bridge start again that stopped because of a wrong answer. It reports what
// was wrong, or "" when nothing was.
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
	// Known is false before the first start at the server.
	Known, Online bool
	Since         time.Time
	Fault         string
	// Halt says why the bridge stopped for good, or "".
	Halt string
	// Warnings are about the server and the owners.
	Warnings []string
}

// Look reads the state file for a status command.
func Look(c Config) (Report, error) {
	s, err := loadState(c)
	r := Report{Waiting: len(s.Queue), Unsent: len(s.Outbox), Known: s.ID != "", Online: s.Link.Online, Since: s.Link.Since, Fault: s.Link.Fault, Warnings: s.Link.Warnings}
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
func (s *state) say(to route, n int64, text string) {
	s.Outbox = append(s.Outbox, answer{N: n, Owner: to.Owner, Post: to.Post, Text: text, At: wall(time.Now())})
}

// note is say for a word of the bridge, which is enough one time while it waits.
func (s *state) note(to route, n int64, text string) {
	if !slices.ContainsFunc(s.Outbox, func(a answer) bool { return a.Note && a.to() == to && a.Text == text }) {
		s.Outbox = append(s.Outbox, answer{N: n, Owner: to.Owner, Post: to.Post, Text: text, At: wall(time.Now()), Note: true})
	}
}

// wall leaves out the monotonic clock, which stops on macOS while the computer
// sleeps.
func wall(t time.Time) time.Time { return t.Round(0) }
