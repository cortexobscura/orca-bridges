package bridge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/peer/internal/delta"
	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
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

func (f *Folder) setBlock() error {
	return statefile.Writer{Sync: f.sync}.Save(f.in(blockedFile), block{ID: message.NewID(), At: time.Now().UTC()})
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
	worked := false
	for wait := retryFirst; ; wait = min(2*wait, retryMax) {
		begin := time.Now()
		err := f.session(ctx, p, func() { worked = true })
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
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

// session is one core with one engine, until the first error. begun is called when both
// could be opened.
func (f *Folder) session(ctx context.Context, p pairing, begun func()) error {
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
	e, err := engine.Open(f.dir, g, p.keys(), f.log)
	if err != nil {
		return err
	}
	defer e.Close()
	if f.web != nil {
		e.UseWeb(f.web)
	}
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
		// An event only says "look now". A change of the group is one too, also when its
		// note was deleted at once.
		before := time.Now().Round(0)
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
		if time.Now().Round(0).Sub(before) > slept {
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
		f.say("orca-peer run does not work now, so the order waits")
	}
	return nil
}

// Allow is the yes of the owner for one stop.
func (f *Folder) Allow(stop string) error {
	if err := engine.Yes(f.dir, stop); err != nil {
		return err
	}
	f.say("the yes counts when the group has the four again, and nothing was changed since this stop. orca-peer status shows it")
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
		say("setup", "not complete. run orca-peer setup")
		return false, nil
	}
	switch {
	case p.complete():
		say("paired", "since %s, with the code %s", p.Paired.Local().Format(time.DateTime), code(p.keys(), f.rounds))
	case p.Role != "":
		say("paired", "no. a pairing has begun. orca-peer pair goes on with it")
	default:
		say("paired", "no. run orca-peer pair")
	}
	ok = p.complete()
	if b := f.blocked(); b.ID != "" {
		say("blocked", "since %s. the way back is orca-peer pair", b.At.Local().Format(time.DateTime))
		ok = false
	}
	why, stop, err := engine.Stopped(f.dir)
	if err != nil {
		return false, err
	}
	if why != "" {
		say("stopped", "%s", why)
		say("", "look at the members in your app. when all is right: orca-peer allow %s", stop)
		ok = false
	}
	jobs, messages, open, err := engine.Counts(f.dir)
	if err != nil {
		return false, err
	}
	say("waiting", "%d jobs of the peer, %d messages to go out, %d own orders with no answer", jobs, messages, open)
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
	if f.running() {
		say("program", "runs")
	} else {
		say("program", "does not run")
		ok = false
	}
	say("log", "%s", LogPath(f.dir))
	return ok, nil
}
