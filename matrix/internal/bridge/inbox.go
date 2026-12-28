package bridge

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

const (
	// The owner must send an older message again.
	messageAge = 24 * time.Hour
	// A message whose key is missing holds the later ones for holdTime, and is given
	// up after keyTime.
	holdTime = 30 * time.Second
	keyTime  = 10 * time.Minute
	// maxWaiting is how many of them there can be. A homeserver can make them up.
	maxWaiting = 50
	// The homeserver can also make up events that nobody can read, so the owner
	// hears of them one time in unreadEach.
	unreadEach = 10 * time.Minute
	// maxDevices is how many refused devices the owner hears of.
	maxDevices = 20
	// maxLeave is how many rooms the bot remembers to leave.
	maxLeave = 100

	received = "👀"
)

// What the bridge itself says to the owner.
const (
	sayTextOnly = "I can read text only. Please send it as text."
	sayOld      = "Some of your messages are more than a day old, so I did not use them. This is the last one. Please send again what you still need."
	sayUnread   = "I could not read one or more of your messages. Please send them again. If this happens again, your client may not trust my device."
	sayLost     = "I was away for a long time, and could not read all that you wrote. Please send again what I did not mark with " + received + "."
	sayThird    = "This room is not for the two of us alone any more: somebody else is in it or was invited, or it is not encrypted. I take no messages and give no answers until that is over. Please send your messages again then."
	sayUnsigned = "I did not use a message from one of your devices, because you have not verified this device. Please verify it in your client, and then send the message again."
	sayRemoved  = "I did not use a message from a device that was removed from your account before. If it is yours, log it out and in again, verify it, and then send the message again."
	sayClosed   = "I did not use a message from a device that was in this room before the pairing, because I cannot tell its old messages from its new ones. Please write from the device that sent the word of the pairing, or pair again in a new chat."
	sayBack     = "A message of yours was changed or deleted before the bot got it. I left it out, with what you wrote within seconds of it. Please write again what you still need."
)

// take decides about all that is in one batch, and saves that in one write. The
// token is saved after it, so the same batch can come again. Everything that can
// fail and be right the next time comes before the first change of the state.
func (b *Bridge) take(ctx context.Context, batch matrix.Batch) error {
	alone := !b.state.Quiet
	if !b.looked || batch.Room {
		var err error
		if alone, err = b.home.Alone(ctx); err != nil {
			return err
		}
		b.looked = true
	}
	s, now := &b.state, b.now()
	was := s.Quiet
	if s.Quiet == alone {
		s.Quiet, b.changed = !alone, true
		b.log.Warn("who is in the room has changed", "only_the_owner", alone)
		if s.Quiet {
			s.tell("", now, sayThird)
		}
	}
	if batch.Lost {
		b.log.Warn("a gap could not be read")
		s.tell("", now, sayLost)
		b.changed = true
	}
	events := slices.Clone(batch.Refused)
	for _, m := range batch.Messages {
		events = append(events, matrix.Refusal{Message: m})
	}
	slices.SortStableFunc(events, func(a, b matrix.Refusal) int { return cmp.Compare(a.Order, b.Order) })
	for _, e := range events {
		s.Order++
		// the owner knows that nothing is taken until the room is theirs alone again.
		s.Quiet = !alone || was && e.Order < batch.RoomAt
		b.decide(e, s.Order, now)
	}
	s.Quiet = !alone
	for _, event := range batch.Deleted {
		b.takeBack(event, now)
	}
	for _, i := range batch.Invites {
		// the bridge joins no room. the homeserver does not tell of an invite again.
		if i.Room != s.Pairing.Room && len(s.Leave) < maxLeave && !slices.Contains(s.Leave, i.Room) {
			b.log.Info("an invite will be refused")
			s.mustLeave(i.Room)
			b.leaving, b.changed = true, true
		}
	}
	return b.commit()
}

// decide says what becomes of one event. order is its place among all events.
func (b *Bridge) decide(e matrix.Refusal, order int, now time.Time) {
	s := &b.state
	switch e.Reason {
	case matrix.NoKey, matrix.NotDirect:
		b.await(e, order, now)
		return
	case matrix.NotReadable:
		b.unread(e.Event, now)
		return
	}
	if !e.Reason.Placed() {
		b.log.Debug("event ignored", "reason", e.Reason)
		return
	}
	if m := s.mark(e.Session); m != nil && m.Closed {
		b.log.Info("message ignored", "event", e.Event, "reason", "its session is from before the pairing")
		if !m.Told {
			m.Told, b.changed = true, true
			s.tell(e.Event, now, sayClosed)
		}
		return
	}
	if !s.isNew(e.Session, e.Index) {
		b.log.Debug("event known", "event", e.Event)
		return
	}
	b.changed = true
	refused := e.Reason != "" && e.Reason != matrix.NotText
	s.handle(e.Session, e.Index, refused)
	switch {
	case refused:
		b.log.Warn("message refused", "event", e.Event, "reason", e.Reason)
		if e.Key != "" && !slices.Contains(s.Devices, e.Key) && len(s.Devices) < maxDevices {
			s.Devices = append(s.Devices, e.Key)
			say := sayUnsigned
			if e.Reason == matrix.Removed {
				say = sayRemoved
			}
			s.tell(e.Event, now, say)
		}
	case e.Edits != "":
		b.takeBack(e.Edits, now)
	case s.Quiet:
		b.log.Info("message ignored", "event", e.Event, "reason", "the room is not for the owner and the bot alone")
	case e.Reason == matrix.NotText:
		if e.Content {
			s.tell(e.Event, now, sayTextOnly)
		}
	case now.Sub(e.Time) > messageAge:
		b.old(e.Event, now)
	case strings.TrimSpace(e.Text) == "":
		s.tell(e.Event, now, sayTextOnly)
	default:
		at, _ := slices.BinarySearchFunc(s.Queue, order, func(m message, o int) int { return cmp.Compare(m.Order, o) })
		s.Queue = slices.Insert(s.Queue, at, message{
			Event: e.Event, Text: strings.TrimSpace(e.Text), Sent: e.Time.UTC(), Got: now, Order: order,
		})
		s.LastMessage = now
		s.react(e.Event, now, received)
		b.log.Info("message taken", "event", e.Event)
	}
}

// old names the newest of the messages that waited for too long.
func (b *Bridge) old(event string, now time.Time) {
	s := &b.state
	s.Outbox = slices.DeleteFunc(s.Outbox, func(i item) bool { return i.Text == sayOld })
	s.tell(event, now, sayOld)
	b.log.Info("message ignored", "event", event, "reason", "it is more than a day old")
}

// await notes an event whose key is not there.
func (b *Bridge) await(e matrix.Refusal, order int, now time.Time) {
	s := &b.state
	switch {
	case !s.isNew(e.Session, e.Index) ||
		slices.ContainsFunc(s.Waiting, func(w waiting) bool { return w.Event == e.Event }):
		return
	case s.Quiet:
		s.handle(e.Session, e.Index, true)
	case len(s.Waiting) >= maxWaiting:
		s.handle(e.Session, e.Index, true)
		b.unread(e.Event, now)
	default:
		s.Waiting = append(s.Waiting, waiting{e.Event, e.Session, e.Index, order, now})
		b.log.Info("a message waits for its key", "event", e.Event)
	}
	b.changed = true
}

// unread tells the owner of a message that nobody can read.
func (b *Bridge) unread(event string, now time.Time) {
	s := &b.state
	b.log.Warn("a message could not be read", "event", event)
	if since := now.Sub(s.Unread); since >= 0 && since < unreadEach {
		return
	}
	s.Unread, b.changed = now, true
	s.tell(event, now, sayUnread)
}

// takeBack notes that the owner changed or deleted an event. One that the bot has
// already stays as it is, and the new text is never used.
func (b *Bridge) takeBack(event string, now time.Time) {
	s := &b.state
	for i := range s.Queue {
		if s.Queue[i].Event == event && !s.Queue[i].Back {
			s.Queue[i].Back, b.changed = true, true
		}
	}
	if s.forget(event) {
		b.log.Info("a message was changed or deleted while it waited for its key", "event", event)
		s.tell("", now, sayBack)
		b.changed = true
	}
}

// forget ends the wait for a key. The event is handled.
func (s *state) forget(event string) bool {
	i := slices.IndexFunc(s.Waiting, func(w waiting) bool { return w.Event == event })
	if i < 0 {
		return false
	}
	w := s.Waiting[i]
	s.handle(w.Session, w.Index, true)
	s.Waiting = slices.Delete(s.Waiting, i, i+1)
	return true
}

// retry looks at the messages that wait for a key, when the key is there now. The
// key is on the disk before that, so a kill at any place leaves the message here or
// in the queue, and not in both.
func (b *Bridge) retry(ctx context.Context) error {
	s := &b.state
	for _, w := range slices.Clone(s.Waiting) {
		now := b.now()
		if now.Sub(w.Got) >= keyTime {
			b.giveUp(w, now)
			continue
		}
		there, err := b.home.HasKey(ctx, w.Session)
		if err != nil {
			return err
		}
		if !there || now.Sub(b.tried[w.Event]) < holdTime {
			continue
		}
		b.tried[w.Event] = now
		e, err := b.home.Read(ctx, w.Event)
		if errors.Is(err, matrix.ErrStore) || errors.Is(err, matrix.ErrToken) || ctx.Err() != nil {
			return err
		}
		if err != nil {
			b.log.Warn("a waiting message could not be asked for", "event", w.Event, "reason", matrix.Why(err))
			continue
		}
		switch e.Reason {
		case matrix.NoKey, matrix.NotDirect:
			continue
		case matrix.Deleted:
			b.takeBack(w.Event, now)
		default:
			s.Waiting = slices.DeleteFunc(s.Waiting, func(o waiting) bool { return o.Event == w.Event })
			b.changed = true
			b.decide(e, w.Order, now)
		}
	}
	for event := range b.tried {
		if !slices.ContainsFunc(s.Waiting, func(w waiting) bool { return w.Event == event }) {
			delete(b.tried, event)
		}
	}
	return nil
}

func (b *Bridge) giveUp(w waiting, now time.Time) {
	s := &b.state
	s.forget(w.Event)
	b.changed = true
	if i := slices.IndexFunc(s.Queue, func(m message) bool { return m.Order > w.Order }); i >= 0 {
		s.Queue[i].Missing = true
	}
	b.unread(w.Event, now)
}

// expire ends the wait of messages that are too old for the bot.
func (b *Bridge) expire(now time.Time) {
	s := &b.state
	s.Queue = slices.DeleteFunc(s.Queue, func(m message) bool {
		if now.Sub(m.Got) <= messageAge {
			return false
		}
		s.unreact(m.Event)
		b.old(m.Event, now)
		b.changed = true
		return true
	})
}
