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
	sayUnread   = "I could not read one or more of your messages. Please send them again. If this happens again, your client may not trust my device, or you have not verified the device that you write from."
	sayFull     = "I got so many messages that I could not read that I cannot tell old ones from new ones any more. I may leave out what you write from now on. Please pair again, in a new chat. The homeserver, or somebody with your password, may have made them up."
	sayLost     = "I was away for a long time, and could not read all that you wrote. Please send again what I did not mark with " + received + "."
	sayThird    = "Somebody else was in this room, or was invited, or it was not encrypted. That is over now. I did not use what you wrote in that time. Please send it again."
	sayUnsigned = "I did not use a message from one of your devices, because you have not verified this device. Please verify it in your client, and then send the message again."
	sayRemoved  = "I did not use a message from a device that was removed from your account before. If it is yours, log it out and in again, verify it, and then send the message again."
	sayClosed   = "I did not use a message from a device that was in this room before the pairing, because I cannot tell its old messages from its new ones. Please write from the device that sent the word of the pairing, or pair again in a new chat."
	sayReplaced = "This room was replaced by a newer one. I do not go there by myself, because the homeserver could have made that up. Please run kali-matrix pair, and then invite me into the newer room."
	sayBack     = "A message of yours was changed or deleted before the bot got it. I left it out, with what you wrote within seconds of it. Please write again what you still need."
	sayGone     = "A message of yours was changed or deleted before the bot got it. I left it out. Please write again what you still need."
)

// take decides about all that is in one batch, and saves that in one write. The
// token is saved after it, so the same batch can come again. Everything that can
// fail and be right the next time comes before the first change of the state.
func (b *Bridge) take(ctx context.Context, batch matrix.Batch) error {
	alone := !b.state.Quiet
	if again := b.now().Sub(b.lookedAt).Abs() >= lookEach; !b.looked || batch.Room || !alone && again {
		var err error
		if alone, err = b.home.Alone(ctx); err != nil {
			return err
		}
		b.looked, b.lookedAt = true, b.now()
	}
	if alone && batch.Room && !batch.OnlyUs {
		// the end of it comes with the next batch, and what the owner writes until then
		// is from before it.
		alone, b.looked = false, false
	}
	s, now := &b.state, b.now()
	was := s.Quiet
	if s.Quiet == alone {
		s.Quiet, b.changed = !alone, true
		b.log.Warn("who is in the room has changed", "only_the_owner", alone)
	}
	if batch.Unreadable > 0 {
		// one that can be a message of the owner is in Refused too.
		b.log.Warn("the homeserver sent events with faults. they are left out", "count", batch.Unreadable)
	}
	if batch.LeftOut > 0 {
		b.log.Info("messages to the device that are no keys of the owner, or too many invites, are left out", "count", batch.LeftOut)
	}
	if batch.Lost {
		b.log.Warn("a gap could not be read")
		s.tell("", now, sayLost)
		b.changed = true
	}
	if batch.Replaced && !s.Replaced {
		// what the owner still writes here passes the same gate, so it still counts.
		b.log.Warn("the room was replaced by a newer one. the bridge does not follow: pair again")
		s.tell("", now, sayReplaced)
		s.Replaced, b.changed = true, true
	}
	events := slices.Clone(batch.Refused)
	for _, m := range batch.Messages {
		events = append(events, matrix.Refusal{Message: m})
	}
	slices.SortStableFunc(events, func(a, b matrix.Refusal) int { return cmp.Compare(a.Order, b.Order) })
	for _, e := range events {
		s.Order++
		// when somebody else was there, all up to the last change is from that time. with
		// no place for the change, all of the batch is.
		s.Quiet = !alone || (was || batch.Third) && (batch.RoomAt == 0 || e.Order < batch.RoomAt)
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
		b.log.Info("event ignored", "reason", e.Reason)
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
	if s.Full && s.mark(e.Session) == nil {
		b.unread(e.Event, now)
		return
	}
	if !s.isNew(e.Session, e.Index) {
		b.log.Debug("event known", "event", e.Event)
		return
	}
	b.changed = true
	// after a kill a batch can come again, and the key can be there now.
	if i := slices.IndexFunc(s.Waiting, func(w waiting) bool { return w.Session == e.Session && w.Index == e.Index }); i >= 0 {
		order = s.Waiting[i].Order
		s.Waiting = slices.Delete(slices.Clone(s.Waiting), i, i+1)
	}
	refused := e.Reason != "" && e.Reason != matrix.NotText
	b.handle(e.Session, e.Index, refused, now)
	switch {
	case refused:
		b.log.Warn("message refused", "event", e.Event, "reason", e.Reason)
		switch {
		case e.Key == "" || slices.Contains(s.Devices, e.Key):
		case len(s.Devices) >= maxDevices:
			b.unread(e.Event, now) // somebody can have filled the list to hide the next one
		default:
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
		// nothing goes out before that is over, see send. so the word fits then.
		s.tell("", now, sayThird)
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
		s.enqueue(message{Event: e.Event, Text: strings.TrimSpace(e.Text), Sent: e.Time.UTC(), Got: now, Order: order})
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

// handle is the one of the state. The owner hears at once when the record is full.
func (b *Bridge) handle(session string, index uint, foreign bool, now time.Time) {
	s := &b.state
	was := s.Full
	if s.handle(session, index, foreign); s.Full && !was {
		b.log.Error("too many events that could not be read: pair again")
		s.tell("", now, sayFull)
		s.Unread = now
	}
	b.changed = true
}

// await notes an event whose key is not there.
func (b *Bridge) await(e matrix.Refusal, order int, now time.Time) {
	s := &b.state
	switch {
	case slices.ContainsFunc(s.Waiting, func(w waiting) bool { return w.Event == e.Event }):
	case s.Full && s.mark(e.Session) == nil:
		b.unread(e.Event, now)
	case !s.isNew(e.Session, e.Index):
	case s.Quiet:
		s.tell("", now, sayThird)
		b.handle(e.Session, e.Index, true, now)
	case len(s.Waiting) >= maxWaiting:
		b.handle(e.Session, e.Index, true, now)
		b.unread(e.Event, now)
	default:
		s.Waiting = append(s.Waiting, waiting{e.Event, e.Session, e.Index, order, e.Time.UTC(), now})
		b.changed = true
		b.log.Info("a message waits for its key", "event", e.Event)
	}
}

// unread tells the owner of a message that nobody can read, or later, when the
// owner has just heard of another one.
func (b *Bridge) unread(event string, now time.Time) {
	b.log.Warn("a message could not be read", "event", event)
	b.state.Owed, b.changed = &event, true
	b.settle(now)
}

// settle tells the owner what is owed since the last word about such messages.
func (b *Bridge) settle(now time.Time) {
	s := &b.state
	if s.Owed == nil || now.Sub(s.Unread) < unreadEach {
		return
	}
	say := sayUnread
	if s.Full {
		say = sayFull
	}
	s.tell(*s.Owed, now, say)
	s.Unread, s.Owed, b.changed = now, nil, true
}

// takeBack notes that the owner changed or deleted an event. One that the bot has
// already stays as it is, and the new text is never used.
func (b *Bridge) takeBack(event string, now time.Time) {
	s := &b.state
	if i := slices.IndexFunc(s.Waiting, func(w waiting) bool { return w.Event == event }); i >= 0 {
		b.log.Info("a message was changed or deleted while it waited for its key", "event", event)
		// it takes its place in the queue with no text, so that what belongs to it goes
		// with it. see dropBack.
		w := s.Waiting[i]
		b.endWait(w, now)
		s.enqueue(message{Event: event, Sent: w.Sent, Got: now, Order: w.Order, Back: true})
	}
	if s.Open != nil {
		// the send can still fail, and then they wait again.
		for i := range s.Open.Messages {
			if s.Open.Messages[i].Event == event {
				s.Open.Messages[i].Back, b.changed = true, true
			}
		}
	}
	for i := range s.Queue {
		if s.Queue[i].Event == event && !s.Queue[i].Back {
			s.Queue[i].Back, b.changed = true, true
		}
	}
}

// endWait ends the wait for a key for good. The event is handled.
func (b *Bridge) endWait(w waiting, now time.Time) {
	s := &b.state
	b.handle(w.Session, w.Index, true, now)
	s.Waiting = slices.DeleteFunc(s.Waiting, func(o waiting) bool { return o.Event == w.Event })
}

// retry looks at the messages that wait for a key, when the key is there now. The
// key is on the disk before that, so a kill at any place leaves the message here or
// in the queue, and not in both.
func (b *Bridge) retry(ctx context.Context) error {
	s := &b.state
	for _, w := range slices.Clone(s.Waiting) {
		now := b.now()
		late := now.Sub(w.Got) >= keyTime
		// first the key: it can have come with the first batch after a long stop.
		there, err := b.home.HasKey(ctx, w.Session)
		if err != nil {
			return err
		}
		t := b.tried[w.Event]
		switch {
		case !there && late:
			b.giveUp(w, now)
			continue
		case !there || now.Sub(t.last) < holdTime && (!late || t.last.Sub(w.Got) >= keyTime):
			continue
		case t.first.IsZero():
			t.first = now
		}
		t.last = now
		b.tried[w.Event] = t
		e, err := b.home.Read(ctx, w.Event)
		if errors.Is(err, matrix.ErrStore) || errors.Is(err, matrix.ErrToken) || ctx.Err() != nil {
			return err
		}
		if err != nil {
			b.log.Warn("a waiting message could not be asked for", "event", w.Event, "reason", matrix.Why(err))
			if late && now.Sub(t.first) >= keyTime {
				b.giveUp(w, now)
			}
			continue
		}
		switch e.Reason {
		case matrix.NoKey, matrix.NotDirect:
			if late {
				b.giveUp(w, now)
			}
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
	b.endWait(w, now)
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

// rewind repairs the times of the state after the clock was set back. Without it,
// all that waits would wait until the clock is there again.
func (b *Bridge) rewind(now time.Time) {
	s := &b.state
	back := func(t *time.Time) {
		if t.After(now) {
			*t, b.changed = now, true
		}
	}
	back(&s.Unread)
	for i := range s.Queue {
		back(&s.Queue[i].Got)
	}
	for i := range s.Waiting {
		back(&s.Waiting[i].Got)
	}
	for event, t := range b.tried {
		back(&t.first)
		back(&t.last)
		b.tried[event] = t
	}
	if b.syncBy.Sub(now) > upTime {
		b.syncBy = now.Add(upTime)
	}
	for i := range s.Outbox {
		back(&s.Outbox[i].At)
	}
	if s.Open != nil {
		back(&s.Open.Sent)
	}
	for i := range s.Late {
		back(&s.Late[i].Sent)
	}
	for _, t := range []*time.Time{&b.lookedAt, &b.failing, &b.bot.began, &b.bot.madeAt, &b.bot.mailSince, &b.bot.faultSince, &b.bot.looked, &b.bot.overdue} {
		if t.After(now) {
			*t = now
		}
	}
	for _, t := range []*time.Time{&b.bot.askAfter, &b.bot.checkAfter} {
		if t.Sub(now) > retryMax {
			*t = now
		}
	}
	longest := retryMax
	for _, wait := range b.folder.tokenWaits {
		longest = max(longest, wait)
	}
	if b.homeAfter.Sub(now) > longest {
		b.homeAfter = now
	}
	if b.bot.oldWaits.Sub(now) > oldWait {
		b.bot.oldWaits = now.Add(oldWait)
	}
	if b.sendAfter.Sub(now) > matrix.MaxAlone {
		b.sendAfter = now
	}
	if b.leaveAt.Sub(now) > leaveShare*leaveTime {
		b.leaveAt = now
	}
}
