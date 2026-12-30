package bridge

import (
	"context"
	"errors"
	"log/slog"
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
	sayFull = "The server does not give me its whole history, and I had too many messages from you since then. So I do not take new ones now. I look for them in the history later, and can still run them then. So check what was done before you send one again."
	sayHole = "The server lost a part of its history. If you wrote something to me while I was away and got no answer, check first what was done, because I can still find it later. Then send it again."
)

const (
	// All that waits must fit into the state file, which can have 16 MiB. A byte can
	// need 6 there. With 1 MiB for the questions and 1 MiB for the answers, that is at
	// most 12 MiB.
	maxQueue      = 100
	maxQueueBytes = 1 << 20
	// From so many known messages of an owner on, each new one of the history lets the
	// oldest be forgotten. It is a soft limit: live messages go over it, and so do those
	// of the history that have the same time.
	maxKnown = 2000
	// No live message is taken over this limit. A known one needs about 90 bytes in the
	// file: 56 with its id and its time, and 34 when the owner knows that it is missing.
	// So for 5 owners that is about 3 MiB, and with the 12 MiB of the texts it fits.
	maxLive     = 7000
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
	// behind is true while older messages can be missing: from a new connection, or from
	// a line that was lost, until the history was read. lost is true when that line came
	// after the start of the present reads, and then only the questions up to number are
	// sure to have all older ones.
	behind, lost bool
	number       int64
}

// reading is one read of the history with one owner, page by page.
type reading struct {
	owner, from string
	began       time.Time // by the clock of the server
	fresh, busy bool
	// before has the messages that the bridge knew, and seen those of the history.
	before map[string]time.Time
	seen   map[string]bool
	asked  map[string]bool // the places where a page began
	// floor is the one of the start. full is true when messages were forgotten since.
	floor time.Time
	full  bool
}

func (b *Bridge) place(owner string) *place { return b.store.Places[mail.Lower(owner)] }

// hear takes what the connection has, and saves all in one write.
func (b *Bridge) hear() error {
	b.listen()
	return b.save()
}

// listen takes what the connection has. The caller saves. Run can handle the result of
// a call before an event that came earlier. So a result that depends on what is missing
// or on the order of the questions listens first.
func (b *Bridge) listen() {
	for _, e := range b.room.Take() {
		switch {
		case e.Online != nil:
			b.connected(*e.Online)
		case e.Offline != nil:
			b.gone(e.Offline)
		case e.Back != "":
			b.back(e.Back)
		case e.Lost:
			b.missed()
		case e.Mail != nil:
			b.back(e.Mail.Account)
			b.take(*e.Mail, true)
		case e.Asked != nil:
			b.asked(*e.Asked)
		}
	}
}

// missed is for a live message that the bridge does not have. The history has it.
func (b *Bridge) missed() {
	b.in.behind, b.in.lost = true, true
	b.in.next = b.in.last.Add(b.lostWait)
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
		b.saved(slog.LevelInfo, "the server started again since the last connection")
	}
	for _, w := range warnings(i) {
		b.log.Error(w)
	}
	s.Link = link{Info: i, Online: true, Since: wall(time.Now())}
	b.in.online, b.in.behind, b.in.now, b.in.after, b.in.fails = true, true, nil, time.Time{}, 0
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
	return b.save()
}

func (b *Bridge) all(fresh bool) {
	for _, o := range b.cfg.Owners {
		b.in.due[o] = fresh
	}
	b.in.last = time.Now()
	b.in.next = b.in.last.Add(b.readWait)
	b.in.lost, b.in.number = false, b.store.Last
}

// done is after the last page of an owner, or after the bridge gave that history up.
// When it was the last owner, the questions can go.
func (b *Bridge) done(owner string) {
	in := &b.in
	in.now = nil
	delete(in.due, owner)
	if len(in.due) > 0 {
		return
	}
	for i := range b.store.Queue {
		if q := &b.store.Queue[i]; !in.lost || q.N <= in.number {
			q.Early = false
		}
	}
	in.behind = in.lost
}

// take makes a question of a message that is new. The caller saves it in the same
// write as the id of the message, so it is handled one time.
func (b *Bridge) take(m mail.Mail, live bool) {
	s, p := b.store, b.place(m.Account)
	text, person := plain(m.Text)
	if !person {
		b.log.Debug("a question of a program is dropped") // the history does not have it
		return
	}
	_, old := p.Known[m.ID]
	full := len(p.Known) >= maxLive
	switch none := b.store.Link.History == chat.NoHistory; {
	case old:
		return
	case live && m.Time.Before(p.Floor):
		// The server sends a live message one time, and the history is not asked for
		// this one. So the clock of the server went back.
		b.log.Warn("a new message has an old time")
		if p.Known == nil {
			p.Known = map[string]time.Time{}
		}
		if !full {
			p.Known[m.ID] = m.Time
		}
	case live && full && !none:
		// To forget others now could lose what no read has handled yet. So this one
		// comes from the history.
		if !p.Full {
			p.Full = true
			b.saved(slog.LevelError, "too many messages are known, so new ones wait until the history can be read")
			s.note(route{Owner: m.Account}, 0, sayFull)
		}
		b.missed()
		return
	case !p.Add(m):
		return
	case !live || none:
		// The history is in order, so all from before this one was handled. A live
		// message says nothing about those before it, so it never lets others go.
		if p.Trim(maxKnown, m.Time) {
			if r := b.in.now; r == nil || !r.full {
				b.saved(slog.LevelWarn, "too many messages are known, and the oldest are forgotten. what is missing from their time is not looked for any more")
			}
			if b.in.now != nil {
				b.in.now.full = true
			}
		}
	}
	if text == "" {
		return
	}
	b.enqueue(question{Owner: m.Account, Text: text, At: m.Time, Msg: m.ID, Early: b.in.behind || !live}, live)
}

// asked makes a question of a message in a channel. The connection gives only those
// of an owner that speak to the bot, and only live ones: what was written while the bot
// was not there is not looked for. The checks are here a second time, because this is
// the last place before the bot.
func (b *Bridge) asked(m mail.Mail) {
	s := b.store
	has := func(all []string, name string) bool {
		return slices.ContainsFunc(all, func(o string) bool { return mail.Same(o, name) })
	}
	text, person := plain(m.Text)
	known := func(q question) bool { return q.Channel != "" && q.Msg == m.ID }
	switch {
	case !mail.IsChannel(m.To) || !has(b.cfg.Channels, m.To) || !has(b.cfg.Owners, m.Account) || m.ID == "":
		b.log.Warn("a message of a channel has no owner or no channel of the configuration, and is dropped")
	case !person || !speaksTo(m.Text, b.cfg.Account):
	case slices.ContainsFunc(s.Queue, known) || s.Open != nil && known(*s.Open):
	default:
		b.enqueue(question{Owner: m.Account, Channel: m.To, Text: text, At: m.Time, Msg: m.ID, Early: b.in.behind}, true)
	}
}

// enqueue gives a question its number and its place in the queue, or tells the owner
// why not.
func (b *Bridge) enqueue(q question, live bool) {
	s, now, text := b.store, b.room.Now(), q.Text
	s.Last++
	q.N = s.Last
	switch {
	case now.Sub(q.At) > queueAge:
		b.saved(slog.LevelWarn, "a message is too old and is not used", "message", q.N)
		s.note(q.to(), q.N, sayOld)
	case len(text) > maxQuestion:
		b.saved(slog.LevelWarn, "a message is too long and is not used", "message", q.N, "bytes", len(text))
		s.note(q.to(), q.N, sayLong)
	case len(s.Queue) >= maxQueue || s.waiting()+len(text) > maxQueueBytes:
		b.saved(slog.LevelWarn, "too many questions wait, and one is refused", "message", q.N)
		s.note(q.to(), q.N, sayBusy)
	default:
		s.Queue = slices.Insert(s.Queue, b.position(q, live), q)
		b.saved(slog.LevelInfo, "question accepted", "message", q.N, "chars", utf8.RuneCountInString(text), "live", live, "channel", q.Channel != "")
	}
}

// position is where a question goes in the queue. Live messages can come before the
// older ones of the history. With the same time, the order is the one of the history: it
// did not have a live one yet, so that one comes later.
func (b *Bridge) position(q question, live bool) int {
	queue := b.store.Queue
	at := len(queue)
	for at > 0 && queue[at-1].At.After(q.At) {
		at--
	}
	if live || b.in.now == nil {
		return at
	}
	for i := at; i > 0 && queue[i-1].At.Equal(q.At); i-- {
		if other := queue[i-1]; mail.Same(other.Owner, q.Owner) && !b.in.now.seen[other.Msg] {
			at = i - 1
		}
	}
	return at
}

// waiting is the size of the questions in the queue.
func (s *state) waiting() (n int) {
	for _, q := range s.Queue {
		n += len(q.Text)
	}
	return n
}

// read asks for the next page of the history.
func (b *Bridge) read(ctx context.Context) error {
	in, now := &b.in, time.Now()
	if !in.online {
		return nil
	}
	if len(in.due) == 0 && now.After(in.next) {
		b.all(false)
	}
	if in.now == nil && len(in.due) > 0 {
		owner := b.cfg.Owners[slices.IndexFunc(b.cfg.Owners, func(o string) bool { _, due := in.due[o]; return due })]
		p := b.place(owner)
		in.now = &reading{owner: owner, from: p.Since(), began: b.room.Now(), fresh: in.due[owner], before: maps.Clone(p.Known), seen: map[string]bool{}, asked: map[string]bool{}, floor: p.Floor}
	}
	r := in.now
	if r == nil || r.busy || now.Before(in.after) {
		return nil
	}
	if b.store.Link.History == chat.NoHistory {
		b.finish(r)
		return b.save()
	}
	r.busy = true
	r.asked[r.from] = true
	b.start(func() func() error {
		page, err := b.room.After(ctx, r.owner, r.from)
		return func() error {
			b.listen() // Something can be lost, or a new connection can be there.
			r.busy = false
			if in.now != r || ctx.Err() != nil {
				return b.save() // It belongs to an earlier connection, and the new one reads all again.
			}
			if err != nil {
				b.unread(r, err)
				return b.save()
			}
			in.fails = 0
			for _, m := range page.Mails {
				r.seen[m.ID] = true
				b.take(m, false)
			}
			switch {
			case page.Next == "":
				b.finish(r)
			case r.asked[page.Next]:
				// The rest cannot be read, so the place must not move.
				b.giveUp(r, errors.New("the server gives the same pages again"))
			default:
				r.from = page.Next
			}
			return b.save()
		}
	})
	return nil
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
	b.giveUp(r, err)
}

// giveUp is the way out for a history that cannot be read. Without it, no question
// would go to the bot any more.
func (b *Bridge) giveUp(r *reading, err error) {
	b.saved(slog.LevelError, "new questions do not wait for the history any more. older ones can be missing until it can be read", "error", err)
	b.in.fails = 0
	b.done(r.owner)
}

// finish is after the last page. Only now the place can move.
func (b *Bridge) finish(r *reading) {
	p, info := b.place(r.owner), b.store.Link.Info
	b.done(r.owner)
	// A known message that is not there is a sign that others are missing too, also some
	// that the bridge never saw. The history can be there again later. So the place stays
	// for as long as one is missing that is not too old for a question.
	oldest := r.began.Add(-queueAge)
	missing, told := false, false
	var lost []string
	for id, at := range r.before {
		if r.seen[id] || !at.After(r.floor) || !at.After(oldest) {
			continue
		}
		missing = missing || at.After(p.Floor) // else it is forgotten
		switch {
		case p.Told[id]:
			told = true
		case !r.fresh && r.began.Sub(at) < mail.Overlap:
			// The server gives a live message out a moment before its history has it.
		default:
			lost = append(lost, id)
		}
	}
	if len(lost) > 0 && p.Told == nil {
		p.Told = map[string]bool{}
	}
	for _, id := range lost {
		p.Told[id] = true
	}
	// While the history has a hole, more can go missing, and the owner knows enough.
	hole := len(lost) > 0 && !told && info.History != chat.NoHistory
	if p.Restarted && (info.History != chat.OnDisk || len(lost) > 0) {
		hole = true
	}
	p.Restarted = false
	if hole {
		b.saved(slog.LevelWarn, "the history of the server has a hole")
		b.store.note(route{Owner: r.owner}, 0, sayHole)
	}
	if missing {
		p.Raise(oldest)
	} else {
		p.Settle(r.began)
	}
	if len(p.Known) <= maxKnown {
		p.Full = false
	}
	maps.DeleteFunc(p.Told, func(id string, _ bool) bool { _, known := p.Known[id]; return !known })
	b.saved(slog.LevelDebug, "the history was read", "messages", len(r.seen))
}
