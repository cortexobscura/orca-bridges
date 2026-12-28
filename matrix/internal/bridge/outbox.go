package bridge

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

const (
	// sendGap is the pause between two events, for the limits of a homeserver.
	sendGap = 2 * time.Second
	// deviceGap is the time between two tries when the owner has no device that can
	// read an answer. Only a sync can change that.
	deviceGap = 10 * time.Second
	// outboxAge is how long something waits for the owner.
	outboxAge = 24 * time.Hour
)

const (
	sayNotTaken = "The homeserver did not take an answer of the bot, so you do not have it. It is in the chat of the bot in Orca. Please ask again if you need it here."
	sayLapsed   = "I could not write to you for more than a day, and something that I had for you is too old now. It can have been an answer of the bot, which is in its chat in Orca. Please ask again if you need it."
)

// send gives the owner the oldest thing in the outbox. Its transaction ID was saved
// before the first try, so the homeserver knows a second one, and the owner does not
// get it two times.
//
// The bot asks who is in the room right before. Somebody can still come between that
// answer and the send. They see that the bot wrote, and a reaction, but no text: the
// key goes to the devices of the owner alone.
func (b *Bridge) send(ctx context.Context) error {
	s, now := &b.state, b.now()
	if len(s.Outbox) == 0 || s.Quiet || !b.current || now.Before(b.homeAfter) {
		return nil
	}
	if now.Before(b.sendAfter) {
		b.at(b.sendAfter)
		return nil
	}
	i := s.Outbox[0]
	alone, err := b.home.Alone(ctx)
	if err == nil && !alone {
		// the next batches say when it is over.
		b.log.Warn("nothing goes out, because the room is not for the owner and the bot alone")
		s.Quiet, b.changed, b.looked = true, true, false
		return b.commit()
	}
	if err == nil {
		_, err = b.home.Put(ctx, i.Key, i.out())
	}
	if fatal := b.fatal(err); fatal != nil {
		return fatal
	}
	now = b.now()
	switch {
	case err == nil:
		b.sendAfter, b.sendFails = now.Add(sendGap), 0
		if s.LastSent = now; !i.React {
			b.log.Info("sent", "parts_left", len(s.Outbox)-1, "answers", i.Reply)
		}
	case ctx.Err() != nil:
		return nil // the next start sends it again, with the same ID
	case errors.Is(err, matrix.ErrRefused):
		b.log.Error("the homeserver refused an event for good", "answers", i.Reply, "reason", matrix.Why(err))
		b.sendAfter = now.Add(sendGap)
		if !i.React && !i.Note {
			s.note(i.Reply, now, sayNotTaken)
		}
	default:
		wait := max(backoff(b.sendFails), sendGap, matrix.Wait(err))
		if matrix.NeedsSync(err) {
			wait = deviceGap
		}
		if b.sendFails++; b.sendFails == 1 {
			b.log.Warn("a text for the owner waits", "reason", matrix.Why(err), "retry_in", wait)
		}
		b.sendAfter = now.Add(wait)
		b.at(b.sendAfter)
		return nil
	}
	s.Outbox, b.changed = slices.Clone(s.Outbox[1:]), true
	if len(s.Outbox) > 0 {
		b.at(b.sendAfter)
	}
	return b.commit()
}

func (i item) out() matrix.Out {
	o := matrix.Out{Text: i.Text, Note: i.Note, Reply: i.Reply, React: i.React}
	if i.Note {
		o.Text = ownMark + i.Text
	}
	return o
}

// lapse drops what waited for more than a day. The owner hears of it one time, when
// something can go out again.
func (b *Bridge) lapse(now time.Time) {
	s, lost := &b.state, 0
	s.Outbox = slices.DeleteFunc(s.Outbox, func(i item) bool {
		old := now.Sub(i.At) > outboxAge && i.Text != sayLapsed
		if old && !i.React {
			lost++
		}
		b.changed = b.changed || old
		return old
	})
	if lost > 0 {
		b.log.Error("texts for the owner waited for more than a day, and are dropped", "count", lost)
		s.tell("", now, sayLapsed)
	}
}
