package bridge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/peer/internal/delta"
	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
	"github.com/cortexobscura/orca-bridges/peer/internal/hint"
	"github.com/cortexobscura/orca-bridges/peer/internal/job"
	"github.com/cortexobscura/orca-bridges/peer/internal/message"
	"github.com/cortexobscura/orca-bridges/peer/internal/model"
)

const (
	roundPause = 2 * time.Second
	retryFirst = time.Second
	retryMax   = time.Minute
	slept      = time.Minute // a pause that took so much longer was a sleep of the computer
)

func (f *Folder) setBlock() (id string, err error) {
	b := block{ID: message.NewID(), At: time.Now().UTC()}
	return b.ID, statefile.Writer{Sync: f.sync}.Save(f.in(blockedFile), b)
}

// round is run.json: what the running program says about itself. The lock alone only says
// that something runs.
type round struct {
	At time.Time `json:"at"` // of the last good round, or of the start
	// Works is true when the last round was good and core had a connection.
	Works bool `json:"works"`
}

const (
	roundFile = "run.json"
	roundSave = 10 * time.Second // while nothing changes
	// A good round must not be older. A job can need more than four minutes for its model,
	// and some more for its pages.
	roundAge = 2 * time.Minute
	jobAge   = 10 * time.Minute
)

// good notes the end of a round, or that there is none. A power cut may lose it.
func (f *Folder) good(last *round, works bool) error {
	now := f.now()
	if age := now.Sub(last.At); works == last.Works && age >= 0 && age < roundSave {
		return nil
	}
	*last = round{now.UTC(), works}
	return statefile.Writer{Sync: func(*os.File) error { return nil }}.Save(f.in(roundFile), *last)
}

// noRound says that what has the lock now is not run.
func (f *Folder) noRound() error {
	err := os.Remove(f.in(roundFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// program says what the program does now, and if it does its work.
func (f *Folder) program(busy bool) (text string, ok bool) {
	if !f.running() {
		return "does not run", false
	}
	raw, err := strict.ReadFile(f.in(roundFile), roundFile, 1<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return "does not run now, because setup or pair is open", false
	}
	var last round
	if err == nil {
		err = strict.Decode(raw, &last)
	}
	limit := roundAge
	if busy {
		limit = jobAge
	}
	at := last.At.Local().Format(time.DateTime)
	switch age := f.now().Sub(last.At); {
	case err != nil:
		return "runs, but nobody knows if it works: " + err.Error(), false
	case !last.Works:
		return "is open, but does not work now: it has no connection to the relay, or an error comes again and again. the log says more", false
	case age > limit || age < -limit:
		return "hangs. it did nothing since " + at + ". end it, and start it again", false
	}
	return "runs, and worked at " + at, true
}

// ready returns the pairing when the owner said yes to it and there is no block.
func (f *Folder) ready() (pairing, error) {
	p, err := f.load()
	switch {
	case err != nil:
		return p, err
	case f.blocked().ID != "":
		return p, errBlocked
	case !p.complete():
		return p, errNotPaired
	}
	return p, nil
}

// Run works until ctx ends, the owner blocks the peer, or something needs the owner. After
// each other error it starts core and the engine again.
func (f *Folder) Run(ctx context.Context) error {
	unlock, err := f.lock()
	if err != nil {
		return err
	}
	defer unlock()
	p, err := f.ready()
	if err != nil {
		return err
	}
	f.log.Info("start")
	worked, last := false, round{}
	if err := f.good(&last, false); err != nil {
		return err
	}
	for wait := retryFirst; ; wait = min(2*wait, retryMax) {
		begin := time.Now()
		err := f.session(ctx, p, &last, func() { worked = true })
		switch {
		case f.blocked().ID != "":
			f.log.Warn("stopped by a block of the owner")
			return errBlocked
		case ctx.Err() != nil:
			f.log.Info("end")
			return nil
		case !worked, errors.Is(err, delta.ErrNoBot), errors.Is(err, delta.ErrNoGroup), errors.Is(err, delta.ErrNotSelf):
			f.log.Error("end", "error", err)
			return err
		}
		if time.Since(begin) > retryMax {
			wait = retryFirst
		}
		f.log.Warn("the connection ended, and begins again", "error", err, "in", wait.String())
		if err := f.good(&last, false); err != nil {
			return err
		}
		// A block does not wait for the next try.
		for end := time.Now().Add(wait); time.Now().Before(end) && ctx.Err() == nil && f.blocked().ID == ""; {
			select {
			case <-ctx.Done():
			case <-time.After(blockLook):
			}
		}
	}
}

// session is one core with one engine, until the first error. begun is called when both
// could be opened.
func (f *Folder) session(ctx context.Context, p pairing, last *round, begun func()) error {
	l, err := f.open(ctx, "")
	if err != nil {
		return err
	}
	defer l.end()
	if l.account == 0 {
		return errNoAccount
	}
	g, err := delta.Open(ctx, l, l.account, p.Chat, p.Self, func() error {
		if f.blocked().ID != "" {
			return errBlocked
		}
		return nil
	})
	if err != nil {
		return err
	}
	e, err := engine.Open(f.dir, p.ID, g, p.keys(), f.log)
	if err != nil {
		return err
	}
	defer e.Close()
	if f.web != nil {
		e.UseWeb(f.web)
	}
	e.OnStep(func() error { return f.good(last, true) })
	begun()
	// A block also ends a job that runs, and not only core.
	ctx, cancel := l.while(ctx)
	defer cancel()
	if err := l.online(ctx, func() { f.log.Warn("there is no connection to the relay yet") }); err != nil {
		return err
	}
	f.log.Info("connected")
	for {
		if err := e.Round(ctx); err != nil {
			return err
		}
		connection, err := l.Connectivity(ctx, l.account)
		if err != nil {
			return err
		}
		if err := f.good(last, connection >= deltachat.Connected); err != nil {
			return err
		}
		// An event only says "look now". A change of the group is one too, also when its
		// note was deleted at once.
		before := f.now()
		if _, err := l.next(ctx, roundPause); err != nil {
			return err
		}
		for more := true; more; {
			select {
			case _, more = <-l.events:
			default:
				more = false
			}
		}
		if f.now().Sub(before) > slept {
			return errors.New("the computer slept")
		}
	}
}

// Ask leaves an order for the peer. The running program sends it.
func (f *Folder) Ask(name string, input []byte) error {
	if _, err := f.ready(); err != nil {
		return err
	}
	id, err := engine.Place(f.dir, name, input)
	if err != nil {
		return err
	}
	f.say("order %s", id)
	f.say("the answer comes into %s", filepath.Join(f.dir, "answers", id+".json"))
	if !f.running() {
		f.say("the program does not run now, so the order waits. to start it: %s", hint.Command("run"))
	}
	return nil
}

// Allow is the yes of the owner for one stop.
func (f *Folder) Allow(stop string) error {
	if err := engine.Yes(f.dir, stop); err != nil {
		return err
	}
	f.say("the yes counts when the group has the four again, and nothing was changed since this stop. to see that: %s", hint.Command("status"))
	return nil
}

func (f *Folder) running() bool {
	unlock, err := f.lock()
	if err == nil {
		unlock()
	}
	return errors.Is(err, engine.ErrRunning)
}

// Status says what is there, with no secret. It does not start core. ok is false when
// something is missing or does not run.
func (f *Folder) Status() (ok bool, err error) {
	p, err := f.load()
	if err != nil {
		return false, err
	}
	say := func(name, format string, args ...any) { f.say("%-9s %s", name+":", fmt.Sprintf(format, args...)) }
	ok = true
	if p.Owner == "" {
		say("setup", "not complete. run %s", hint.Command("setup"))
		return false, nil
	}
	switch {
	case p.complete():
		say("paired", "since %s, with the code %s", p.Paired.Local().Format(time.DateTime), code(p.keys(), f.rounds))
	case p.Role != "":
		say("paired", "no. a pairing has begun. to go on with it: %s", hint.Command("pair"))
	default:
		say("paired", "no. run %s", hint.Command("pair"))
	}
	ok = p.complete()
	if b := f.blocked(); b.ID != "" {
		say("blocked", "since %s. the way back is %s", b.At.Local().Format(time.DateTime), hint.Command("pair"))
		ok = false
	}
	var state engine.Report
	if p.complete() {
		if state, err = engine.Look(f.dir, p.ID); err != nil {
			say("state", "%v", err)
			ok = false
		} else {
			say("waiting", "%d jobs of the peer, %d messages to go out, %d own orders with no answer", state.Jobs, state.Messages, state.Open)
		}
	}
	if state.Why != "" {
		say("stopped", "%s", state.Why)
		say("", "look at the members in your app. when all is right: %s", hint.Command("allow", state.Stop))
		ok = false
	}
	list, err := job.LoadList(f.in("jobs.json"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		say("jobs", "there is no jobs.json, so the peer may order nothing")
	case err != nil:
		say("jobs", "the peer may order nothing: %v", err)
	default:
		say("jobs", "%d on the list", len(list))
	}
	m, err := model.Load(f.dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	switch {
	case err != nil:
		say("check-pr", "off: %v", err)
	case m == nil:
		say("check-pr", "off, because there is no model.json")
	default:
		say("check-pr", "has a model. it runs only when it is on the list")
	}
	text, works := f.program(state.Busy)
	say("program", "%s", text)
	ok = ok && works
	say("log", "%s", LogPath(f.dir))
	return ok, nil
}
