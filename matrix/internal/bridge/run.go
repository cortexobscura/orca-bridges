package bridge

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"sync"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/secret"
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
	// lookEach is how often the bridge asks again who is in the room, while it is not
	// for the owner and the bot alone. An answer can be wrong for a moment.
	lookEach = 5 * time.Minute
	// awayAfter is how long the homeserver must be away for the status to say it.
	awayAfter = time.Minute
	// Tuwunel makes each wait for news at least 5 seconds long, when its settings do not
	// say another time. An answer with nothing in it that takes between these two times,
	// although the bridge asked for no wait, is a sign of that. One that takes longer is
	// the sign of another problem.
	idleMin = 4500 * time.Millisecond
	idleMax = 8 * time.Second
)

// tokenWaits are the pauses after a homeserver has refused the login of the bot. One
// time is no proof that the login has ended: a homeserver with a fault of its own can
// say it too. When it still says it after the last pause, only the owner can help.
var tokenWaits = []time.Duration{30 * time.Second, 270 * time.Second}

func backoff(fails int) time.Duration { return min(retryMin<<min(fails, 16), retryMax) }

// homeserver is the part of matrix.Client that the bridge uses.
type homeserver interface {
	Listen(ctx context.Context, wait time.Duration, wake <-chan struct{}, take func(matrix.Batch) error) error
	Put(ctx context.Context, transaction string, o matrix.Out) (string, error)
	Read(ctx context.Context, event string) (matrix.Refusal, error)
	HasKey(ctx context.Context, session string) (bool, error)
	Alone(ctx context.Context) (bool, error)
	Leave(ctx context.Context, room string) error
}

// Bridge connects the owner with the bot. One goroutine has all of it, also the
// homeserver, which can do only one thing at a time. A call to Orca runs in a
// goroutine of its own, and hands its result back as a function, see start.
type Bridge struct {
	folder  *Folder
	home    homeserver
	orca    Orca
	secrets secret.Filter
	log     *slog.Logger
	state   state
	// changed says that the state in memory is newer than the file, and failed is
	// the first error of a save. Nothing is saved after it.
	changed bool
	failed  error

	// The tests replace these. The clock is the one on the wall, because the other
	// one can stand still while a machine sleeps.
	now   func() time.Time
	save  func(state) error
	pause func(ctx context.Context, d time.Duration, wake <-chan struct{})
	// drift returns how far the two clocks went apart since the last call.
	drift func() time.Duration

	// The rest a restart may forget.

	// looked says that the bridge has asked who is in the room since its start.
	looked   bool
	lookedAt time.Time
	// current is true after a good sync that is not older than a sleep of the
	// machine. After syncBy nothing waits for it any more.
	current bool
	syncBy  time.Time
	// fails counts the syncs in a row with no good end, failing is when that began,
	// and before homeAfter nothing asks the homeserver.
	fails     int
	failing   time.Time
	homeAfter time.Time
	// refusals counts how often the homeserver refused the login since the last good
	// sync. See tokenWaits.
	refusals int
	// idled says that the log has the warning about idleMin.
	idled bool
	// wakeAt is when the bridge has something to do, also with no news. See at.
	wakeAt  time.Time
	leaving bool
	leaveAt time.Time // not before this time, see leaveShare
	// tried is when a waiting message was asked for, since its key is there.
	tried map[string]tries

	sendAfter time.Time // the outbox waits until then
	sendFails int
	bot       bot

	// pending counts the calls to Orca that run. results has what they gave back, and
	// wake says that there is something in it.
	pending int
	lock    sync.Mutex
	results []func() error
	wake    chan struct{}
}

// start makes outside calls in a goroutine. The loop runs what it returns.
func (b *Bridge) start(call func() func() error) {
	b.pending++
	go func() {
		result := call()
		b.lock.Lock()
		b.results = append(b.results, result)
		b.lock.Unlock()
		select {
		case b.wake <- struct{}{}:
		default:
		}
	}()
}

// apply runs the results that are there, and says if there was one.
func (b *Bridge) apply() (news bool, err error) {
	select {
	case <-b.wake:
	default:
	}
	b.lock.Lock()
	list := b.results
	b.results = nil
	b.lock.Unlock()
	for _, result := range list {
		b.pending--
		err = errors.Join(err, result())
	}
	return len(list) > 0, err
}

// at makes the wait for news end at this time.
func (b *Bridge) at(t time.Time) {
	if t.Before(b.wakeAt) {
		b.wakeAt = t
	}
}

type tries struct{ first, last time.Time }

// Stop is an error that a new start cannot repair, so a service must not try.
type Stop struct{ error }

// Unwrap gives the cause.
func (s Stop) Unwrap() error { return s.error }

// Reason is an error of Run for the log of a service: with no name of a person or
// a room, which the text of the library can have.
func Reason(err error) string {
	switch {
	case errors.Is(err, matrix.ErrToken):
		return explain(matrix.ErrToken).Error()
	case errors.Is(err, matrix.ErrDamaged):
		return explain(matrix.ErrDamaged).Error()
	case errors.Is(err, matrix.ErrStore):
		return matrix.Why(err)
	}
	return err.Error()
}

// stopFor makes a Stop of an error of a file whose content is wrong. When the system
// could not read the file, such as with too many open files, the next try can be good.
func stopFor(err error) error {
	if _, system := errors.AsType[syscall.Errno](err); err == nil || system {
		return err
	}
	if _, system := errors.AsType[*fs.PathError](err); system {
		return err
	}
	return Stop{err}
}

// ready reads the state and says what run still needs. It is a Stop when only a
// command of the owner can end it, and none when a repair of config.json is enough.
func (f *Folder) ready() (s state, err error) {
	if s, err = f.loadState(); err != nil {
		return s, stopFor(err)
	}
	saved, _, err := matrix.ReadSaved(f.dir)
	if err != nil {
		return s, stopFor(err)
	}
	if what := f.config.missing(); what != "" && !f.deaf {
		return s, errors.New(what)
	}
	switch {
	case saved.MasterKey == "":
		return s, Stop{errSetup}
	case saved.User != f.config.Bot || saved.Homeserver != f.config.Homeserver:
		return s, explain(matrix.ErrOther)
	case !f.fits(s.Pairing, saved.MasterKey):
		if p := s.Pairing; p != nil {
			other := *p
			if other.Owner = f.config.Owner; f.fits(&other, saved.MasterKey) {
				return s, errOwner
			}
		}
		return s, Stop{errPair}
	}
	return s, nil
}

// Ready says what keeps run from working, as far as that can be seen with no
// homeserver. It changes nothing.
func (f *Folder) Ready(ctx context.Context) error {
	_, err := f.ready()
	if err == nil {
		// a bridge that works all the time can keep others from a look.
		if _, err = matrix.ReadKeys(ctx, f.dir); errors.Is(err, matrix.ErrChanging) {
			err = nil
		}
		err = explain(err)
	}
	if err == nil {
		err = f.checkTwin()
	}
	return err
}

// Run connects the owner with the bot until ctx ends. The log gets the names of
// events and states, but no text, no Matrix ID, no room and no key.
func (f *Folder) Run(ctx context.Context, log *slog.Logger) error {
	unlock, err := f.lock(lockOfRun)
	if errors.Is(err, errTwin) {
		// not tried again: the copy must not take over when the other one ends.
		err = Stop{err}
	}
	if err != nil {
		return err
	}
	defer unlock()
	s, err := f.ready()
	if err != nil {
		return err
	}
	c, err := matrix.Open(ctx, f.dir, f.options())
	if ctx.Err() != nil {
		if err == nil {
			c.Close()
		}
		return nil // a stop is no error
	}
	if errors.Is(err, matrix.ErrNoLogin) || errors.Is(err, matrix.ErrLostStore) || errors.Is(err, matrix.ErrDamaged) {
		return Stop{explain(err)}
	}
	if err != nil {
		return explain(err)
	}
	defer c.Close()
	if err = c.Use(s.Pairing.Pairing); err != nil {
		return err
	}
	own, err := matrix.Secrets(f.dir)
	if err != nil {
		return err
	}
	log.Info("kali-matrix runs")
	return newBridge(f, c, orca.New(f.config.OrcaBin), s, log, own...).run(ctx)
}

var (
	errPair  = errors.New("there is no pairing that fits config.json and the keys of the bot: run kali-matrix pair")
	errOwner = errors.New(`the pairing is with another owner than config.json says: correct "owner" there, or run kali-matrix pair for a new one`)
)

func newBridge(f *Folder, home homeserver, o Orca, s state, log *slog.Logger, secrets ...string) *Bridge {
	b := &Bridge{
		folder: f, home: home, orca: o, secrets: secretsOf(secrets...), state: s, log: log, save: f.saveState,
		now: func() time.Time { return time.Now().Round(0) },
		pause: func(ctx context.Context, d time.Duration, wake <-chan struct{}) {
			select {
			case <-ctx.Done():
			case <-wake:
			case <-time.After(d):
			}
		},
		drift: drift(), tried: map[string]tries{}, leaving: len(s.Leave) > 0, wake: make(chan struct{}, 1),
	}
	b.bot = newBot(b.now())
	return b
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

func (b *Bridge) run(ctx context.Context) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		if late := b.finish(); err == nil {
			err = late
		}
	}()
	b.syncBy = b.now().Add(upTime)
	if err = b.begin(); err != nil {
		return err
	}
	for ctx.Err() == nil {
		if err = b.round(ctx); err != nil {
			if ctx.Err() != nil && b.failed == nil {
				return nil // the end can come in the middle of anything
			}
			return err
		}
	}
	return nil
}

// finish waits for the calls to Orca that run, and keeps their results.
func (b *Bridge) finish() (err error) {
	for {
		// first what is there: somebody else can have taken its signal.
		_, late := b.apply()
		if err = cmp.Or(err, late); b.pending == 0 {
			return err
		}
		<-b.wake
	}
}

// round is what came back from Orca, one sync, and the work that they leave. An
// error of it is one that a new start, or the user, must repair.
func (b *Bridge) round(ctx context.Context) error {
	news, err := b.apply()
	if err != nil {
		return err
	}
	if err = b.listen(ctx, news); err != nil {
		return err
	}
	b.wakeAt = b.now().Add(pollTime)
	b.rewind(b.now())
	if b.current {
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
	}
	b.expire(b.now())
	b.settle(b.now())
	if !b.folder.deaf {
		b.expireQuestions(b.now())
		b.lapse(b.now())
		if err = b.work(ctx); err != nil {
			return err
		}
		if err = b.send(ctx); err != nil {
			return err
		}
	}
	return b.commit()
}

// listen waits for news of the homeserver, or until there is something else to do.
// After a result of Orca it asks and does not wait, so that what goes out next is not
// older than what the homeserver knows.
func (b *Bridge) listen(ctx context.Context, result bool) error {
	start, wait, wake, news := b.now(), pollTime, b.wake, false
	if left := b.homeAfter.Sub(start); left > 0 {
		if !result {
			b.pause(ctx, min(left, max(pollMin, b.wakeAt.Sub(start))), wake)
		}
		return nil
	}
	if !b.current || result {
		wait, wake = 0, nil // what is there already
	} else {
		if b.leaving {
			wait = min(wait, max(0, b.leaveAt.Sub(start)))
		}
		wait = min(wait, max(pollMin, b.wakeAt.Sub(start)))
	}
	err := b.home.Listen(ctx, wait, wake, func(batch matrix.Batch) error {
		news = len(batch.Messages)+len(batch.Refused)+len(batch.Deleted)+len(batch.Invites) > 0 || batch.Room
		b.noteIdle(batch.Idle)
		return b.take(ctx, batch)
	})
	took := b.now().Sub(start)
	if fatal := b.fatal(err); fatal != nil {
		return fatal
	}
	woke := b.drift() >= slept
	if woke {
		b.bot.wakeUp(b.now())
		b.sendAfter = time.Time{}
	}
	if errors.Is(err, matrix.ErrCut) {
		if woke {
			b.current, b.syncBy = false, b.now().Add(upTime)
		}
		return nil
	}
	if woke || err != nil && b.current {
		b.current, b.syncBy = false, b.now().Add(upTime)
	}
	s := &b.state
	if err != nil {
		if b.fails == 0 {
			b.failing = start
		}
		if !errors.Is(err, matrix.ErrToken) { // that one has pauses of its own
			again := backoff(b.fails)
			b.homeAfter = b.now().Add(again)
			b.log.Warn("no good sync", "reason", matrix.Why(err), "retry_in", again)
		}
		b.fails++
		if s.Away.IsZero() && b.now().Sub(b.failing) >= awayAfter {
			s.Away, b.changed = b.failing, true
		}
		return nil
	}
	if b.fails > 0 {
		b.log.Info("the homeserver answers again")
	}
	if !s.Away.IsZero() {
		s.Away, b.changed = time.Time{}, true
	}
	b.fails, b.refusals, b.current = 0, 0, !woke
	if !news && wait > 0 && took >= 0 && took < pollMin {
		b.pause(ctx, pollMin, b.wake)
	}
	return nil
}

// noteIdle warns one time in each run when the homeserver waits although it was asked
// not to. There is such a sync before each question and before each part of an answer.
func (b *Bridge) noteIdle(took time.Duration) {
	if b.idled || took < idleMin || took >= idleMax {
		return
	}
	b.idled = true
	b.log.Warn("the homeserver waits before it says that there is nothing new, and this makes each question and each answer slower",
		"took", took.Round(100*time.Millisecond), "setting", "timeout_min under [global.client.sync] of tuwunel, see the readme")
}

// fatal returns an error after which the bridge must end. The next start goes on
// from the disk. After a refusal of the login it first makes the pauses of tokenWaits,
// and returns nil for them.
func (b *Bridge) fatal(err error) error {
	switch {
	case b.failed != nil:
		return b.failed
	case errors.Is(err, matrix.ErrDamaged):
		return Stop{explain(err)}
	case errors.Is(err, matrix.ErrStore):
		return err
	case errors.Is(err, matrix.ErrToken):
		return b.refused(err)
	}
	return nil
}

func (b *Bridge) refused(err error) error {
	waits := b.folder.tokenWaits
	if b.refusals >= len(waits) {
		return Stop{explain(err)}
	}
	wait := waits[b.refusals]
	b.refusals++
	b.homeAfter = b.now().Add(wait)
	if b.current {
		b.current, b.syncBy = false, b.now().Add(upTime)
	}
	b.log.Warn("the homeserver refused the login of the bot", "retry_in", wait, "tries_left", len(waits)-b.refusals+1)
	return nil
}
