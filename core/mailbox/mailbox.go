// Package mailbox has what each bridge does with its mailbox terminal in Orca:
// it finds the place for the next question, it keeps the record of the questions
// that were sent, and it finds out what became of one whose answer did not come by
// mail. What a bridge says about that, and when, is its own work.
package mailbox

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
)

// The longest time for one look at the mailbox and the chat, and for one look at
// all lost questions.
const lookTime = 30 * time.Second

// Target is what a bridge knows before it looks for the place of a question.
type Target struct {
	// Mailbox is the terminal that sent the last question, or "".
	Mailbox string
	// Workspace and Title are for a new terminal. MayMake allows one when the
	// mailbox is gone.
	Workspace, Title string
	MayMake          bool
	// MakeErr is what Orca said to the last try to make one.
	MakeErr error
	// Instead, when it is set, is called in place of making one.
	Instead func(context.Context) error
	// Bot and Chat are the ones of the configuration, and Chat can be
	// orca.NewChat. LastBot and LastChat got the last question.
	Bot, Chat, LastBot, LastChat string
}

// Place is where the next question goes, and the mailbox it comes from.
type Place struct {
	Mailbox, Chat string
	// Tried is true when the bridge asked Orca for a new mailbox, and MakeErr is
	// what Orca said.
	Tried   bool
	MakeErr error
	// Skipped is true when the mailbox is gone and Instead found no fault.
	Skipped bool
}

// Finder is the part of the orca client that Find uses.
type Finder interface {
	CheckTerminal(ctx context.Context, terminal string) error
	CreateTerminal(ctx context.Context, workspace, title string) (string, error)
	Chats(ctx context.Context, bot string) ([]orca.Chat, error)
}

// Find checks the mailbox and chooses the chat for the next question, which is
// never the bot's Home Chat. The place holds the mailbox to keep, also when Find
// returns an error.
func (t Target) Find(ctx context.Context, o Finder) (Place, error) {
	ctx, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()
	p := Place{Mailbox: t.Mailbox}
	err := error(orca.ErrClosed)
	if p.Mailbox != "" {
		err = o.CheckTerminal(ctx, p.Mailbox)
	}
	if orca.Gone(err) {
		switch {
		case t.Instead != nil:
			err = t.Instead(ctx)
			p.Skipped = err == nil
		case t.MayMake:
			p.Tried = true
			var made string
			if made, err = o.CreateTerminal(ctx, t.Workspace, t.Title); err == nil {
				p.Mailbox = made
			}
			p.MakeErr = err
		case t.MakeErr != nil:
			err = t.MakeErr // The last try says more than a mailbox that is not there.
		}
	}
	if err != nil {
		return p, err
	}
	chats, err := o.Chats(ctx, t.Bot)
	if err != nil {
		return p, err
	}
	if t.Chat != orca.NewChat {
		p.Chat = t.Chat
		return p, orca.CheckChat(p.Chat, chats)
	}
	// Orca closes quiet chats by itself; then the bridge starts another one.
	p.Chat = orca.NewChat
	if t.LastChat != "" && t.LastBot == t.Bot && orca.CheckChat(t.LastChat, chats) == nil {
		p.Chat = t.LastChat
	}
	return p, nil
}

// Asked is one time that Orca got a question: Orca's id for it, and the chat it
// went to.
type Asked struct{ ID, Chat string }

// Reader is the part of the orca client that ReadLost uses.
type Reader interface {
	All(ctx context.Context, terminal string) ([]orca.Message, error)
	Turns(ctx context.Context, chat string, questions ...string) (map[string]orca.Turn, error)
}

// ReadLost looks for answers to questions whose mailbox is gone: in the mail from
// before its end, and in the chats. One failure does not hide the other results,
// and one read that hangs ends after each, so it leaves time for the others. Each
// chat is read one time, because most questions share one. turns has no entry for
// a question whose chat could not be read.
func ReadLost(ctx context.Context, o Reader, each time.Duration, boxes []string, lost []Asked) (mail []orca.Message, turns map[string]orca.Turn, failed error) {
	ctx, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()
	for _, box := range boxes {
		one, done := context.WithTimeout(ctx, each)
		old, err := o.All(one, box)
		done()
		mail = append(mail, old...)
		if err != nil && !orca.Gone(err) {
			failed = err
		}
	}
	var chats []string
	ids := map[string][]string{}
	for _, q := range lost {
		if ids[q.Chat] == nil {
			chats = append(chats, q.Chat)
		}
		ids[q.Chat] = append(ids[q.Chat], q.ID)
	}
	turns = map[string]orca.Turn{}
	for _, chat := range chats {
		one, done := context.WithTimeout(ctx, each)
		found, err := o.Turns(one, chat, ids[chat]...)
		done()
		if err != nil {
			failed = err
		}
		maps.Copy(turns, found)
	}
	return mail, turns, failed
}

// Look is the state of the looks at a chat after a notice of Orca.
type Look struct {
	// Failed is true when the notice says that the turn failed.
	Failed bool

	next time.Time
	busy bool
	// idle is true when the last look found that the chat does not work.
	idle  bool
	fails int
}

// Begin reports whether it is time for a look, and then notes that it runs.
func (l *Look) Begin(now time.Time) bool {
	if l.busy || now.Before(l.next) {
		return false
	}
	l.busy = true
	return true
}

// End notes the result of a look. The bot has ended when two looks, with a pause,
// find that it does not work: a next turn can begin between them, and an answer
// that is on its way arrives. After an error the next look comes after backoff,
// which gets the number of errors in a row before this one.
func (l *Look) End(t orca.Turn, err error, now time.Time, pause time.Duration, backoff func(fails int) time.Duration) (ended bool, retry time.Duration) {
	wasIdle := l.idle
	l.busy, l.idle = false, err == nil && !t.Working
	if err != nil {
		retry = backoff(l.fails)
		l.fails++
		l.next = now.Add(retry)
		return false, retry
	}
	l.fails, l.next = 0, now.Add(pause)
	return l.idle && wasIdle, 0
}

// Unread has the lost questions whose answer the last look did not find, by their
// Orca id, with the time of the first such look in a row.
type Unread map[string]time.Time

// Keep forgets the questions that the present look does not name.
func (u Unread) Keep(ids []string) {
	maps.DeleteFunc(u, func(id string, _ time.Time) bool { return !slices.Contains(ids, id) })
}

// Stays notes one look, and reports whether the first one is at least a pause
// ago. Then it forgets the question.
func (u Unread) Stays(id string, now time.Time, pause time.Duration) bool {
	first, seen := u[id]
	if !seen {
		u[id] = now
	}
	if !seen || now.Sub(first) < pause {
		return false
	}
	delete(u, id)
	return true
}

// So many answered questions are in memory.
const maxAnswered = 100

// Answered has the newest questions that have their answer, to notice another
// reply. M is a bridge's id of a chat message. It is in memory only.
type Answered[M any] struct{ all []answered[M] }

type answered[M any] struct {
	message M
	mail    string
	asked   []Asked
	warned  bool
}

// Add notes that a question has its answer. mail is the id of the mail that had
// it, or "" when it was read in the chat. asked is each time that Orca got the
// question.
func (a *Answered[M]) Add(message M, mail string, asked ...Asked) {
	a.all = append(a.all[max(0, len(a.all)-maxAnswered+1):], answered[M]{message: message, mail: mail, asked: asked})
}

// Repeated reports whether m is a reply to a question that has its answer, and
// the message of that question. warn is true one time for each question, for a
// mail that is not the answer itself, which can be read again.
func (a *Answered[M]) Repeated(m orca.Message) (message M, repeated, warn bool) {
	for i := range a.all {
		q := &a.all[i]
		if !slices.ContainsFunc(q.asked, func(at Asked) bool { return orca.AnswerFor(m, at.ID, at.Chat) }) {
			continue
		}
		warn = m.ID != q.mail && !q.warned
		q.warned = q.warned || warn
		return q.message, true, warn
	}
	return message, false, false
}
