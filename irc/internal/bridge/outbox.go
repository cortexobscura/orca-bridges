package bridge

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/cortexobscura/orca-bridges/irc/internal/chat"
	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
)

// The way back to the owners. A message counts as sent when the server answered with
// the message itself. When that answer did not come, the history of the server says
// if the message arrived.

const (
	sayPart   = "I do not know if my last answer arrived in full, and I will not send it again. All of it is in the chat in Orca."
	sayNoPost = "The server did not take my last answer. It is in the chat in Orca."
)

const (
	// An answer waits so long for an owner who is away.
	answerAge = 7 * 24 * time.Hour
	maxOutbox = 50
	// See maxQueueBytes.
	maxOutboxBytes = 1 << 20
	// The server says at once when an owner is back, see MONITOR. In case that this
	// line gets lost, there is also a slow try.
	awayWait = 10 * time.Minute
	// lookWait is the time that the server gets for what was on its way.
	lookWait = 15 * time.Second
	// The clock of the server can be a little off from what the bridge thinks.
	lookBack = 5 * time.Minute
	// How often one message, or one look for it, is tried after a clear no.
	maxRejects = 3
)

// outbox is what the bridge remembers about the way back. A restart may forget it.
type outbox struct {
	busy    bool
	after   time.Time
	rejects int
	// away has the owners who were not there and the channels that the bot was not in,
	// by the lower case of their name, with the time of the next try.
	away map[string]time.Time
	// back has those who came back during the present send, in the same case.
	back map[string]bool
}

// back is for an owner who is there again. The server can say so before the bridge
// handles that a send found them away.
func (b *Bridge) back(owner string) {
	b.out.back[mail.Lower(owner)] = true
	delete(b.out.away, mail.Lower(owner))
}

// post sends the first answer whose owner is there, or looks if it arrived. An owner
// who is away does not keep the others waiting.
func (b *Bridge) post(ctx context.Context) error {
	now := time.Now()
	if b.out.busy || !b.in.online || now.Before(b.out.after) {
		return nil
	}
	i := slices.IndexFunc(b.store.Outbox, func(a answer) bool { return !now.Before(b.out.away[mail.Lower(a.to().target())]) })
	if i < 0 {
		return nil
	}
	a := &b.store.Outbox[i]
	if a.Going != nil {
		b.look(ctx, *a)
		return nil
	}
	limits, err := b.room.Limits(a.to().target())
	if err != nil {
		return nil // The connection has just ended.
	}
	pieces, left := first(a.Text, limits)
	if len(pieces) == 0 {
		b.store.Outbox = slices.Delete(b.store.Outbox, i, i+1)
		return b.save()
	}
	// The state says first that the message can be on its way. So after a kill the
	// bridge looks for it.
	n, owner, ref := a.N, a.to().target(), rand.Text()
	a.Going = &going{Ref: ref, Left: left, At: wall(now), Since: b.room.Now()}
	if err := b.save(); err != nil {
		return err
	}
	b.out.busy = true
	clear(b.out.back)
	b.start(func() func() error {
		err := b.room.Send(ctx, owner, ref, pieces)
		return func() error {
			b.out.busy = false
			a := b.going(ref)
			if a == nil {
				return nil
			}
			switch {
			case err == nil:
				b.arrived(a)
			case errors.Is(err, chat.ErrOffline):
				a.Going = nil
				b.out.after = time.Now().Add(b.retryMin)
			case errors.Is(err, chat.ErrAway) && b.out.back[mail.Lower(owner)]:
				a.Going = nil
				b.out.after = time.Now().Add(b.retryMin)
			case errors.Is(err, chat.ErrAway):
				b.saved(slog.LevelInfo, "the owner is away or the bot is not in the channel, and the answer waits", "message", n)
				a.Going = nil
				b.out.away[mail.Lower(owner)] = time.Now().Add(b.awayWait)
			case errors.Is(err, chat.ErrRefused):
				a.Going = nil
				b.rejected(a, err, sayNoPost)
			default:
				b.log.Warn("the server did not say if it got a message", "message", n, "error", err)
			}
			return b.save()
		}
	})
	return nil
}

func (b *Bridge) going(ref string) *answer {
	i := slices.IndexFunc(b.store.Outbox, func(a answer) bool { return a.Going != nil && a.Going.Ref == ref })
	if i < 0 {
		return nil
	}
	return &b.store.Outbox[i]
}

// arrived goes on with the rest of an answer.
func (b *Bridge) arrived(a *answer) {
	b.out.rejects = 0
	a.Text, a.Going = a.Text[max(0, len(a.Text)-a.Going.Left):], nil
	b.saved(slog.LevelInfo, "sent", "message", a.N, "bytes_left", len(a.Text))
	if a.Text == "" {
		b.remove(a)
	}
}

func (b *Bridge) remove(a *answer) {
	all := b.store.Outbox
	i := slices.IndexFunc(all, func(one answer) bool { return one == *a })
	b.store.Outbox = slices.Delete(all, i, i+1)
}

// rejected tries again some times, and then gives the answer up.
func (b *Bridge) rejected(a *answer, err error, say string) {
	b.log.Warn("the server refused a message or a look for it", "message", a.N, "error", err)
	b.out.after = time.Now().Add(b.backoff(b.out.rejects))
	if b.out.rejects++; b.out.rejects < maxRejects {
		return
	}
	b.out.rejects = 0
	b.saved(slog.LevelError, "an answer is dropped, and not sent again; it is in the chat in orca", "message", a.N, "bytes_left", len(a.Text), "note", a.Note)
	if a.Note {
		b.remove(a)
		return
	}
	*a = answer{N: a.N, Owner: a.Owner, Channel: a.Channel, Text: a.to().words(say), At: wall(time.Now()), Note: true}
}

// look asks the history if a message arrived whose echo did not come.
func (b *Bridge) look(ctx context.Context, a answer) {
	if left := b.lookWait - time.Since(a.Going.At); left > 0 && left <= b.lookWait {
		b.out.after = time.Now().Add(left)
		return
	}
	ref := a.Going.Ref
	none := b.store.Link.History == chat.NoHistory
	b.out.busy = true
	b.start(func() func() error {
		var found bool
		err := error(chat.ErrRefused)
		if !none {
			found, err = b.room.Find(ctx, a.to().target(), ref, a.Going.Since.Add(-lookBack))
		}
		return func() error {
			b.out.busy = false
			a := b.going(ref)
			if a == nil || ctx.Err() != nil {
				return nil
			}
			switch {
			case err == nil && found:
				b.saved(slog.LevelInfo, "the history has the message, so it is not sent again", "message", a.N)
				b.arrived(a)
			case err == nil:
				b.saved(slog.LevelInfo, "the history does not have the message, so it is sent again", "message", a.N)
				a.Going = nil
			case errors.Is(err, chat.ErrRefused):
				b.rejected(a, err, sayPart)
			default:
				b.out.after = time.Now().Add(b.backoff(1))
			}
			return b.save()
		}
	})
}

// expireAnswers drops what waited too long, and reports if there was any.
func (b *Bridge) expireAnswers(now time.Time) bool {
	s := b.store
	n := len(s.Outbox)
	if b.out.busy {
		return false
	}
	s.Outbox = slices.DeleteFunc(s.Outbox, func(a answer) bool { return now.Round(0).Sub(a.At) > answerAge })
	if len(s.Outbox) == n {
		return false
	}
	b.saved(slog.LevelError, "answers waited too long for an owner and are dropped; they are in the chat in orca", "count", n-len(s.Outbox))
	return true
}

// trimAnswers drops the oldest answers when too many wait for the state file. The ones
// on their way stay, because the bridge must know what became of them.
func (b *Bridge) trimAnswers() {
	s := b.store
	size := 0
	for _, a := range s.Outbox {
		size += len(a.Text)
	}
	n := len(s.Outbox)
	for i := 0; i < len(s.Outbox) && (len(s.Outbox) > maxOutbox || size > maxOutboxBytes); {
		if s.Outbox[i].Going != nil {
			i++
			continue
		}
		size -= len(s.Outbox[i].Text)
		s.Outbox = slices.Delete(s.Outbox, i, i+1)
	}
	if len(s.Outbox) < n {
		b.saved(slog.LevelError, "too many answers wait, and the oldest are dropped; they are in the chat in orca", "count", n-len(s.Outbox))
	}
}
