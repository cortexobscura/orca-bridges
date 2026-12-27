package bridge

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/core/strict"
)

// question is one thought of an owner, in one or more chat messages. It is in
// exactly one place: the queue, open, or late.
type question struct {
	// Message is the newest message of it, and gets the answer. First is the
	// oldest one, when there are more.
	Message int64  `json:"message_id"`
	First   int64  `json:"first_message_id,omitempty"`
	User    uint32 `json:"user_id"`
	Text    string `json:"text,omitempty"`
	Reply   bool   `json:"is_reply,omitempty"`
	Files   []file `json:"files,omitempty"`
	// FilesLeft counts the files that the bot does not get.
	FilesLeft int `json:"files_left_out,omitempty"`
	// Unsure is true when no message of it clearly speaks to the bot. The
	// channel never sees that such a question exists or failed.
	Unsure bool `json:"unaddressed,omitempty"`
	// Last is when the bridge got the newest message, and Said is the server's
	// time of it, in milliseconds.
	Last time.Time `json:"last,omitzero"`
	Said int64     `json:"said,omitempty"`
	// At is when the bridge accepted it, as wall time. Sent is when the send
	// started, and then when orca had it. The wait for an answer stops while the
	// computer sleeps, so Sent is no wall time.
	At   time.Time `json:"at"`
	Sent time.Time `json:"sent,omitzero"`
	// ID and Chat are Orca's. Without them, the result of the send is unknown.
	ID   string `json:"question_id,omitempty"`
	Chat string `json:"chat_id,omitempty"`
	// Mailbox is the terminal that sent it, so the answer goes there. Without
	// one it is the terminal of the configuration.
	Mailbox string `json:"mailbox,omitempty"`
	// Ended is true after a turn of the bot that ended with no answer. The
	// channel gets no more words of the bridge about it, but a later answer
	// still counts.
	Ended bool `json:"ended,omitempty"`
	// Missed has the messages of an outage, when the question is made of them.
	// Lost counts the ones that were dropped.
	Missed []question `json:"missed,omitempty"`
	Lost   int        `json:"lost,omitempty"`
	// CatchUp is true after such a question was sent.
	CatchUp bool `json:"catch_up,omitempty"`
	// Failed is the first attempt, when its turn failed. The question is then
	// asked one more time, and never again. An answer to either one counts.
	Failed *attempt `json:"failed,omitempty"`
	// Parts has the id of each message of it, oldest first, when there are more.
	Parts []int64 `json:"message_ids,omitempty"`
}

// wall leaves out the monotonic clock of a time. On macOS that clock stops while
// the computer sleeps, and an age limit must count the sleep too.
func wall(t time.Time) time.Time { return t.Round(0) }

// attempt is one time that Orca got a question.
type attempt struct {
	ID      string `json:"question_id"`
	Chat    string `json:"chat_id"`
	Mailbox string `json:"mailbox,omitempty"`
}

// attempts returns each time that Orca got the question, the newest first.
func (q question) attempts() []attempt {
	var all []attempt
	if q.ID != "" {
		all = append(all, attempt{q.ID, q.Chat, q.Mailbox})
	}
	if q.Failed != nil {
		all = append(all, *q.Failed)
	}
	return all
}

// chat returns the chat that got the attempt with this Orca id, or "".
func (q question) chat(id string) string {
	for _, a := range q.attempts() {
		if a.ID == id {
			return a.Chat
		}
	}
	return ""
}

// has reports whether Orca got the question with this id.
func (q question) has(id string) bool {
	return slices.ContainsFunc(q.attempts(), func(a attempt) bool { return a.ID == id })
}

// key is an Orca id that finds the question, also before its second attempt.
func (q question) key() string {
	if q.ID == "" && q.Failed != nil {
		return q.Failed.ID
	}
	return q.ID
}

// post is one chat message that still has to be stored by the server.
type post struct {
	Reply int64     `json:"reply"`
	Text  string    `json:"text"`
	Nonce string    `json:"nonce"`
	At    time.Time `json:"at"`
	// Unlinked is true when it goes without the link to the message in Reply,
	// because the server refused it with the link.
	Unlinked bool `json:"unlinked,omitempty"`
}

type handled struct {
	Message int64     `json:"message_id"`
	User    uint32    `json:"user_id"`
	At      time.Time `json:"at"`
	// Asked is true when it counts for the rate limit.
	Asked bool `json:"asked,omitempty"`
}

// state is everything a restart needs. A question's text and files leave it when
// the question needs no second attempt any more, and an answer's when it is posted.
type state struct {
	Version int    `json:"version"`
	Server  string `json:"server"`
	Channel int64  `json:"channel_id"`
	// Messages up to Floor are older than the first start.
	Started bool       `json:"started"`
	Floor   int64      `json:"floor"`
	Bot     string     `json:"bot_id,omitempty"`
	Chat    string     `json:"chat_id,omitempty"`
	Handled []handled  `json:"handled,omitempty"`
	Queue   []question `json:"queue,omitempty"`
	Open    *question  `json:"open,omitempty"`
	Late    []question `json:"late,omitempty"`
	Outbox  []post     `json:"outbox,omitempty"`
	Outage  *outage    `json:"outage,omitempty"`
	// Mailbox is a terminal that the bridge made, because the one in the
	// configuration, MailboxFor, was gone. A new configuration ends its use.
	Mailbox    string `json:"mailbox,omitempty"`
	MailboxFor string `json:"mailbox_for,omitempty"`
	// Own has the ids of the newest messages that this bridge posted, as the
	// server gave them in its answer to each post.
	Own []int64 `json:"own_messages,omitempty"`
	// OwnMember has the same for replies to members. It is apart, so that
	// members cannot push out the ids of an owner's answers.
	OwnMember []int64 `json:"own_member_messages,omitempty"`
}

// sent returns the questions that Orca has and that still need an answer.
func (s *state) sent() []question {
	var qs []question
	if s.Open != nil && s.Open.ID != "" {
		qs = append(qs, *s.Open)
	}
	return append(qs, s.Late...)
}

// awaited returns the questions that an answer can still come for. This has
// also the ones that wait for their second attempt, and the one whose second
// attempt is on its way to Orca.
func (s *state) awaited() []question {
	qs := s.sent()
	if q := s.Open; q != nil && q.ID == "" && q.Failed != nil {
		qs = append(qs, *q)
	}
	for _, q := range s.Queue {
		if q.Failed != nil {
			qs = append(qs, q)
		}
	}
	return qs
}

const stateVersion = 1

const maxOwn = 1000

func loadState(c Config) (state, error) {
	s := state{Version: stateVersion, Server: c.Server, Channel: c.Channel}
	b, err := readLimited(c.StateFile, 16<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("state file: %w", err)
	}
	var old state
	if strict.Decode(b, &old) != nil || old.Version != stateVersion {
		return s, errors.New("state file: not a state file of this version")
	}
	if old.Server != c.Server || old.Channel != c.Channel {
		return s, errors.New("state file: belongs to another server or channel; use another state_file")
	}
	return old, nil
}

// store keeps the state on disk. Each save is atomic.
type store struct {
	state
	path string
	lock *os.File
	// hook replaces write in tests that stop the bridge at a save.
	hook func(write func() error) error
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
	for try := 0; ; try++ {
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			break
		}
		if try == 3 {
			_ = lock.Close()
			return nil, errors.New("state file: another bridge uses it")
		}
		// Running looks at the lock for a moment.
		time.Sleep(20 * time.Millisecond)
	}
	// A save replaces the file, so a link would end, and two names of one file
	// would have two locks.
	if info, err := os.Lstat(c.StateFile); err == nil && !info.Mode().IsRegular() {
		_ = lock.Close()
		return nil, errors.New("state file: is not a regular file")
	}
	// It has message text. A save makes a file with this mode, but the first one
	// can be far away. A wrong mode does not stop the start.
	_ = os.Chmod(c.StateFile, 0o600)
	if err = lock.Truncate(0); err == nil {
		_, err = lock.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
	}
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("state file: %w", err)
	}
	s, err := loadState(c)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	return &store{state: s, path: c.StateFile, lock: lock}, nil
}

// Running reports whether a bridge uses the state file, and its process id. The
// id is 0 for a version that did not write it.
func Running(stateFile string) (pid int, running bool, err error) {
	// #nosec G304 -- the path is operator configuration.
	lock, err := os.Open(stateFile + ".lock")
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err == nil {
		return 0, false, syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		return 0, false, err
	}
	b, err := io.ReadAll(io.LimitReader(lock, 32))
	if err != nil {
		return 0, true, err
	}
	pid, err = strconv.Atoi(string(b))
	if err != nil || pid < 2 {
		pid = 0
	}
	return pid, true, nil
}

// Work counts what a state file holds, for a status command.
func Work(c Config) (waiting, open, unposted int, err error) {
	s, err := loadState(c)
	for _, q := range s.sent() {
		if !q.Ended {
			open++
		}
	}
	waiting = len(s.Queue)
	if s.Outage != nil {
		waiting += len(s.Outage.Missed)
	}
	return waiting, open, len(s.Outbox), err
}

func (s *store) close() {
	if s.lock != nil {
		// Close alone is not enough: a child that is being started can still
		// hold a copy of the descriptor.
		_ = syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
		_ = s.lock.Close()
	}
}

func (s *store) save() error {
	if s.hook != nil {
		return s.hook(s.write)
	}
	return s.write()
}

func (s *store) write() error {
	b, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	// CreateTemp makes the file with mode 0600.
	f, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), s.path)
	}
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	// #nosec G304 -- the folder of the state file is operator configuration.
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	defer d.Close()
	if err = d.Sync(); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	return nil
}

func (s *state) isHandled(id int64) bool {
	for _, h := range s.Handled {
		if h.Message == id {
			return true
		}
	}
	return false
}

// remember adds a handled message and forgets old ones. A member's go early, so
// that members cannot make the state large. Above maxHandled the oldest ones go,
// but not those that count for the rate. A reconnect reads at most 1000
// messages, so it never finds one that was forgotten here.
func (s *state) remember(c Config, h handled) {
	s.Handled = slices.DeleteFunc(s.Handled, func(o handled) bool {
		age := h.At.Sub(o.At)
		return age > handledAge || age > memberHandledAge && c.role(o.User) == roleMember
	})
	over := len(s.Handled) + 1 - maxHandled
	s.Handled = slices.DeleteFunc(s.Handled, func(o handled) bool {
		if over <= 0 || o.Asked && h.At.Sub(o.At) <= time.Hour {
			return false
		}
		over--
		return true
	})
	s.Handled = append(s.Handled, h)
}

// posted remembers a message of the bridge itself.
func (s *state) posted(id int64) { s.Own = newest(append(s.Own, id)) }

// postedToMember remembers a reply to a member.
func (s *state) postedToMember(id int64) { s.OwnMember = newest(append(s.OwnMember, id)) }

func newest(ids []int64) []int64 { return ids[max(0, len(ids)-maxOwn):] }

// own returns the ids of all messages that the bridge knows as its own.
func (s *state) own() []int64 { return slices.Concat(s.Own, s.OwnMember) }

// asked counts a user's questions since a time.
func (s *state) asked(user uint32, since time.Time) int {
	n := 0
	for _, h := range s.Handled {
		if h.Asked && h.User == user && h.At.After(since) {
			n++
		}
	}
	return n
}

// enqueue adds chat messages for the server, all as replies to one message.
func (s *state) enqueue(reply int64, now time.Time, texts ...string) {
	for _, t := range texts {
		s.Outbox = append(s.Outbox, post{Reply: reply, Text: t, Nonce: rand.Text(), At: wall(now)})
	}
}

// unqueue removes a waiting question.
func (s *state) unqueue(message int64) {
	s.Queue = slices.DeleteFunc(s.Queue, func(q question) bool { return q.Message == message })
}

// find returns the question that Orca got with this id, in either attempt.
func (s *state) find(id string) *question {
	if id == "" {
		return nil
	}
	has := func(q question) bool { return q.has(id) }
	if s.Open != nil && has(*s.Open) {
		return s.Open
	}
	for _, qs := range [][]question{s.Late, s.Queue} {
		if i := slices.IndexFunc(qs, has); i >= 0 {
			return &qs[i]
		}
	}
	return nil
}

// settle removes a question that needs nothing more from Orca.
func (s *state) settle(id string) {
	if id == "" {
		return
	}
	has := func(q question) bool { return q.has(id) }
	if s.Open != nil && has(*s.Open) {
		s.Open = nil
	}
	s.Late = slices.DeleteFunc(s.Late, has)
	s.Queue = slices.DeleteFunc(s.Queue, has)
}
