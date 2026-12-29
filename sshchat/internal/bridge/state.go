package bridge

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
)

// question is one line of an owner. It is in exactly one place: the queue, open, or
// late.
type question struct {
	// N is the bridge's own number, because the network has no message ids.
	N int64 `json:"n"`
	// Text is empty after the send.
	Text string `json:"text,omitempty"`
	// At is wall time, which also counts a sleep of the computer.
	At time.Time `json:"at"`
	mailbox.Question
}

// answer has the lines that still must go to the room.
type answer struct {
	N     int64     `json:"n"`
	Parts []string  `json:"parts"`
	At    time.Time `json:"at"`
	// Trying is true while the first part can be on its way. After a crash nobody
	// knows if it arrived.
	Trying bool `json:"trying,omitempty"`
	// Note is a word of the bridge about a lost answer. There is none about a note.
	Note bool `json:"note,omitempty"`
}

// state is everything a restart needs.
type state struct {
	Version int        `json:"version"`
	Server  string     `json:"server"`
	Bot     string     `json:"bot_id,omitempty"`
	Chat    string     `json:"chat_id,omitempty"`
	Mailbox string     `json:"mailbox,omitempty"`
	Last    int64      `json:"last,omitempty"`
	Queue   []question `json:"queue,omitempty"`
	Open    *question  `json:"open,omitempty"`
	Late    []question `json:"late,omitempty"`
	Outbox  []answer   `json:"outbox,omitempty"`
}

const stateVersion = 1

func loadState(c Config) (state, error) {
	s := state{Version: stateVersion, Server: c.Server}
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
	if old.Server != c.Server {
		return s, errors.New("state file: belongs to another server; use another state_file")
	}
	return old, nil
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

// Work counts what a state file holds, for a status command.
func Work(c Config) (waiting, open, unposted int, err error) {
	s, err := loadState(c)
	for _, q := range s.asked() {
		if !q.Ended {
			open++
		}
	}
	return len(s.Queue), open, len(s.Outbox), err
}

func (s *state) asked() []question        { return mailbox.Sent(s.Open, s.Late) }
func (s *state) find(id string) *question { return mailbox.Find(id, s.Open, s.Late) }
func (s *state) settle(id string)         { mailbox.Settle(id, &s.Open, &s.Late) }
func (s *state) say(n int64, parts ...string) {
	s.Outbox = append(s.Outbox, answer{N: n, Parts: parts, At: wall(time.Now())})
}

// wall leaves out the monotonic clock, which stops on macOS while the computer
// sleeps.
func wall(t time.Time) time.Time { return t.Round(0) }
