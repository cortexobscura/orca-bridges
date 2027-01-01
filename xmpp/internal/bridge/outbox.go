package bridge

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// The way back to the owners. A part counts as sent when the server answered a ping after
// it. When that did not come, the session ends. After the next login, which ends the old
// session also at the server, the archive says if the part is there.

const (
	sayPart    = "I do not know if my last answer arrived in full, and I will not send it again. All of it is in the chat in Orca."
	sayDropped = "Too many of my answers waited for the server, or for too long, so I dropped the oldest ones. All of them are in the chat in Orca."
	sayNoPost  = "The server did not take my last answer. It is in the chat in Orca."
)

const (
	// An answer waits so long for a server that cannot be reached.
	answerAge = 7 * 24 * time.Hour
	maxOutbox = 50
	// See maxQueueBytes.
	maxOutboxBytes = 1 << 20
	// How often a look for one part is tried after a clear no.
	maxRejects = 3
	// How often a part is sent that never arrives, such as one that the server takes for too
	// large. It ends the session each time.
	maxLost = 10
	// The server can still be at work on the old session for a moment, so a part is not
	// there only after this many looks. They count over more than one login, so somebody who
	// ends the session again and again cannot keep an answer back.
	looks   = 5
	lookGap = 500 * time.Millisecond
)

// outbox is what the bridge remembers about the way back. A restart may forget it.
type outbox struct {
	busy    bool
	after   time.Time
	rejects int
	// noes is how many looks did not find the part with the id sought.
	sought string
	noes   int
}

// post sends the next part of the first answer, or looks if it is there.
func (b *Bridge) post(ctx context.Context, now time.Time) error {
	s := b.store
	if b.out.busy || now.Before(b.out.after) || len(s.Outbox) == 0 {
		return nil
	}
	a := &s.Outbox[0]
	if a.Going {
		// No send runs, so the present login is newer than the one that sent it.
		b.look(ctx, *a)
		return nil
	}
	if a.Part == nil {
		_, rest := part(a.Text, maxPart)
		a.Part = &sending{ID: chat.ID(), Since: b.now(), Left: len(rest)}
	}
	text := a.Text[:max(0, len(a.Text)-a.Part.Left)]
	if blank(text) { // an app would show an empty message
		b.next(a)
		return b.save()
	}
	// The state says first that the part can be on its way. So after a kill the bridge
	// looks for it.
	a.Going = true
	if err := b.save(); err != nil {
		return err
	}
	b.out.busy = true
	session, id, to := b.net.s, a.Part.ID, a.Owner
	b.start(func() func() error {
		short, cancel := context.WithTimeout(ctx, chat.Patience(text))
		defer cancel()
		err := session.Send(short, to, id, text)
		return func() error {
			b.out.busy = false
			a := b.going(id)
			if a == nil {
				return nil
			}
			if err == nil {
				b.arrived(a)
				return b.save()
			}
			if ctx.Err() != nil {
				return nil // The next start looks for it.
			}
			b.log.Warn("the server did not say if it got a message", "message", a.N)
			return b.down(session, err)
		}
	})
	return nil
}

func (b *Bridge) going(id string) *answer {
	i := slices.IndexFunc(b.store.Outbox, func(a answer) bool { return a.Going && a.Part != nil && a.Part.ID == id })
	if i < 0 {
		return nil
	}
	return &b.store.Outbox[i]
}

// arrived goes on with the rest of an answer.
func (b *Bridge) arrived(a *answer) {
	b.out.rejects = 0
	b.saved(slog.LevelInfo, "sent", "message", a.N, "bytes_left", a.Part.Left)
	b.next(a)
}

func (b *Bridge) next(a *answer) {
	a.Text, a.Part, a.Going = a.Text[max(0, len(a.Text)-a.Part.Left):], nil, false
	if a.Text == "" {
		b.remove(a)
	}
}

func (b *Bridge) remove(a *answer) {
	for i := range b.store.Outbox {
		if &b.store.Outbox[i] == a {
			b.store.Outbox = slices.Delete(b.store.Outbox, i, i+1)
			return
		}
	}
}

// giveUp drops an answer, and tells the owner in its place. There is no word about a
// word of the bridge.
func (b *Bridge) giveUp(a *answer, say string) {
	b.out.rejects = 0
	b.saved(slog.LevelError, "an answer is dropped, and not sent again; it is in the chat in orca", "message", a.N, "note", a.Note)
	if a.Note {
		b.remove(a)
		return
	}
	*a = answer{N: a.N, Owner: a.Owner, Text: say, At: wall(time.Now()), Note: true}
}

// look asks the archive for a part whose fate is not known. Only looks that found nothing
// lead to a second try. An error never does.
func (b *Bridge) look(ctx context.Context, a answer) {
	b.out.busy = true
	session, sent, now := b.net.s, *a.Part, b.now()
	if b.out.sought != sent.ID {
		b.out.sought, b.out.noes = sent.ID, 0
	}
	noes := b.out.noes
	b.start(func() func() error {
		there, noes, err := find(ctx, session, a.Owner, sent, noes, now)
		return func() error {
			b.out.busy, b.out.noes = false, noes
			a := b.going(sent.ID)
			if a == nil || ctx.Err() != nil {
				return nil
			}
			switch {
			case errors.Is(err, errGone):
				b.giveUp(a, sayPart)
			case chat.Denied(err):
				b.log.Warn("the archive refuses a look for a message", "message", a.N, "error", err)
				b.out.after = time.Now().Add(b.backoff(b.out.rejects))
				if b.out.rejects++; b.out.rejects >= maxRejects {
					b.giveUp(a, sayPart)
				}
			case err != nil:
				return b.down(session, err)
			case there:
				b.saved(slog.LevelInfo, "the archive has the message, so it is not sent again", "message", a.N)
				b.arrived(a)
			default:
				a.Going, b.out.sought = false, ""
				if a.Part.Lost++; a.Part.Lost >= maxLost {
					b.giveUp(a, sayNoPost)
					break
				}
				b.saved(slog.LevelInfo, "the archive does not have the message, so it is sent again", "message", a.N)
			}
			return b.save()
		}
	})
}

// errGone says that the archive begins after the send, or that the clock of the server went
// back. So that the part is not there shows nothing.
var errGone = errors.New("the archive does not go back to the send")

// find looks until the part is there, or until there were enough looks that did not find it.
func find(ctx context.Context, s *chat.Session, to string, p sending, noes int, now time.Time) (bool, int, error) {
	ctx, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()
	for {
		there, err := s.Sent(ctx, to, p.ID, p.Since)
		if err != nil || there {
			return there, noes, err
		}
		if noes++; noes >= looks {
			first, err := s.First(ctx)
			if err == nil && (first.IsZero() || first.After(p.Since) || p.Since.After(now.Add(chat.Overlap))) {
				err = errGone
			}
			return false, noes, err
		}
		select {
		case <-ctx.Done():
			return false, noes, ctx.Err()
		case <-time.After(lookGap):
		}
	}
}

// expireAnswers drops what waited too long, and reports if there was any.
func (b *Bridge) expireAnswers(now time.Time) bool {
	s := b.store
	if b.out.busy {
		return false
	}
	dropped := 0
	for i := 0; i < len(s.Outbox); {
		if a := s.Outbox[i]; a.Text == sayDropped || wall(now).Sub(a.At) <= answerAge {
			i++
			continue
		}
		b.drop(i)
		dropped++
	}
	if dropped == 0 {
		return false
	}
	b.saved(slog.LevelError, "answers waited too long and are dropped; they are in the chat in orca", "count", dropped)
	return true
}

// drop takes an answer out. Its owner gets a word in its place, one for all that are dropped
// while it waits.
func (b *Bridge) drop(i int) {
	s, a := b.store, b.store.Outbox[i]
	told := slices.ContainsFunc(s.Outbox, func(o answer) bool { return o.Owner == a.Owner && o.Text == sayDropped })
	if a.Note || told {
		s.Outbox = slices.Delete(s.Outbox, i, i+1)
		return
	}
	s.Outbox[i] = answer{N: a.N, Owner: a.Owner, Text: sayDropped, At: wall(time.Now()), Note: true}
}

// unsent is how many bytes wait.
func (s *state) unsent() (size int) {
	for _, a := range s.Outbox {
		size += len(a.Text)
	}
	return size
}

// crowded says that the bot gets no new question for now, because half of the outbox is full.
// The rest is for late answers and for the words of the bridge.
func (b *Bridge) crowded() bool {
	return len(b.store.Outbox) >= maxOutbox/2 || b.store.unsent() >= maxOutboxBytes/2
}

// trimAnswers drops the oldest of what waits when it is too much for the state file: first
// the words of the bridge, then answers. The one on its way stays, because the bridge must
// know what became of it, and so does sayDropped.
func (b *Bridge) trimAnswers() {
	s, dropped := b.store, 0
	tooMuch := func() bool { return len(s.Outbox) > maxOutbox || s.unsent() > maxOutboxBytes }
	for _, notes := range []bool{true, false} {
		for i := 0; i < len(s.Outbox) && tooMuch(); {
			if a := s.Outbox[i]; a.Part != nil || a.Note != notes || a.Text == sayDropped {
				i++
				continue
			}
			b.drop(i)
			dropped++
		}
	}
	if dropped > 0 {
		b.saved(slog.LevelError, "too many answers wait, and the oldest are dropped; they are in the chat in orca", "count", dropped)
	}
}
