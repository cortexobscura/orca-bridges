package bridge

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

const (
	// pollTime is how long the homeserver waits for news in one sync.
	pollTime = 30 * time.Second
	// An answer with no news that comes this early must not make a busy loop.
	pollMin  = time.Second
	retryMin = time.Second
	retryMax = time.Minute
	// The clock on the wall goes on while a machine sleeps, and the other one stands
	// still. So much between the two in one sync is a sleep, or a clock that was set.
	// What the answer says can be from before that.
	slept = 15 * time.Second
	// Anybody can invite the bot, and the messages of the owner must not wait for the
	// refusals. After some of them, the bridge does other work for leaveShare times
	// as long.
	leaveShare = 10
)

// homeserver is the part of matrix.Client that the bridge uses.
type homeserver interface {
	Next(ctx context.Context, wait time.Duration, take func(matrix.Batch) error) error
	Read(ctx context.Context, event string) (matrix.Refusal, error)
	HasKey(ctx context.Context, session string) (bool, error)
	Alone(ctx context.Context) (bool, error)
	Leave(ctx context.Context, room string) error
}

// Bridge takes what the owner writes. One goroutine has all of it, also the
// homeserver, which can do only one thing at a time.
type Bridge struct {
	folder *Folder
	home   homeserver
	log    *slog.Logger
	state  state
	// changed says that the state in memory is newer than the file, and failed is
	// the first error of a save. Nothing is saved after it.
	changed bool
	failed  error

	// The tests replace these. The clock is the one on the wall, because the other
	// one can stand still while a machine sleeps.
	now   func() time.Time
	save  func(state) error
	pause func(context.Context, time.Duration)
	// drift returns how far the two clocks went apart since the last call.
	drift func() time.Duration

	// The rest a restart may forget.

	// looked says that the bridge has asked who is in the room since its start.
	looked bool
	// missed says that a message of this batch was not taken, because the room was not
	// for the owner and the bot alone.
	missed bool
	// current is true after a good sync that is not older than a sleep of the
	// machine. After syncBy nothing waits for it any more.
	current bool
	syncBy  time.Time
	fails   int
	leaving bool
	leaveAt time.Time // not before this time, see leaveShare
	// tried is when a waiting message was asked for, since its key is there.
	tried map[string]tries
}

type tries struct{ first, last time.Time }

// Run takes the messages of the owner until ctx ends, and keeps them in state.json.
// The log gets the names of events and states, but no text, no Matrix ID, no room
// and no key.
//
// There is no command for it yet, because nothing brings the messages to the bot.
func (f *Folder) Run(ctx context.Context, log *slog.Logger) error {
	unlock, err := f.lock("run")
	if err != nil {
		return err
	}
	defer unlock()
	s, err := f.loadState()
	if err != nil {
		return err
	}
	saved, _, err := matrix.ReadSaved(f.dir)
	if err != nil {
		return err
	}
	switch {
	case saved.MasterKey == "":
		return errSetup
	case saved.User != f.config.Bot || saved.Homeserver != f.config.Homeserver:
		return explain(matrix.ErrOther)
	case !f.fits(s.Pairing, saved.MasterKey):
		return errPair
	}
	c, err := matrix.Open(ctx, f.dir, f.options())
	if ctx.Err() != nil {
		if err == nil {
			c.Close()
		}
		return nil // a stop is no error
	}
	if err != nil {
		return explain(err)
	}
	defer c.Close()
	if err = c.Use(s.Pairing.Pairing); err != nil {
		return err
	}
	log.Info("kali-matrix runs")
	return newBridge(f, c, s, log).run(ctx)
}

var errPair = errors.New("there is no pairing that fits config.json and the keys of the bot: run kali-matrix pair")

func newBridge(f *Folder, home homeserver, s state, log *slog.Logger) *Bridge {
	return &Bridge{
		folder: f, home: home, state: s, log: log, save: f.saveState,
		now: func() time.Time { return time.Now().Round(0) },
		pause: func(ctx context.Context, d time.Duration) {
			select {
			case <-ctx.Done():
			case <-time.After(d):
			}
		},
		drift: drift(), tried: map[string]tries{}, leaving: len(s.Leave) > 0,
	}
}

func drift() func() time.Duration {
	last := time.Now()
	return func() time.Duration {
		now := time.Now()
		d := now.Round(0).Sub(last.Round(0)) - now.Sub(last)
		last = now
		return d.Abs()
	}
}

// commit saves the state if it has changed. After an error the file is older than
// the memory, so nothing may follow.
func (b *Bridge) commit() error {
	if b.failed != nil || !b.changed {
		return b.failed
	}
	b.folder.step("before state")
	if b.failed = b.save(b.state); b.failed == nil {
		b.changed = false
		b.folder.step("state")
	}
	return b.failed
}

func (b *Bridge) run(ctx context.Context) error {
	b.syncBy = b.now().Add(upTime)
	for ctx.Err() == nil {
		if err := b.round(ctx); err != nil {
			if ctx.Err() != nil && b.failed == nil {
				return nil // the end can come in the middle of anything
			}
			return err
		}
	}
	return nil
}

// round is one sync, and the work that it leaves. An error of it is one that a new
// start, or the user, must repair.
func (b *Bridge) round(ctx context.Context) error {
	start, wait, news := b.now(), pollTime, false
	if !b.current {
		wait = 0 // what is there already
	} else if b.leaving {
		wait = min(wait, max(0, b.leaveAt.Sub(start)))
	}
	err := b.home.Next(ctx, wait, func(batch matrix.Batch) error {
		news = len(batch.Messages)+len(batch.Refused)+len(batch.Deleted)+len(batch.Invites) > 0 || batch.Room
		return b.take(ctx, batch)
	})
	took := b.now().Sub(start)
	if fatal := b.fatal(err); fatal != nil {
		return fatal
	}
	woke := b.drift() >= slept
	if woke || err != nil && b.current {
		b.current, b.syncBy = false, b.now().Add(upTime)
	}
	if err != nil {
		again := min(retryMin<<min(b.fails, 16), retryMax)
		b.fails++
		b.log.Warn("no good sync", "reason", matrix.Why(err), "retry_in", again)
		b.pause(ctx, again)
		return nil
	}
	if b.fails > 0 {
		b.log.Info("the homeserver answers again")
	}
	b.fails, b.current = 0, !woke
	b.rewind(b.now())
	if b.leaving && !b.now().Before(b.leaveAt) {
		begin := b.now()
		b.leaving = false
		b.folder.leaveRooms(ctx, b.home, &b.state, func(string, ...any) {}, b.state.Leave...)
		b.leaveAt = b.now().Add(leaveShare * max(0, b.now().Sub(begin)))
		b.changed = true // leaveRooms only says it when it cannot save
	}
	if err = b.fatal(b.retry(ctx)); err != nil {
		return err
	}
	b.expire(b.now())
	b.settle(b.now())
	if err = b.commit(); err != nil {
		return err
	}
	if !news && wait > 0 && took >= 0 && took < pollMin {
		b.pause(ctx, pollMin)
	}
	return nil
}

// fatal returns an error after which the bridge must end. The next start goes on
// from the disk.
func (b *Bridge) fatal(err error) error {
	switch {
	case b.failed != nil:
		return b.failed
	case errors.Is(err, matrix.ErrStore), errors.Is(err, matrix.ErrToken):
		return explain(err)
	}
	return nil
}
