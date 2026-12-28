package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const (
	// An event can be lost, so the bridge reads the chat this often anyway.
	lookEach = 30 * time.Second
	tick     = time.Second
	// The pause after each message or reaction, for the limits of the relay.
	pause    = 2 * time.Second
	retryMin = time.Second
	retryMax = time.Minute
	// So many looks in a row with no answer mean that core hangs.
	maxMisses = 2
	// So many unclear errors with no good start of core between them are no short
	// fault. With the pauses, that is two minutes or more.
	maxUnclear = 8
	// A tick that comes this late means that the machine slept.
	slept = 15 * time.Second
)

// Run connects the owner with the bot until ctx ends. The log gets ids and
// states, but no text of a message, no address and no key.
func (f *Folder) Run(ctx context.Context, log *slog.Logger) error {
	unlock, err := f.lock(lockOfRun)
	if err != nil {
		return err
	}
	defer unlock()
	b, err := newBridge(f, log)
	if err != nil {
		return err
	}
	free, err := f.lockAccount(*b.state.Owner)
	if errors.Is(err, errTwin) {
		// Not tried again: the copy must not take over when the other one ends.
		err = Stop{err}
	}
	if err != nil {
		return err
	}
	defer free()
	log.Info("kali-delta runs", "core", deltachat.Version())
	return b.run(ctx)
}

// Stop is an error that a new start cannot repair, so a service must not try.
type Stop struct{ error }

// Unwrap gives the cause.
func (s Stop) Unwrap() error { return s.error }

// unclear is an error at the start of core that can be over at the next try, or
// stay until the operator repairs it. Its text has nothing that core said.
type unclear struct{ error }

func (u unclear) Unwrap() error { return u.error }

// Bridge connects the owner with the bot. Run owns all of its state; every other
// goroutine makes outside calls and hands the result back.
type Bridge struct {
	folder *Folder
	log    *slog.Logger
	state  state
	// failed is the first error of a save. Nothing is saved after it.
	failed error

	// The tests replace these.
	now  func() time.Time
	save func(state) error

	results chan func() error
	pending int

	// core is nil while there is none. It is replaced after each end.
	core                       Core
	account                    uint32
	events                     <-chan deltachat.Event
	born                       time.Time
	connecting                 bool
	connectAfter               time.Time
	connectFails               int
	unclears                   int  // since the last good start of core
	profiled                   bool // the name, the picture and the bio were compared
	lastTick                   time.Time
	looking, giving, stranging bool

	inbox  inbox
	outbox outbox

	orca Orca
	bot  bot
}

// ready reads the state and says what run still needs.
func (f *Folder) ready() (state, error) {
	s, err := f.loadState()
	if err == nil && s.Owner == nil {
		err = errors.New("there is no owner yet: run kali-delta pair")
	}
	if what := f.config.missing(); err == nil && what != "" {
		err = errors.New(what)
	}
	return s, err
}

// Ready says what keeps run from working, as far as that can be seen with no core.
func (f *Folder) Ready() error {
	s, err := f.ready()
	if err == nil {
		_, err = f.findCore()
	}
	if err == nil {
		err = f.checkTwin(*s.Owner)
	}
	return err
}

func newBridge(f *Folder, log *slog.Logger) (*Bridge, error) {
	s, err := f.ready()
	if err != nil {
		return nil, Stop{err}
	}
	return &Bridge{
		folder: f, log: log, state: s, save: f.saveState,
		// The wall clock, because the other one can stand still while a machine
		// sleeps.
		now:     func() time.Time { return time.Now().Round(0) },
		results: make(chan func() error),
		orca:    orca.New(f.config.OrcaBin),
		bot:     bot{recheck: true, oldWaits: time.Now().Round(0).Add(oldWait), noticed: map[string]*mailbox.Look{}, unread: mailbox.Unread{}, reacted: map[uint32]int{}, refused: map[uint32]time.Time{}},
		inbox:   inbox{fails: map[uint32]int{}, since: map[uint32]time.Time{}},
	}, nil
}

// start makes outside calls in a goroutine. Run applies what it returns.
func (b *Bridge) start(call func() func() error) {
	b.pending++
	go func() { b.results <- call() }()
}

// commit saves the state. After an error the file is older than the memory, so
// nothing may follow.
func (b *Bridge) commit() error {
	if b.failed == nil {
		b.failed = b.save(b.state)
	}
	return b.failed
}

func backoff(fails int) time.Duration { return min(retryMin<<min(fails, 16), retryMax) }

// reason is an error for the log. The text of core can have addresses, links and
// what it wrote to stderr, so it is left out.
func reason(err error) string {
	if e, ok := errors.AsType[*deltachat.RPCError](err); ok {
		return fmt.Sprintf("core refused the call with code %d", e.Code)
	}
	if e, ok := errors.AsType[unclear](err); ok {
		return e.Error()
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "core gave no answer in time"
	case errors.Is(err, context.Canceled):
		return "stopped"
	}
	return "core ended, or its answer was not usable"
}

// run works until ctx ends or an error needs the operator. The caller has the
// lock of the folder.
func (b *Bridge) run(ctx context.Context) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		// Calls that already started end, and their results are kept.
		for b.pending > 0 {
			if e := b.apply(<-b.results); err == nil {
				err = e
			}
		}
		if b.core != nil {
			b.core.Stop()
		}
	}()
	ticks := time.NewTicker(tick)
	defer ticks.Stop()
	b.lastTick = b.now()
	b.bot.began = b.lastTick
	if err := b.begin(); err != nil {
		return err
	}
	for {
		b.launch(ctx)
		var done <-chan struct{}
		if b.core != nil {
			done = b.core.Done()
		}
		select {
		case <-ctx.Done():
			return nil
		case apply := <-b.results:
			err = b.apply(apply)
		case e, ok := <-b.events:
			if ok {
				b.event(ctx, e)
			} else {
				b.events = nil // the looks go on without them
			}
		case <-done:
			b.ended()
		case <-ticks.C:
			b.clock(ctx)
			err = b.expire()
		}
		if err != nil {
			return err
		}
	}
}

func (b *Bridge) apply(result func() error) error {
	b.pending--
	return result()
}

// launch starts the calls that the state asks for, one of each kind at a time.
func (b *Bridge) launch(ctx context.Context) {
	now := b.now()
	if ctx.Err() != nil {
		return
	}
	b.work(ctx)
	if b.core == nil {
		if !b.connecting && !now.Before(b.connectAfter) {
			b.connect(ctx)
		}
		return
	}
	if !b.looking && !now.Before(b.inbox.after) {
		b.look(ctx)
	}
	if b.outbox.ready && !b.giving && !now.Before(b.outbox.after) {
		b.give(ctx)
	}
}

// connect starts core, checks that the owner is the same one, and goes online.
func (b *Bridge) connect(ctx context.Context) {
	b.connecting = true
	owner, profiled, pic := *b.state.Owner, b.profiled, b.state.Avatar
	b.start(func() func() error {
		var notes []string
		c, account, events, err := b.folder.connect(ctx, owner, func(c Core, account uint32) (err error) {
			if !profiled {
				pic, notes, err = b.folder.profile(ctx, c, account, pic)
			}
			return err
		})
		return func() error {
			b.connecting = false
			if errors.As(err, new(Stop)) {
				return err
			}
			if errors.As(err, new(unclear)) {
				if b.unclears++; b.unclears >= maxUnclear {
					return Stop{fmt.Errorf("%w (%d tries)", err, b.unclears)}
				}
			}
			if err != nil {
				b.retryCore(reason(err))
				return nil
			}
			b.unclears = 0
			now := b.now()
			b.core, b.account, b.events, b.born = c, account, events, now
			b.inbox.after, b.inbox.compare, b.inbox.misses = now, true, 0
			b.inbox.behind(now)
			b.inbox.unnoticed = true
			b.outbox.after, b.outbox.kept, b.outbox.again, b.outbox.ready = now, map[uint32]bool{}, nil, false
			b.log.Info("core runs")
			for _, note := range notes {
				b.log.Warn(note)
			}
			if b.profiled = true; pic != b.state.Avatar {
				b.state.Avatar = pic
				b.log.Info("the picture of the account was compared", "set", pic != nil && !pic.Refused)
				return b.commit()
			}
			return nil
		}
	})
}

// connect starts core for the owner. ready runs before core goes online.
func (f *Folder) connect(ctx context.Context, owner Owner, ready func(Core, uint32) error) (Core, uint32, <-chan deltachat.Event, error) {
	c, account, configured, err := f.open(ctx)
	if err != nil {
		return nil, 0, nil, err
	}
	var events <-chan deltachat.Event
	if !configured {
		err = Stop{errNoAccount}
	} else if err = owner.Check(ctx, c, account); errors.Is(err, errOtherOwner) {
		err = Stop{fmt.Errorf("%w: run kali-delta pair", err)}
	}
	if err == nil {
		err = ready(c, account)
	}
	if err == nil {
		events = Listen(ctx, c, account)
		err = c.StartIO(ctx, account)
	}
	if err != nil {
		c.Stop()
		return nil, 0, nil, err
	}
	return c, account, events, nil
}

// ended notes that core is gone.
func (b *Bridge) ended() {
	b.core, b.events = nil, nil
	if b.now().Sub(b.born) > retryMax {
		b.connectFails = 0
	}
	b.retryCore("core ended")
}

func (b *Bridge) retryCore(why string) {
	wait := backoff(b.connectFails)
	b.connectFails++
	b.connectAfter = b.now().Add(wait)
	b.log.Warn("core does not run", "reason", why, "retry_in", wait)
}

// clock finds a sleep of the machine. The connection of core can be dead after
// it, and core alone needs minutes to see that.
func (b *Bridge) clock(ctx context.Context) {
	now := b.now()
	jump := now.Sub(b.lastTick) - tick
	b.lastTick = now
	if jump > -slept && jump < slept {
		return
	}
	// A clock that was set back would make each wait longer.
	b.connectAfter, b.inbox.after, b.outbox.after = now, now, now
	b.bot.askAfter, b.bot.idleAfter, b.bot.checkAfter = now, now, now
	b.inbox.behind(now)
	clear(b.bot.refused)
	b.bot.mailSince, b.bot.faultSince = time.Time{}, time.Time{}
	b.bot.looked, b.bot.overdue = time.Time{}, time.Time{}
	if !b.bot.oldWaits.IsZero() {
		b.bot.oldWaits = now.Add(oldWait) // an old wait slept too
	}
	if b.core == nil {
		return
	}
	c := b.core
	b.start(func() func() error {
		err := c.MaybeNetwork(ctx)
		return func() error {
			if err != nil {
				b.log.Warn("core was not told about the network", "reason", reason(err))
			}
			return nil
		}
	})
}

// event uses the event of a message only as a sign to look now.
func (b *Bridge) event(ctx context.Context, e deltachat.Event) {
	if (e.Kind == deltachat.IncomingReaction || e.Kind == deltachat.ReactionsChanged) && b.core != nil &&
		e.ContactID == b.state.Owner.Contact && e.ChatID == b.state.Owner.Chat {
		b.reacted(ctx, e.MsgID, e.Reaction)
	}
	if e.Kind == deltachat.ImapInboxIdle {
		b.inbox.synced = true
	}
	if e.Kind != deltachat.IncomingMsg {
		return
	}
	if e.ChatID == b.state.Owner.Chat {
		b.inbox.after, b.inbox.compare = b.now(), true
		return
	}
	// Someone else, or a group. They get no answer and no reaction, and in a
	// flood not even a line in the log for each one.
	if b.stranging || b.core == nil {
		return
	}
	b.stranging = true
	c, account := b.core, b.account
	b.start(func() func() error {
		m, err := c.Message(ctx, account, e.MsgID)
		return func() error {
			b.stranging = false
			if err == nil && !m.IsInfo {
				b.log.Info("a message outside of the owner's chat is ignored", "contact", m.FromID)
			}
			return nil
		}
	})
}
