package bridge

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/core/strict"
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
	// Open is the question that the bot works on, one at a time. Late has the
	// ones that took too long; their answers still count for a day.
	Open *question  `json:"open,omitempty"`
	Late []question `json:"late,omitempty"`
	// Reactions of the owner go to the bot with the next message.
	Reactions []ownerEmotion `json:"reactions,omitempty"`
	Outage    *outage        `json:"outage,omitempty"`
	// MailWarned is true when the owner knows that the mail check fails.
	MailWarned bool `json:"mail_warned,omitempty"`
	// Bot and Chat are where the last question went. The chat is used again as
	// long as it is open.
	Bot  string `json:"bot_id,omitempty"`
	Chat string `json:"chat_id,omitempty"`
	// Mailbox is a terminal that the bridge made, because the one of the
	// configuration, MailboxFor, was gone. A new configuration ends its use.
	Mailbox    string `json:"mailbox,omitempty"`
	MailboxFor string `json:"mailbox_for,omitempty"`
	// Avatar is the picture that core has now.
	Avatar *avatar `json:"avatar,omitempty"`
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
	// Expires is when core deletes it by its timer, in unix seconds, if that is
	// known to run.
	Expires int64 `json:"expires,omitempty"`
}

// question is one or more messages of the owner that go to the bot together. It
// is open or late.
type question struct {
	// Reply is the newest message of it, and gets the answer.
	Reply uint32 `json:"reply"`
	// Messages and Reactions are in the state only until the question is sent.
	Messages  []message      `json:"-"`
	Reactions []ownerEmotion `json:"-"`
	// Sent is when the send started, and then when orca had it.
	Sent time.Time `json:"sent"`
	// ID and Chat are Orca's. Without them, the result of the send is unknown.
	ID   string `json:"question_id,omitempty"`
	Chat string `json:"chat_id,omitempty"`
	// Mailbox is the terminal that sent it, so the answer goes there.
	Mailbox string `json:"mailbox,omitempty"`
	// Ended is true after a turn of the bot that ended with no answer. The owner
	// was told, but a later answer still counts.
	Ended bool `json:"ended,omitempty"`
}

// ownerEmotion is a reaction of the owner. It is information, never an order.
type ownerEmotion struct {
	ID    uint32 `json:"message"`
	Emoji string `json:"emoji"`
	// To is the begin of the message, and Own is true when the bot wrote it.
	To  string `json:"to_message"`
	Own bool   `json:"message_was_yours"`
}

// outage is a time in which the bot cannot be reached. It is in the state file,
// so that a restart does not tell the owner again.
type outage struct {
	Since time.Time `json:"since"`
	// Told is true when the owner knows that Orca does not run, and Warned when
	// the owner knows that something is wrong with the bridge or the bot.
	Told   bool `json:"told,omitempty"`
	Warned bool `json:"warned,omitempty"`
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

// enqueue adds messages for the owner. The first one is a reply to a message, or
// to none when reply is 0. This is the only way for a text to the owner, so the
// filter for secrets is here too.
func (s *state) enqueue(reply uint32, now time.Time, texts ...string) {
	for _, t := range texts {
		s.Outbox = append(s.Outbox, item{Key: rand.Text(), Text: secrets.Redact(t), Reply: reply, At: now})
		reply = 0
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

// tooOld tells the owner about messages that waited for too long.
func (s *state) tooOld(ids []uint32, now time.Time) {
	switch len(ids) {
	case 0:
	case 1:
		s.enqueue(ids[0], now, sayOld)
	default:
		s.enqueue(ids[len(ids)-1], now, sayOldMore)
	}
}

// sent returns the questions that Orca has and that still need an answer.
func (s *state) sent() []question {
	var qs []question
	if s.Open != nil && s.Open.ID != "" {
		qs = append(qs, *s.Open)
	}
	return append(qs, s.Late...)
}

// find returns the sent question with this Orca id, open or late.
func (s *state) find(id string) *question {
	if id == "" {
		return nil
	}
	if s.Open != nil && s.Open.ID == id {
		return s.Open
	}
	for i := range s.Late {
		if s.Late[i].ID == id {
			return &s.Late[i]
		}
	}
	return nil
}

// settle removes a question that needs nothing more from Orca.
func (s *state) settle(id string) {
	if s.Open != nil && s.Open.ID == id {
		s.Open = nil
		return
	}
	s.Late = slices.DeleteFunc(s.Late, func(q question) bool { return q.ID == id })
}

// adopt saves the result of a pairing. Another owner gets nothing of the one
// before. The same one keeps what waits, and the code message is the new floor.
func (s *state) adopt(o Owner) {
	if s.Owner == nil || s.Owner.Contact != o.Contact || s.Owner.Chat != o.Chat || s.Owner.Fingerprints != o.Fingerprints {
		*s = state{Avatar: s.Avatar} // it belongs to the account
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
		err = strict.Decode(b, &s)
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

var (
	errRunning = errors.New("another kali-delta works in this folder now")
	errActive  = errors.New("kali-delta run is active in this folder now. stop it first with kali-delta stop")
	errTwin    = errors.New("a copy of this folder runs on this computer now. two copies must never run at the same time: stop the other one, and delete the one that is old")
)

const (
	lockOfRun = "run"
	// A look holds the lock for a moment, and that must stop no bridge.
	lockTries = 4
	lockPause = 20 * time.Millisecond
)

func lockPath(dir string) string { return filepath.Join(dir, "lock") }

// lock keeps a second kali-delta out of the folder, until unlock.
func (f *Folder) lock(what string) (unlock func(), err error) {
	unlock, h, err := take(lockPath(f.dir), what)
	if err == nil && h.Held {
		err = errRunning
		if h.Bridge {
			err = errActive
		}
	}
	return unlock, err
}

// twinPath is the lock of the account. All folders of this user share it, because
// a copy of a folder has the same account and a lock of its own. It is named after
// the key of the bot.
func (f *Folder) twinPath(o Owner) string {
	sum := sha256.Sum256([]byte(o.Fingerprints[0]))
	return filepath.Join(f.shared, "account-"+hex.EncodeToString(sum[:8])+".lock")
}

// lockAccount keeps a copy of the folder from going online with the account.
func (f *Folder) lockAccount(o Owner) (unlock func(), err error) {
	if err = os.MkdirAll(f.shared, 0o700); err != nil {
		return nil, err
	}
	unlock, h, err := take(f.twinPath(o), lockOfRun)
	if err == nil && h.Held {
		err = errTwin
	}
	return unlock, err
}

// checkTwin says if a copy of the folder runs now.
func (f *Folder) checkTwin(o Owner) error {
	twin, err := holderOf(f.twinPath(o))
	if err != nil || !twin.Held {
		return err
	}
	if own, err := Running(f.dir); err != nil || own.PID == twin.PID {
		return err
	}
	return errTwin
}

// take locks a file until unlock. The kernel ends the lock of a process that
// dies. The one who has it writes what it does and its process id in the file.
// When another one has it, take returns that one and no error.
func take(path, what string) (unlock func(), other Holder, err error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- a name that this program made
	if err != nil {
		return nil, Holder{}, err
	}
	for try := 1; ; try++ {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) // #nosec G115 -- a small number
		if !errors.Is(err, syscall.EWOULDBLOCK) || try == lockTries {
			break
		}
		time.Sleep(lockPause)
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		other, err = readHolder(file)
	} else if err == nil {
		if err = file.Truncate(0); err == nil {
			_, err = file.WriteAt(fmt.Appendf(nil, "%s %d", what, os.Getpid()), 0)
		}
	}
	if err != nil || other.Held {
		_ = file.Close()
		return nil, other, err
	}
	return func() { release(file) }, other, nil
}

// release ends a lock. To close the file is not enough: a child that starts at
// this moment has a copy of it until it runs its program.
func release(file *os.File) {
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN) // #nosec G115 -- a small number
	_ = file.Close()
}

// Holder is the kali-delta that works in a folder.
type Holder struct {
	// Held is false when there is none.
	Held bool
	// Bridge is true for run and for the service, and false for the short work of
	// setup, pair and status.
	Bridge bool
	// PID is 0 for a version that did not write it.
	PID int
}

func readHolder(file *os.File) (Holder, error) {
	h := Holder{Held: true}
	b := make([]byte, 32)
	n, err := file.ReadAt(b, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return h, err
	}
	what, pid, _ := strings.Cut(string(b[:n]), " ")
	h.Bridge = what == lockOfRun
	if id, err := strconv.Atoi(pid); err == nil && id > 1 {
		h.PID = id
	}
	return h, nil
}

// Running says which kali-delta works in the folder. It needs no good
// configuration.
func Running(dir string) (Holder, error) { return holderOf(lockPath(dir)) }

// holderOf reads a lock file.
func holderOf(path string) (Holder, error) {
	file, err := os.Open(path) // #nosec G304 -- a name that this program made
	if errors.Is(err, fs.ErrNotExist) {
		return Holder{}, nil
	}
	if err != nil {
		return Holder{}, err
	}
	defer release(file)
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) // #nosec G115 -- a small number
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return readHolder(file)
	}
	return Holder{}, err
}
