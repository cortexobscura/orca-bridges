package bridge

import (
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

const stateFile = "state.json"

// state is state.json, the record of the bridge. One write of it has all that a
// batch of the homeserver decides.
type state struct {
	Pairing *pairing `json:"pairing"` // nil before the first one
	// Leave has the rooms that the bot must leave, and the invites that it must
	// refuse. An invite is in it before the bot does anything with it, and until the
	// pairing is saved. So a kill leaves no room and no invite behind.
	Leave []string `json:"leave,omitempty"`

	// Sessions says which texts of the owner were handled. See mark.
	Sessions []mark `json:"sessions,omitempty"`
	// Order counts the events that came, and gives each its place in the room.
	Order int `json:"order,omitempty"`
	// Waiting has the events whose key is not there, Queue the messages for the bot
	// and Outbox the texts for the owner.
	Waiting []waiting `json:"waiting,omitempty"`
	Queue   []message `json:"queue,omitempty"`
	Outbox  []item    `json:"outbox,omitempty"`
	// Quiet is true while the room is not for the owner and the bot alone.
	Quiet bool `json:"quiet,omitempty"`
	// Replaced is true when the owner knows that there is a newer room for this one.
	Replaced bool `json:"replaced,omitempty"`
	// Full says that there were too many events that the bot could not read, see
	// maxForeign. Then only the sessions of the record count.
	Full bool `json:"full,omitempty"`
	// Devices has the keys of the refused devices that the owner knows of.
	Devices []string `json:"devices,omitempty"`
	// Unread is when the owner last heard of a message that nobody can read.
	Unread time.Time `json:"unread,omitzero"`
	// Owed is the last such event since then, of which the owner did not hear yet.
	Owed *string `json:"owed,omitempty"`

	// Open is the question that waits for an answer, and Late has those that waited
	// for too long. Their answer still counts for a day.
	Open *question  `json:"open,omitempty"`
	Late []question `json:"late,omitempty"`
	// Outage is there while Orca cannot be reached and a message waits for it.
	Outage *outage `json:"outage,omitempty"`
	// MailWarned is true when the owner knows that the answers cannot be read.
	MailWarned bool `json:"mail_warned,omitempty"`
	// Mailbox is the terminal that the bridge made, for this setting of the
	// configuration.
	Mailbox    string `json:"mailbox,omitempty"`
	MailboxFor string `json:"mailbox_for,omitempty"`
	// Bot and Chat got the last question.
	Bot  string `json:"bot,omitempty"`
	Chat string `json:"chat,omitempty"`

	// The rest is for the status. Away is since when the homeserver gives no answer.
	Away        time.Time `json:"away,omitzero"`
	LastMessage time.Time `json:"last_message,omitzero"`
	LastSent    time.Time `json:"last_sent,omitzero"`
}

// question is one time that the bot was asked.
type question struct {
	mailbox.Question
	// Reply is the last message in it, which the answer goes to.
	Reply string `json:"reply"`
	// Messages is empty from the moment on that Orca has the question.
	Messages []message `json:"messages,omitempty"`
}

type outage struct {
	Since time.Time `json:"since"`
	// Told is true when the owner knows that Orca does not run, and Warned when
	// they know of another fault.
	Told   bool `json:"told,omitempty"`
	Warned bool `json:"warned,omitempty"`
}

// mark is the record of one session of the encryption. A session belongs to one
// device, and its index goes up with each event that the device writes. The
// homeserver can change neither of the two. So the record needs no name of an event
// and no time, and an old text never comes back as a new one. A session is never
// forgotten, or its texts would be new again. There is a new one after about 100
// texts or a week.
type mark struct {
	Session string `json:"session"`
	// From is the first index that can be new. Seen has the handled ones after it.
	From uint   `json:"from,omitempty"`
	Seen []uint `json:"seen,omitempty"`
	// Closed is a session from before the pairing, in which the bot cannot tell an
	// old text from a new one. Told is true when the owner knows that.
	Closed bool `json:"closed,omitempty"`
	Told   bool `json:"told,omitempty"`
	// Foreign is a session with refused events alone, or with events that were given
	// up. The homeserver can make up as many as it likes.
	Foreign bool `json:"foreign,omitempty"`
}

// waiting is an event of the owner that cannot be read yet.
type waiting struct {
	Event   string    `json:"event"`
	Session string    `json:"session"`
	Index   uint      `json:"index"`
	Order   int       `json:"order"`
	Sent    time.Time `json:"sent"`
	Got     time.Time `json:"got"`
}

// message is a text of the owner that waits for the bot.
type message struct {
	Event string    `json:"event"`
	Text  string    `json:"text"`
	Sent  time.Time `json:"sent"` // as the homeserver says
	Got   time.Time `json:"got"`
	Order int       `json:"order"`
	// Missing says that a message before it could not be read.
	Missing bool `json:"missing,omitempty"`
	// Back is true when the owner changed or deleted it.
	Back bool `json:"back,omitempty"`
}

// item is a text or a reaction for the owner. Key is the transaction ID, which is
// saved here before the first try to send it.
type item struct {
	Key   string    `json:"key"`
	Text  string    `json:"text"`
	Reply string    `json:"reply,omitempty"` // the event that it answers
	React bool      `json:"react,omitempty"` // Text is an emoji
	Note  bool      `json:"note,omitempty"`  // it is from the bridge, and not from the bot
	At    time.Time `json:"at"`
}

const (
	// keepSeen is how many texts can come out of their order in one session.
	keepSeen = 100
	// maxForeign is how many foreign sessions the record can have. None of them is
	// ever forgotten: its event could come back later with its key, as a second copy
	// of what the owner has sent again since. When they are too many, no session is
	// new any more, and the owner must pair again. An honest homeserver does not get
	// there: that takes so many sessions whose key never came.
	maxForeign = 1000
)

func (s *state) mark(session string) *mark {
	for i := range s.Sessions {
		if s.Sessions[i].Session == session {
			return &s.Sessions[i]
		}
	}
	return nil
}

// isNew reports whether the event at this place was not handled yet.
func (s *state) isNew(session string, index uint) bool {
	m := s.mark(session)
	if m == nil {
		return !s.Full
	}
	return !m.Closed && index >= m.From && !slices.Contains(m.Seen, index)
}

// handle notes that the event at this place needs nothing more. foreign says that
// it was refused.
func (s *state) handle(session string, index uint, foreign bool) {
	if !s.isNew(session, index) {
		return
	}
	m := s.mark(session)
	if m == nil {
		if foreign && s.foreign() >= maxForeign {
			s.Full = true
			return
		}
		s.Sessions = append(s.Sessions, mark{Session: session, Foreign: foreign})
		m = &s.Sessions[len(s.Sessions)-1]
	}
	m.Foreign = m.Foreign && foreign
	at, _ := slices.BinarySearch(m.Seen, index)
	m.Seen = slices.Insert(m.Seen, at, index)
	for len(m.Seen) > 0 && (m.Seen[0] == m.From || len(m.Seen) > keepSeen) {
		m.From, m.Seen = m.Seen[0]+1, m.Seen[1:]
	}
}

func (s *state) foreign() (n int) {
	for _, m := range s.Sessions {
		if m.Foreign {
			n++
		}
	}
	return n
}

// floor makes the record of a new pairing. The word came at this place, so what the
// same device wrote up to then is old. Of each other session whose key is there,
// nobody can tell what is old. The room is new, so an honest homeserver has few.
func (s *state) floor(sessions []string, word string, index uint) error {
	if len(sessions) > maxForeign {
		return errors.New("the bot got too many keys for this room. open a new chat with the bot, and try again")
	}
	s.Sessions = []mark{{Session: word, From: index + 1}}
	for _, one := range sessions {
		if one != word {
			s.Sessions = append(s.Sessions, mark{Session: one, Closed: true})
		}
	}
	return nil
}

// tell puts a word of the bridge into the outbox. The same text one time is enough
// while it waits.
func (s *state) tell(reply string, now time.Time, text string) {
	if !slices.ContainsFunc(s.Outbox, func(i item) bool { return i.Note && i.Text == text }) {
		s.note(reply, now, text)
	}
}

// note is tell for a word about one question. Each of them counts.
func (s *state) note(reply string, now time.Time, text string) {
	s.Outbox = append(s.Outbox, item{Key: rand.Text(), Text: text, Reply: reply, Note: true, At: now})
}

// answer puts the parts of an answer into the outbox. The first one names the
// message that it answers.
func (s *state) answer(reply string, now time.Time, parts ...string) {
	for _, part := range parts {
		s.Outbox = append(s.Outbox, item{Key: rand.Text(), Text: part, Reply: reply, At: now})
		reply = ""
	}
}

func (s *state) asked() []question        { return mailbox.Sent(s.Open, s.Late) }
func (s *state) find(id string) *question { return mailbox.Find(id, s.Open, s.Late) }
func (s *state) done(id string)           { mailbox.Settle(id, &s.Open, &s.Late) }

// enqueue puts a message at its place among the others.
func (s *state) enqueue(m message) {
	at, _ := slices.BinarySearchFunc(s.Queue, m.Order, func(m message, o int) int { return cmp.Compare(m.Order, o) })
	s.Queue = slices.Insert(s.Queue, at, m)
}

func (s *state) react(event string, now time.Time, emoji string) {
	s.Outbox = append(s.Outbox, item{Key: rand.Text(), Text: emoji, Reply: event, React: true, At: now})
}

func (s *state) unreact(event string) {
	s.Outbox = slices.DeleteFunc(s.Outbox, func(i item) bool { return i.React && i.Reply == event })
}

type pairing struct {
	matrix.Pairing
	// BotKey is the master key that the bot had. With another one, the bot has
	// not signed the owner, and the owner has not seen the bot.
	BotKey string    `json:"bot_key"`
	At     time.Time `json:"paired_at"`
}

func (f *Folder) loadState() (s state, err error) {
	b, found, err := statefile.Read(filepath.Join(f.dir, stateFile), stateFile)
	if err == nil && !found {
		return s, nil
	}
	if err == nil {
		err = strict.Decode(b, &s)
	}
	if p := s.Pairing; err == nil && p != nil && (p.Room == "" || p.Owner == "" || p.MasterKey == "" || p.BotKey == "") {
		err = errors.New("the pairing is not complete")
	}
	if err != nil {
		return state{}, fmt.Errorf("state.json: %w", err)
	}
	return s, nil
}

func (f *Folder) saveState(s state) error {
	return statefile.Writer{Sync: (*os.File).Sync, AllErrors: true}.Save(filepath.Join(f.dir, stateFile), s)
}

// mustLeave notes a room in the state.
func (s *state) mustLeave(room string) {
	if !slices.Contains(s.Leave, room) {
		s.Leave = append(slices.Clone(s.Leave), room)
	}
}

func (s *state) stays(room string) {
	s.Leave = slices.DeleteFunc(slices.Clone(s.Leave), func(r string) bool { return r == room })
}
