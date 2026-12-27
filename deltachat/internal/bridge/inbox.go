package bridge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const (
	// A message that is not fully there after this time counts with what it has.
	downloadTime = 5 * time.Minute
	// The owner must send an older message again.
	messageAge = 24 * time.Hour
	// A message that cannot be read so many times is given up.
	maxReads = 3

	received = "👀"

	sayTextOnly = "I can read text only. Please send it as text."
	sayOld      = "This message is more than a day old, so I did not use it. Please send it again if you still need it."
	sayOldMore  = "This message and some before it are more than a day old, so I did not use them. Please send again what you still need."
	sayLong     = "Your message is too long for me. Please make it shorter."
	sayUnread   = "I could not read one of your messages. Please send it again."
)

// inbox is what the looks at the chat remember. A restart may forget it.
type inbox struct {
	after time.Time // the next look
	// compare makes the next look also read the messages that were handled, to
	// find an id that belongs to a new message now.
	compare bool
	misses  int
	// synced is true when core has read the relay since its start, or since a
	// sleep of the machine. After syncBy nothing waits for it any more.
	synced bool
	// unnoticed is true when the chat can have messages whose timer did not start.
	unnoticed bool
	syncBy    time.Time
	// fails counts the errors for a message, and since has the first look that
	// found one which is not fully there.
	fails map[uint32]int
	since map[uint32]time.Time
}

// found is what one look at the chat of the owner says.
type found struct {
	ids []uint32
	// fresh has the messages that are not handled, in the order of the chat.
	fresh []numbered
	bad   []uint32 // could not be read
	own   map[uint32]deltachat.Message
	// slow is true when core gave no answer in time for a message.
	slow bool
	// noticed is true when the timers of the messages were started, or refused.
	noticed   bool
	noticeErr error
}

type numbered struct {
	id uint32
	deltachat.Message
	expires int64
}

// look reads the chat of the owner. The list is the only source for what is
// new. A late message has a high id but an early place in it, so the look
// always needs the whole list.
func (b *Bridge) look(ctx context.Context) {
	b.looking = true
	s := &b.state
	compare, floor, known := b.inbox.compare, s.Floor, map[uint32]int64{}
	b.inbox.compare = false
	b.inbox.after = b.now().Add(lookEach)
	for _, h := range s.Handled {
		known[h.ID] = h.Time
	}
	var own []uint32
	for _, i := range s.Outbox {
		if i.ID != 0 {
			own = append(own, i.ID)
		}
	}
	// The timer of a message starts only when the bot has it, or its end would look
	// like a delete by the owner. Only a look fills the queue, or a send that fails,
	// so no message starts to wait before the call ends.
	notice := b.inbox.unnoticed && len(s.Queue) == 0 && (s.Open == nil || s.Open.ID != "")
	c, account, chat := b.core, b.account, s.Owner.Chat
	b.start(func() func() error {
		f, err := readChat(ctx, c, account, chat, floor, known, own, compare)
		if notice && err == nil && len(f.fresh)+len(f.bad) == 0 && !f.slow {
			f.noticed, f.noticeErr = true, c.Notice(ctx, account, chat)
		}
		return func() error {
			b.looking = false
			if b.core != c || ctx.Err() != nil {
				return nil // the next core gets a look of its own
			}
			if err != nil {
				b.inbox.compare = b.inbox.compare || compare
				b.missed(err)
				return nil
			}
			b.inbox.misses, b.outbox.ready = 0, true
			if f.noticed {
				b.inbox.unnoticed = false // after an error the next message tries it again
			}
			if f.noticeErr != nil {
				b.log.Warn("the timers of disappearing messages did not start", "reason", reason(f.noticeErr))
			}
			return b.looked(f, own)
		}
	})
}

// missed notes a look that failed. A core that hangs is killed, and the bridge
// starts another one.
func (b *Bridge) missed(err error) {
	b.log.Warn("the chat could not be read", "reason", reason(err))
	if !errors.Is(err, context.DeadlineExceeded) {
		return
	}
	b.inbox.after = b.now()
	if b.inbox.misses++; b.inbox.misses >= maxMisses {
		b.core.Kill()
	}
}

func readChat(ctx context.Context, c Core, account, chat, floor uint32, known map[uint32]int64, own []uint32, compare bool) (found, error) {
	f := found{own: map[uint32]deltachat.Message{}}
	var err error
	if f.ids, err = c.MessageIDs(ctx, account, chat); err != nil {
		return f, err
	}
	// read returns false when the rest of this look has no sense.
	read := func(id uint32, use func(deltachat.Message, int64), failed func()) bool {
		var m deltachat.Message
		var expires int64
		if m, err = c.Message(ctx, account, id); err == nil && m.FromID != deltachat.SelfID && m.State != deltachat.StateFresh {
			// It came between a look and the call that starts the timers.
			expires, err = c.Expiry(ctx, account, id)
		}
		if err == nil {
			use(m, expires)
			return true
		}
		select {
		case <-c.Done():
			return false
		default:
		}
		if ctx.Err() != nil {
			return false
		}
		failed()
		f.slow = errors.Is(err, context.DeadlineExceeded)
		err = nil
		return !f.slow
	}
	for _, id := range f.ids {
		at, isKnown := known[id]
		if id <= floor || isKnown && (!compare || at == 0) {
			continue
		}
		if !read(id, func(m deltachat.Message, expires int64) {
			if !isKnown || m.Timestamp != at {
				f.fresh = append(f.fresh, numbered{id, m, expires})
			}
		}, func() {
			if !isKnown {
				f.bad = append(f.bad, id)
			}
		}) {
			return f, err
		}
	}
	for _, id := range own {
		if slices.Contains(f.ids, id) && !read(id, func(m deltachat.Message, _ int64) { f.own[id] = m }, func() {}) {
			return f, err
		}
	}
	return f, err
}

// looked decides about each new message and saves all of that in one write,
// before anything else happens.
func (b *Bridge) looked(f found, own []uint32) error {
	s, now := &b.state, b.now()
	changed := false
	pending := uint32(0)
	wait := func(id uint32) {
		if pending == 0 || id < pending {
			pending = id
		}
	}
	var old []uint32
	b.inbox.unnoticed = b.inbox.unnoticed || len(f.fresh) > 0
	for _, m := range f.fresh {
		delete(b.inbox.fails, m.id)
		partial := m.DownloadState != deltachat.DownloadDone
		if partial {
			if b.inbox.since[m.id].IsZero() {
				b.inbox.since[m.id] = now
			}
			if now.Sub(b.inbox.since[m.id]) < downloadTime {
				wait(m.id)
				continue
			}
		}
		delete(b.inbox.since, m.id)
		s.handle(m.id, m.Timestamp)
		changed = true
		if why := gate(*s.Owner, m.Message); why != "" {
			if why != ownMessage {
				b.log.Info("message ignored", "message", m.id, "contact", m.FromID, "reason", why)
			}
			continue
		}
		s.LastMessage = now
		switch text := strings.TrimSpace(m.Text); {
		case now.Sub(time.Unix(m.Timestamp, 0)) > messageAge:
			old = append(old, m.id)
		case text == "" || m.ViewType == deltachat.ViewCall:
			s.enqueue(m.id, now, sayTextOnly)
		case utf8.RuneCountInString(text) > maxChars:
			s.enqueue(m.id, now, sayLong)
		default:
			q := message{ID: m.id, Text: text, Sent: m.Timestamp, Got: now, Forwarded: m.IsForwarded, Partial: partial || m.ViewType != "Text", Expires: m.expires}
			if m.Quote != nil {
				q.Quote = begin(m.Quote.Text, quoteChars)
			}
			s.Queue = append(s.Queue, q)
			s.react(m.id, now, received)
			b.log.Info("message taken", "message", m.id)
		}
	}
	s.tooOld(old, now)
	for _, id := range f.bad {
		if b.inbox.fails[id]++; b.inbox.fails[id] < maxReads {
			wait(id)
			continue
		}
		delete(b.inbox.fails, id)
		b.log.Error("a message could not be read and is skipped", "message", id)
		s.handle(id, 0)
		s.enqueue(0, now, sayUnread)
		changed = true
	}
	// A message that left the list was deleted.
	for id := range b.inbox.fails {
		if !slices.Contains(f.ids, id) {
			delete(b.inbox.fails, id)
		}
	}
	for id := range b.inbox.since {
		if !slices.Contains(f.ids, id) {
			delete(b.inbox.since, id)
		}
	}
	// One that waits and is gone while its timer still ran was deleted too. After
	// the end of the timer nobody could tell the two apart.
	for i := range s.Queue {
		if m := &s.Queue[i]; m.Expires > now.Unix() && !slices.Contains(f.ids, m.ID) {
			m.Expires, changed = 0, true
		}
	}
	if f.slow {
		// The look ended early, so it does not know all that is not handled.
		for _, id := range f.ids {
			if id > s.Floor && !slices.ContainsFunc(s.Handled, func(h handled) bool { return h.ID == id }) {
				wait(id)
			}
		}
		b.inbox.after = now
	}
	before := s.Floor
	s.raise(pending)
	if b.delivered(f, own, now) || changed || s.Floor != before {
		return b.commit()
	}
	return nil
}

const ownMessage = "own message"

// gate returns why a message must not reach the bot, or "". Who may ask depends
// on ids only, never on a name or an address.
func gate(o Owner, m deltachat.Message) string {
	switch {
	case m.ChatID != o.Chat:
		return "not in the chat with the owner"
	case m.FromID == deltachat.SelfID:
		return ownMessage
	case m.FromID != o.Contact:
		return "not from the owner"
	case m.IsInfo:
		return "a note of core"
	}
	return ""
}
