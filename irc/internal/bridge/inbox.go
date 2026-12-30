package bridge

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/irc/internal/chat"
	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
)

// The side of the owners: which of their messages become questions.

const (
	sayBusy = "Too many of your messages wait, so I did not take this one. Please send it again later."
	sayLong = "Your message is too long for me, so I did not take it. Please send it in shorter ones."
	sayOld  = "I found one or more messages of yours that are more than a day old, so I did not use them. Please send again what you still need."
	sayHole = "The server lost a part of its history. If you wrote something to me while I was away and got no answer, please send it again."
)

const (
	maxQueue    = 100
	maxQuestion = 32 << 10
	// An older message can be an order that is no longer right.
	queueAge = 24 * time.Hour

	// The history is read at each new connection, and then from time to time, in case
	// that a live message got lost.
	readWait = 5 * time.Minute
	// lostGap is the least time between two reads after a line that cannot be read.
	lostGap = 30 * time.Second
	// After so many refusals the new questions do not wait for the history any more.
	maxRefusals = 3
)

// inbox is what the bridge remembers about the messages of the owners. A restart may
// forget it.
type inbox struct {
	online bool
	// due has the owners whose history must be read. fresh is true when that is because
	// of a new connection.
	due   map[string]bool
	now   *reading
	after time.Time
	fails int
	// next is when all are due again, and last is when they were.
	next, last time.Time
}

// reading is one read of the history with one owner, page by page.
type reading struct {
	owner, from string
	began       time.Time // by the clock of the server
	fresh, busy bool
	// before has the messages that the bridge knew, and seen those of the history.
	before map[string]time.Time
	seen   map[string]bool
}

func (b *Bridge) place(owner string) *place { return b.store.Places[mail.Lower(owner)] }

// hear takes what the connection has, and saves all in one write.
func (b *Bridge) hear() error {
	for _, e := range b.room.Take() {
		switch {
		case e.Online != nil:
			b.connected(*e.Online)
		case e.Offline != nil:
			b.gone(e.Offline)
		case e.Back != "":
			delete(b.out.away, e.Back)
		case e.Lost:
			b.in.next = b.in.last.Add(b.lostWait)
		case e.Mail != nil:
			delete(b.out.away, e.Mail.Account)
			b.take(*e.Mail, true)
		}
	}
	return b.store.save()
}

// connected is the start of a connection.
func (b *Bridge) connected(i chat.Info) {
	s := b.store
	restarted := s.Link.Start != "" && s.Link.Start != i.Start
	if s.Places == nil {
		s.Places = map[string]*place{}
	}
	for _, o := range b.cfg.Owners {
		if p := b.place(o); p == nil {
			// What somebody wrote before they were an owner is no question.
			s.Places[mail.Lower(o)] = &place{Place: mail.Place{Floor: b.room.Now()}}
		} else if restarted {
			p.Restarted = true
		}
	}
	if restarted {
		b.log.Info("the server started again since the last connection")
	}
	for _, w := range warnings(i) {
		b.log.Error(w)
	}
	s.Link = link{Info: i, Online: true, Since: wall(time.Now())}
	b.in.online, b.in.now, b.in.after, b.in.fails = true, nil, time.Time{}, 0
	b.all(true)
	clear(b.out.away)
	b.out.after = time.Time{}
}

// gone is the end of a connection, or a try that failed.
func (b *Bridge) gone(why error) {
	l := &b.store.Link
	if l.Online || l.Since.IsZero() {
		l.Since = wall(time.Now())
	}
	l.Online, l.Fault = false, why.Error()
	b.in.online, b.in.now = false, nil
}

// offline is for the end of the bridge.
func (b *Bridge) offline(why error) error {
	if why == nil {
		why = errors.New("the bridge was stopped")
	}
	b.gone(why)
	return b.store.save()
}

func (b *Bridge) all(fresh bool) {
	for _, o := range b.cfg.Owners {
		b.in.due[o] = fresh
	}
	b.in.last = time.Now()
	b.in.next = b.in.last.Add(b.readWait)
}

// take makes a question of a message that is new. The caller saves it in the same
// write as the id of the message, so it is handled one time.
func (b *Bridge) take(m mail.Mail, live bool) {
	s, p, now := b.store, b.place(m.Account), b.room.Now()
	text, person := plain(m.Text)
	if !person {
		b.log.Debug("a question of a program is dropped") // the history does not have it
		return
	}
	if live && m.Time.Before(p.Floor) {
		// The server sends a live message one time, and the history is not asked for
		// this one. So the clock of the server went back.
		if _, old := p.Known[m.ID]; old {
			return
		}
		b.log.Warn("a new message has an old time")
		if p.Known == nil {
			p.Known = map[string]time.Time{}
		}
		p.Known[m.ID] = m.Time
	} else if !p.Add(m) {
		return
	}
	if text == "" {
		return
	}
	s.Last++
	q := question{N: s.Last, Owner: m.Account, Text: text, At: m.Time}
	switch {
	case now.Sub(m.Time) > queueAge:
		b.log.Warn("a message is too old and is not used", "message", q.N)
		s.note(q.Owner, q.N, sayOld)
	case len(text) > maxQuestion:
		b.log.Warn("a message is too long and is not used", "message", q.N, "bytes", len(text))
		s.note(q.Owner, q.N, sayLong)
	case len(s.Queue) >= maxQueue:
		b.log.Warn("too many questions wait, and one is refused", "message", q.N)
		s.note(q.Owner, q.N, sayBusy)
	default:
		// Live messages can come before the older ones of the history.
		at := len(s.Queue)
		for at > 0 && s.Queue[at-1].At.After(q.At) {
			at--
		}
		s.Queue = slices.Insert(s.Queue, at, q)
		b.log.Info("question accepted", "message", q.N, "chars", utf8.RuneCountInString(text), "live", live)
	}
}

// read asks for the next page of the history.
func (b *Bridge) read(ctx context.Context) {
	in, now := &b.in, time.Now()
	if !in.online {
		return
	}
	if len(in.due) == 0 && now.After(in.next) {
		b.all(false)
	}
	if in.now == nil && len(in.due) > 0 {
		owner := b.cfg.Owners[slices.IndexFunc(b.cfg.Owners, func(o string) bool { _, due := in.due[o]; return due })]
		p := b.place(owner)
		in.now = &reading{owner: owner, from: p.Since(), began: b.room.Now(), fresh: in.due[owner], before: maps.Clone(p.Known), seen: map[string]bool{}}
	}
	r := in.now
	if r == nil || r.busy || now.Before(in.after) {
		return
	}
	if b.store.Link.History == chat.NoHistory {
		b.finish(r)
		return
	}
	r.busy = true
	b.start(func() func() error {
		page, err := b.room.After(ctx, r.owner, r.from)
		return func() error {
			r.busy = false
			if in.now != r || ctx.Err() != nil {
				return nil // It belongs to an earlier connection, and the new one reads all again.
			}
			if err != nil {
				b.unread(r, err)
				return nil
			}
			in.fails = 0
			for _, m := range page.Mails {
				r.seen[m.ID] = true
				b.take(m, false)
			}
			if page.Next != "" && page.Next != r.from {
				r.from = page.Next
			} else {
				b.finish(r)
			}
			return b.store.save()
		}
	})
}

// unread is after a page that did not come. The place stays, so the next read has it.
func (b *Bridge) unread(r *reading, err error) {
	in := &b.in
	in.after = time.Now().Add(b.backoff(in.fails))
	in.fails++
	b.log.Warn("the history cannot be read", "error", err)
	if in.fails < maxRefusals || errors.Is(err, chat.ErrOffline) {
		return
	}
	b.log.Error("new questions do not wait for the history any more. older ones can be missing until it can be read")
	in.now, in.fails = nil, 0
	delete(in.due, r.owner)
}

// finish is after the last page. Only now the place can move.
func (b *Bridge) finish(r *reading) {
	p, info := b.place(r.owner), b.store.Link.Info
	b.in.now = nil
	delete(b.in.due, r.owner)
	if r.fresh {
		hole := p.Restarted && info.History != chat.OnDisk
		for id, at := range r.before {
			// A server can forget old messages on purpose.
			if !r.seen[id] && at.After(p.Floor) && r.began.Sub(at) < queueAge && info.History != chat.NoHistory {
				hole = true
				delete(p.Known, id)
			}
		}
		if hole {
			b.log.Warn("the history of the server has a hole")
			b.store.note(r.owner, 0, sayHole)
		}
		p.Restarted = false
	}
	p.Settle(r.began)
	b.log.Debug("the history was read", "messages", len(r.seen))
}
