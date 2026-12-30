package bridge

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/irc/internal/chat"
	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
	"github.com/cortexobscura/orca-bridges/irc/internal/split"
)

// question is one message of an owner. It is in exactly one place: the queue, open, or
// late.
type question struct {
	// N is the bridge's own number, for the log.
	N     int64  `json:"n"`
	Owner string `json:"owner"`
	// Channel is where the owner asked, or "" for a direct message. The answer goes
	// there and nowhere else.
	Channel string `json:"channel,omitempty"`
	// Text is empty when Orca has it.
	Text string `json:"text,omitempty"`
	// At is when the server got it, and Msg is its id there.
	At  time.Time `json:"at"`
	Msg string    `json:"msg,omitempty"`
	// Early is true while an older message can be missing, so it must wait. It is in
	// the file, because the connection or the bridge can end before the older ones come.
	Early bool `json:"early,omitempty"`
	mailbox.Question
}

// answer has the text that still must go to an owner.
type answer struct {
	N     int64  `json:"n"`
	Owner string `json:"owner"`
	// Channel is where it goes, or "" for a direct message to the owner.
	Channel string    `json:"channel,omitempty"`
	Text    string    `json:"text"`
	At      time.Time `json:"at"`
	// Going is there while the first part can be on its way. Then the bridge must
	// look if it arrived.
	Going *going `json:"going,omitempty"`
	// Note is a word of the bridge about a lost answer. There is none about a note.
	Note bool `json:"note,omitempty"`
}

// going is one message on its way. Left is how many bytes of the text come after it. The
// text itself is not here a second time, so a send does not make the outbox larger.
type going struct {
	Ref  string    `json:"ref"`
	Left int       `json:"left,omitempty"`
	At   time.Time `json:"at"`
	// Since is a time of the server from before the send.
	Since time.Time `json:"since"`
}

// route is where a word for an owner goes: into a channel, or else to the owner alone.
// It comes from the question and from nothing else, so an answer cannot change sides.
type route struct{ Owner, Channel string }

func (q question) to() route { return route{q.Owner, q.Channel} }
func (a answer) to() route   { return route{a.Owner, a.Channel} }

// target is the name on the wire.
func (r route) target() string {
	if r.Channel != "" {
		return r.Channel
	}
	return r.Owner
}

// place is how far the messages of one owner were read.
type place struct {
	mail.Place
	// Told has the known messages that were missing in the history, when the owner knows
	// that. It does not say if they are still missing: finish finds that out at each read.
	Told map[string]bool `json:"told,omitempty"`
	// Restarted is true from a restart of the server until the history was read again.
	Restarted bool `json:"restarted,omitempty"`
	// Full is true when the owner knows that no live message is taken. See maxLive.
	Full bool `json:"full,omitempty"`
}

// outage is a time in which the bot cannot be reached.
type outage struct {
	Since time.Time `json:"since"`
	// Told and Warned have the owners who know.
	Told   []string `json:"told,omitempty"`
	Warned []string `json:"warned,omitempty"`
}

// link is what the last connection was like, for the status.
type link struct {
	chat.Info
	Online bool      `json:"online"`
	Since  time.Time `json:"since"`
	Fault  string    `json:"fault,omitempty"`
}

// state is everything a restart needs.
type state struct {
	Version int    `json:"version"`
	Server  string `json:"server"`
	Account string `json:"account"`
	Link    link   `json:"link"`
	// Places has the owners, by the lower case of their account.
	Places  map[string]*place `json:"places,omitempty"`
	Bot     string            `json:"bot_id,omitempty"`
	Chat    string            `json:"chat_id,omitempty"`
	Mailbox string            `json:"mailbox,omitempty"`
	Last    int64             `json:"last,omitempty"`
	Queue   []question        `json:"queue,omitempty"`
	Open    *question         `json:"open,omitempty"`
	Late    []question        `json:"late,omitempty"`
	Outbox  []answer          `json:"outbox,omitempty"`
	Outage  *outage           `json:"outage,omitempty"`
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
	if old.Server != c.Server || !mail.Same(old.Account, c.Account) {
		return s, errors.New("state file: belongs to another server or account; use another state_file")
	}
	return old, nil
}

// keep forgets all of a person who is no owner any more, and all of a channel that the
// configuration does not have any more. Nothing of theirs may reach the bot, and no
// answer may reach them.
func (s *state) keep(owners, channels []string) {
	in := func(all []string, name string) bool {
		return slices.ContainsFunc(all, func(o string) bool { return mail.Same(o, name) })
	}
	gone := func(r route) bool { return !in(owners, r.Owner) || r.Channel != "" && !in(channels, r.Channel) }
	for name := range s.Places {
		if !in(owners, name) {
			delete(s.Places, name)
		}
	}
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
	s.keep(c.Owners, c.Channels)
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

// Report is what a state file says, for a status command.
type Report struct {
	Waiting, Open, Unsent int
	// Known is false before the first connection.
	Known, Online bool
	Since         time.Time
	Fault         string
	// Warnings are about the settings of the server.
	Warnings []string
}

// Look reads the state file for a status command.
func Look(c Config) (Report, error) {
	s, err := loadState(c)
	r := Report{Waiting: len(s.Queue), Unsent: len(s.Outbox), Known: s.Link.Start != "", Online: s.Link.Online, Since: s.Link.Since, Fault: s.Link.Fault}
	for _, q := range s.asked() {
		if !q.Ended {
			r.Open++
		}
	}
	if r.Known {
		r.Warnings = warnings(s.Link.Info)
	}
	return r, err
}

// warnings says what the server does not do for the bot.
func warnings(i chat.Info) (all []string) {
	if !i.AlwaysOn {
		all = append(all, "the server does not keep the bot always-on. messages from the time when the bridge is away are refused")
	}
	switch i.History {
	case chat.OnDisk:
	case chat.InMemory:
		all = append(all, "the server keeps the history only in memory. a restart of the server loses the messages from the time when the bridge is away, and so do 256 messages of others")
	case chat.NoHistory:
		all = append(all, "the server keeps no history of direct messages. messages from the time when the bridge is away are lost")
	default:
		all = append(all, "the server does not say how it keeps the history. messages from the time when the bridge is away can be lost")
	}
	if !i.Closed {
		all = append(all, "the mode +R could not be set, so clients with no login can write to the bot. the bridge still drops what they write")
	}
	return all
}

func (s *state) asked() []question        { return mailbox.Sent(s.Open, s.Late) }
func (s *state) find(id string) *question { return mailbox.Find(id, s.Open, s.Late) }
func (s *state) settle(id string)         { mailbox.Settle(id, &s.Open, &s.Late) }

// say puts a text in the outbox. It is clean there, so that what is left after a part is
// always the end of it. See first.
func (s *state) say(to route, n int64, text string) {
	s.Outbox = append(s.Outbox, answer{N: n, Owner: to.Owner, Channel: to.Channel, Text: to.words(text), At: wall(time.Now())})
}

// words is a text as it goes out on a route. In a channel it names the owner who
// asked, and is one short paragraph: a long answer there would push away what the
// other people write.
func (r route) words(text string) string {
	text = split.Clean(text)
	if r.Channel == "" {
		return text
	}
	text = r.Owner + ": " + strings.Join(strings.Fields(text), " ")
	if len(text) <= maxChannelAnswer {
		return text
	}
	n := maxChannelAnswer - len(channelCut)
	for !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + channelCut
}

// note is say for a word of the bridge that is enough one time while it waits.
func (s *state) note(to route, n int64, text string) {
	if !slices.ContainsFunc(s.Outbox, func(a answer) bool { return a.to() == to && a.Text == to.words(text) }) {
		s.say(to, n, text)
	}
}

// wall leaves out the monotonic clock, which stops on macOS while the computer
// sleeps.
func wall(t time.Time) time.Time { return t.Round(0) }
