package bridge

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// The one connection to the server. Each login does the same steps, and only after all of
// them the session counts.

const (
	// resource is fixed. A new login with it ends the old session, so nothing that the old
	// one sent can arrive later. And a second bridge on the same account shows itself.
	resource = "kali-xmpp"
	// loginTime is for all steps of a login.
	loginTime = time.Minute
	// steady is how long a session must live so that the next login can come soon again.
	steady = 2 * time.Minute
	// showWait is how long the work at a login can keep the bot from going online.
	showWait = 20 * time.Second
	// clockWait must be shorter than the time that a server keeps messages.
	clockWait = 24 * time.Hour
	// strangerWait is the time between two lines in the log about strangers.
	strangerWait = 10 * time.Minute
)

// network is what the bridge remembers about the connection. A restart may forget it.
type network struct {
	s     *chat.Session // nil without a good session
	shown bool          // it is online
	ears  *ears
	busy  bool
	// clocking is true while the bridge asks for the time.
	clocking bool
	// ask is true when now can be wrong, until the server told its time again.
	ask   bool
	fails int
	after time.Time // of the next login
	// base is the time of the server at the moment at, of the newest login.
	base, at time.Time
	// clocked is when base was asked for. It is at, or later in a long session.
	clocked time.Time
	// ring says that an ear heard something.
	ring chan struct{}
	// last is the tick before, see wake.
	last time.Time

	strangers int
	counted   time.Time
}

// ears hear what comes live in one session. Nothing of it is an order: it only says when to
// look.
type ears struct {
	self   string
	owners []string
	ring   chan struct{}

	lock      sync.Mutex
	bell      bool
	order     bool // one of them was an order
	strangers int
	requests  map[string]bool // the owners who want the bot as a contact
}

// on must not wait, because the session reads nothing more until it returns.
func (e *ears) on(n *chat.Node) {
	e.lock.Lock()
	defer e.lock.Unlock()
	if chat.Request(n, e.owners) {
		from, _, _ := strings.Cut(n.Attr["from"], "/")
		e.requests[from] = true
	} else {
		switch _, why := chat.Read(n, e.self, e.owners); why {
		case chat.Stranger:
			e.strangers++
			return
		case chat.NoMessage, chat.Own, chat.Kind:
			return
		case chat.Order:
			e.order = true
		}
		e.bell = true
	}
	select {
	case e.ring <- struct{}{}:
	default:
	}
}

// now is the time of the server, or a little before it. Before the first login it is the
// one of this computer.
func (b *Bridge) now() time.Time {
	if b.net.base.IsZero() {
		return wall(time.Now())
	}
	return b.net.base.Add(time.Since(b.net.clocked))
}

// noteClock takes the time that the server told at the moment at.
func (b *Bridge) noteClock(base, at time.Time) {
	// The time that the server should have now. After a start it comes from the last run.
	s := b.store
	should := b.net.base.Add(at.Sub(b.net.clocked))
	if b.net.base.IsZero() {
		if should = s.Seen; !s.SeenAt.IsZero() {
			should = s.Seen.Add(max(0, wall(at).Sub(s.SeenAt)))
		}
		for _, o := range s.Owners {
			if o.Inbox.Time.After(should) {
				should = o.Inbox.Time
			}
		}
	}
	if base.Add(chat.Overlap).Before(should) { // a look goes back so far in any case
		b.in.back, b.in.next = base, time.Time{}
	}
	b.net.base, b.net.clocked, b.net.ask = base, at, false
}

// connect logs in and checks the server.
func (b *Bridge) connect(ctx context.Context, now time.Time) {
	if b.net.busy || now.Before(b.net.after) {
		return
	}
	b.net.busy = true
	off := b.store.ArchiveOff
	e := &ears{self: b.cfg.Account, owners: b.cfg.Owners, ring: b.net.ring, requests: map[string]bool{}}
	b.start(func() func() error {
		s, base, first, empty, warning, err := b.enter(ctx, e, off)
		at := time.Now()
		return func() error {
			b.net.busy = false
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if errors.Is(err, chat.ErrArchiveOff) {
					return b.archiveOff()
				}
				return b.down(nil, err)
			}
			b.net.s, b.net.shown, b.net.ears, b.net.at = s, false, e, at
			b.noteClock(base, at)
			b.in.next = time.Time{}
			state := b.store
			if state.Owners == nil {
				state.Owners = map[string]owner{}
			}
			// What came while the archive was off, or what the server took away since the last
			// look, is lost. Some servers turn the archive on by themselves when a client asks
			// for it, and then only an empty one tells it.
			lost := !state.Seen.IsZero() && (first.IsZero() || first.After(state.Seen))
			if lost {
				b.missed()
			}
			for _, o := range b.cfg.Owners {
				if _, known := state.Owners[o]; !known {
					state.Owners[o] = owner{From: base, Inbox: chat.Inbox{With: o, Time: base}}
					b.saved(slog.LevelInfo, "a new owner. what they wrote before this moment is no question", "owner", o)
					if off || empty {
						state.Last++
						state.note(o, state.Last, sayMissed)
					}
				}
			}
			if warning != "" && warning != state.Link.Warning {
				b.saved(slog.LevelWarn, warning)
			}
			state.ArchiveOff = false
			state.Link = link{Online: true, Since: wall(time.Now()), Warning: warning}
			return b.save()
		}
	})
}

// missed tells the owners that messages may be gone.
func (b *Bridge) missed() {
	for _, o := range b.cfg.Owners {
		if _, known := b.store.Owners[o]; known {
			b.saved(slog.LevelWarn, "the server may not have kept all messages since the last look, and the owner hears it", "owner", o)
			b.store.Last++
			b.store.note(o, b.store.Last, sayMissed)
		}
	}
}

// archiveOff writes down that the archive is off, and the next login turns it on. So the
// owners hear of it also when the bridge dies between the two.
func (b *Bridge) archiveOff() error {
	b.saved(slog.LevelWarn, "the archive of the bot is off, so the bridge turns it on")
	b.store.ArchiveOff = true
	if out := b.store.Outbox; len(out) > 0 && out[0].Going {
		b.giveUp(&out[0], sayPart) // the archive cannot say if it arrived
	}
	b.missed()
	return b.save()
}

// clock asks for the time of the server again after a day. The message for that also stays in
// the archive. So an archive that the server did not cut always has something that is older
// than the last look, also when nobody writes for weeks.
func (b *Bridge) clock(ctx context.Context) {
	if b.net.clocking || !b.net.ask && time.Since(b.net.clocked) < clockWait {
		return
	}
	b.net.clocking = true
	s := b.net.s
	b.start(func() func() error {
		ctx, cancel := context.WithTimeout(ctx, pingTime)
		defer cancel()
		base, err := s.Clock(ctx)
		at := time.Now()
		return func() error {
			b.net.clocking = false
			if err != nil {
				return b.down(s, err)
			}
			if s == b.net.s {
				b.noteClock(base, at)
			}
			return nil
		}
	})
}

// show goes online after the first look and the answers that wait. The server keeps what came
// for the bot while it was away, and sends it at this moment. When a stranger wrote
// something that ends the session, each login does its work before that.
//
// Prosody never sends what came between the last look and this moment. So one more look
// follows, when the server surely knows that the bot is online.
func (b *Bridge) show(ctx context.Context, now time.Time) {
	worked := b.in.done.After(b.net.at) && !b.in.more && len(b.store.Outbox) == 0
	if b.net.shown || !worked && now.Sub(b.net.at) < showWait {
		return
	}
	b.net.shown = true
	s := b.net.s
	b.start(func() func() error {
		ctx, cancel := context.WithTimeout(ctx, pingTime)
		defer cancel()
		err := s.Online(0)
		if err == nil {
			b.log.Info("online")
			err = s.Ping(ctx)
		}
		return func() error {
			if err != nil {
				return b.down(s, err)
			}
			if s == b.net.s {
				b.in.next = time.Time{}
			}
			return nil
		}
	})
}

// enter does the steps of a login, and does not go online. Nothing of the bot goes out
// before the last one. off says that the state knows of an archive that is off. first is the
// time of the oldest message of the bot to itself in the archive, and empty says that the
// archive has nothing of anybody.
func (b *Bridge) enter(ctx context.Context, e *ears, off bool) (s *chat.Session, now, first time.Time, empty bool, warning string, err error) {
	ctx, cancel := context.WithTimeout(ctx, loginTime)
	defer cancel()
	if s, err = b.login(ctx, e.on); err != nil {
		return nil, now, first, false, "", err
	}
	session := s
	defer func() {
		if err != nil {
			session.Cut()
		}
	}()
	if err = s.Archive(ctx); off && errors.Is(err, chat.ErrArchiveOff) {
		err = s.Enable(ctx)
	}
	if err != nil {
		return nil, now, first, false, "", err
	}
	if first, err = s.First(ctx); err == nil && first.IsZero() {
		empty, err = s.Empty(ctx)
	}
	if err != nil {
		return nil, now, first, false, "", err
	}
	if warning, err = s.Guard(ctx, append(slices.Clone(b.cfg.Owners), b.cfg.Account)); err != nil {
		return nil, now, first, false, "", err
	}
	if now, err = s.Clock(ctx); err != nil {
		return nil, now, first, false, "", err
	}
	return s, now, first, empty, warning, nil
}

// final says why no new login may follow an error, or "".
func final(err error) string {
	e := (*chat.Error)(nil)
	if !errors.As(err, &e) {
		return ""
	}
	switch {
	case e.Type == chat.LoginType && e.Condition == "not-authorized":
		return "the server does not accept the password (not-authorized). put the right one into password_file"
	case e.Type == chat.LoginType && !e.Transient():
		return "the server refuses the login: " + e.Error()
	case e.Type == chat.StreamType && e.Condition == "conflict":
		return "another program logged in as the bot with the same resource (conflict). find the second bridge and end it. an admin who ended the session looks the same"
	}
	return ""
}

// down is for a session that ended or is of no more use, and for a login that failed. s is
// nil for a login. What belongs to an older session changes nothing.
func (b *Bridge) down(s *chat.Session, err error) error {
	if s != b.net.s {
		return nil
	}
	now := time.Now()
	if s != nil {
		s.Cut()
		if e := s.Err(); final(e) != "" {
			err = e // why the server ended it counts more than what failed because of that
		}
		b.addStrangers()
		b.net.s, b.net.ears = nil, nil
		if now.Sub(b.net.at) >= steady {
			b.net.fails = 0
		}
	}
	if why := final(err); why != "" {
		// A new login would fail too, or end the other program, which then does the same.
		b.store.Halt = &halt{At: wall(now), Why: why}
		return Stop{errors.Join(errors.New(b.store.Halt.String()), b.save())}
	}
	if errors.Is(err, chat.ErrArchive) {
		return Stop{err}
	}
	wait := chance(b.backoff(b.net.fails))
	level := slog.LevelDebug // one warning for each outage
	if b.net.fails == 0 {
		level = slog.LevelWarn
	}
	b.net.fails++
	b.net.after = now.Add(wait)
	b.log.Log(context.Background(), level, "no connection to the server", "error", err, "retry_in", wait.Round(time.Millisecond))
	if b.gone(err) {
		return b.save()
	}
	return nil
}

// gone notes a server that is away. It reports if that is new.
func (b *Bridge) gone(why error) bool {
	l := &b.store.Link
	fault := strings.ToValidUTF8(why.Error(), "")
	if !l.Online && l.Fault == fault {
		return false
	}
	if l.Online || l.Since.IsZero() {
		l.Since = wall(time.Now())
	}
	l.Online, l.Fault = false, fault
	return true
}

// offline is for the end of the bridge.
func (b *Bridge) offline(why error) error {
	if why == nil {
		why = errors.New("the bridge was stopped")
	}
	b.gone(why)
	return b.save()
}

// leave ends the session in the normal way.
func (b *Bridge) leave() {
	if b.net.s != nil {
		b.net.s.Close()
	}
}

// heard takes what the ears have: a bell, and how many strangers there were.
func (b *Bridge) heard() {
	e := b.net.ears
	if e == nil {
		return
	}
	e.lock.Lock()
	defer e.lock.Unlock()
	if e.bell {
		b.in.next, b.in.again, b.in.rang = time.Time{}, true, b.in.rang || e.order
		e.bell, e.order = false, false
	}
}

// accept lets the owners see the bot online who asked for it. Nobody else gets an answer.
// A request that gets lost here comes again at the next login.
func (b *Bridge) accept() {
	e, s := b.net.ears, b.net.s
	e.lock.Lock()
	all := slices.Sorted(maps.Keys(e.requests))
	clear(e.requests)
	e.lock.Unlock()
	for _, o := range all {
		b.log.Info("accepted the contact request of an owner", "owner", o)
		b.start(func() func() error {
			_ = s.Accept(o) // a failed write ends the session
			return func() error { return nil }
		})
	}
}

// wake sees that the computer slept. The connection is dead then most of the time, and the
// look that it starts finds that out.
func (b *Bridge) wake(now time.Time) {
	if last := b.net.last; !last.IsZero() && slept(now.Sub(last), wall(now).Sub(wall(last))) {
		b.woke()
	}
	b.net.last = now
}

// woke also asks the server for its time, because the clock behind now stops in a sleep.
func (b *Bridge) woke() {
	b.log.Info("the computer slept, so the bridge looks at the connection")
	b.in.next, b.net.after, b.net.ask = time.Time{}, time.Time{}, !b.net.base.IsZero()
}

// slept compares two clocks: awake stops while the computer sleeps, and the one on the wall
// does not.
func slept(awake, onTheWall time.Duration) bool { return onTheWall-awake > 10*time.Second }

func (b *Bridge) addStrangers() {
	if e := b.net.ears; e != nil {
		e.lock.Lock()
		defer e.lock.Unlock()
		b.net.strangers += e.strangers
		e.strangers = 0
	}
}

// countStrangers writes one line for all strangers of some time, with a number and no
// address.
func (b *Bridge) countStrangers(now time.Time) {
	b.addStrangers()
	if b.net.strangers > 0 && (b.net.counted.IsZero() || now.Sub(b.net.counted) >= strangerWait) {
		b.log.Info("dropped messages of strangers", "count", b.net.strangers)
		b.net.strangers, b.net.counted = 0, now
	}
}
