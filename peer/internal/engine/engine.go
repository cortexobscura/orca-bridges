// Package engine takes the orders of a peer, does them, and sends the own ones. What it
// decides is saved before it acts, so a crash at any moment loses and doubles nothing.
package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/peer/internal/job"
	"github.com/cortexobscura/orca-bridges/peer/internal/message"
	"github.com/cortexobscura/orca-bridges/peer/internal/model"
)

const (
	maxAge     = 3 * 24 * time.Hour // of an order, and of a message that does not go out
	maxAhead   = 10 * time.Minute   // how wrong the clock of the peer can be
	keepIDs    = 60 * 24 * time.Hour
	keepSeen   = 20_000 // entries in the ledger, about 1.3 MB. 60 days with full caps are 13,320
	keepOwn    = 2_000  // own orders, less than 1 MB. 60 days with full caps are 1,200
	maxRefused = 20     // answers a day to orders that did not run
	maxOwn     = 10     // own orders a day for each job
	maxTries   = 3      // runs of one job. more than one only after a crash
	maxGone    = 3      // times that a message is gone from the transport before it went out
	resendWait = time.Minute
	maxOutbox  = 20              // messages that wait. with more, no job begins
	sendPause  = 2 * time.Second // a relay takes about 60 messages a minute
)

// noAnswer is the status of an own order that expired here. No peer can send it.
const noAnswer = "no_answer"

// Keys are the keys of the four that were paired.
type Keys struct {
	Self, Peer string
	People     [2]string
}

func (k Keys) all() []string {
	all := []string{k.Self, k.Peer, k.People[0], k.People[1]}
	slices.Sort(all)
	return all
}

// Engine is one side.
type Engine struct {
	dir       string
	transport Transport
	keys      Keys
	jobs      job.Jobs
	log       *slog.Logger
	unlock    func()

	// These are what a test changes.
	now   func() time.Time
	pause func(context.Context) error
	point func(name string) // a place where a test kills the engine
	step  func() error
	sync  func(*os.File) error

	st      state
	list    job.List
	listErr string
	behind  bool                 // the log has the line about a clock that went back
	given   map[uint64]time.Time // when this process gave a message to the transport
}

// Open takes the folder of the bridge, and ends a model run that a killed one left
// behind. Begin comes before it, one time for each pairing, with the same id.
func Open(dir, pairing string, t Transport, keys Keys, log *slog.Logger) (*Engine, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be a folder that only you can open: run chmod 700 on it", dir)
	}
	if four := keys.all(); four[0] == "" || len(slices.Compact(four)) != 4 {
		return nil, errors.New("the pairing does not have four different keys")
	}
	unlock, err := Lock(filepath.Join(dir, "lock"))
	if err != nil {
		return nil, err
	}
	e := &Engine{dir: dir, transport: t, keys: keys, log: log, unlock: unlock,
		now: time.Now, pause: pause, point: func(string) {}, step: func() error { return nil }, sync: (*os.File).Sync, given: map[uint64]time.Time{}}
	if err = model.EndOld(dir); err == nil {
		e.st, err = stateOf(dir, pairing)
	}
	if err != nil {
		e.Close()
		return nil, err
	}
	e.jobs.Web = job.DirectWeb()
	if e.jobs.Model, err = model.Load(dir, log); err != nil {
		log.Error("there is no model, so check-pr is off", "error", err)
	}
	return e, nil
}

// UseWeb puts something else in the place of the web, for a test.
func (e *Engine) UseWeb(w http.RoundTripper) { e.jobs.Web = w }

// OnStep sets what is called after each message in a round, because a round with many of
// them can take long.
func (e *Engine) OnStep(f func() error) { e.step = f }

// Lock takes a lock file. It is free again after the returned function, or when the
// process ends.
func Lock(path string) (unlock func(), err error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- own folder
	if err != nil {
		return nil, err
	}
	if err = statefile.Lock(lock, statefile.IsHeld); err != nil {
		_ = lock.Close()
		if statefile.IsHeld(err) {
			err = ErrRunning
		}
		return nil, err
	}
	return func() { statefile.Release(lock) }, nil
}

// ErrRunning is the error of Lock when another one has it.
var ErrRunning = errors.New("another orca-peer works in this folder now")

// Close gives the folder back.
func (e *Engine) Close() { e.unlock() }

func pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(sendPause):
		return nil
	}
}

func (e *Engine) save() error { return save(filepath.Join(e.dir, stateFile), e.st, e.sync) }

// Round does all that there is to do now, with one job at most. After an error the
// engine must be opened again, with a new connection to the transport.
func (e *Engine) Round(ctx context.Context) error {
	if err := e.hear(ctx); err != nil {
		return err
	}
	arrived, change, err := e.look(ctx)
	if err != nil {
		return err
	}
	if change != "" {
		return e.stop(change)
	}
	same, err := e.same(ctx)
	if err != nil {
		return err
	}
	if same {
		e.readList()
		for _, m := range arrived {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := e.take(m); err != nil {
				return err
			}
		}
		e.st.forget(keepHandled, math.MaxUint64)
	}
	if err := e.tidy(); err != nil || !same {
		return err
	}
	if err := e.takeOrders(); err != nil {
		return err
	}
	// One job in each round, so that its answer goes out before the next one.
	if len(e.st.Jobs) > 0 && len(e.st.Outbox) < maxOutbox {
		if same, err := e.same(ctx); err != nil || !same {
			return err
		}
		if err := e.work(ctx); err != nil {
			return err
		}
	}
	return e.send(ctx)
}

// readList reads the job list again in each round. A list that cannot be read allows
// nothing.
func (e *Engine) readList() {
	list, err := job.LoadList(filepath.Join(e.dir, listFile))
	e.list = list
	text := ""
	if err != nil {
		text = err.Error()
	}
	if text != "" && text != e.listErr {
		e.log.Error("the peer may order nothing", "error", text)
	}
	e.listErr = text
}

type arrival struct {
	id uint64
	Message
}

const (
	whyChanged = "something in the group was changed"
	whyPast    = "somebody was in the group for some time"
)

// look returns the messages that were not handled, and why the engine must stop, or "".
// A note about a change counts also when a second change took the first one back, and so
// does somebody who was in the group since the last look and left no note.
func (e *Engine) look(ctx context.Context) (arrived []arrival, change string, err error) {
	ids, err := e.transport.Messages(ctx, e.st.From)
	if err != nil {
		return nil, "", err
	}
	slices.Sort(ids)
	for _, id := range ids {
		if !e.st.isNew(id) {
			continue
		}
		m, err := e.transport.Message(ctx, id)
		if errors.Is(err, ErrGone) {
			continue
		}
		if err != nil && !errors.Is(err, ErrUnreadable) {
			return nil, "", err
		}
		switch {
		case err != nil:
			e.st.handle(id)
			e.log.Error("a message cannot be loaded, and is skipped after a yes", "message", id, "error", err)
			change = "a message cannot be loaded. it can be a note about a change"
		case m.Change:
			e.st.handle(id)
			change = whyChanged
		case m.Ready:
			arrived = append(arrived, arrival{id, m})
		}
		if err := e.step(); err != nil {
			return nil, "", err
		}
	}
	past, err := e.transport.Past(ctx)
	if err != nil {
		return nil, "", err
	}
	for _, key := range past {
		if change == "" && !slices.Contains(e.st.Past, key) {
			change = whyPast
		}
	}
	// Like a note, it counts one time. A later yes is for all who are in the list. Who is
	// not in it any more counts again.
	e.st.Past = past
	return arrived, change, nil
}

// stop ends all sends and jobs until a yes. It also gives a stop that is there a new
// id, because a yes for the changes before says nothing about this one.
func (e *Engine) stop(why string) error {
	e.st.Stopped, e.st.Stop = why, message.NewID()
	e.log.Warn("stopped", "why", why, "stop", e.st.Stop)
	return e.save()
}

// same tells if the group is still the one that was paired, with no change since the
// last look. It is false while the engine is stopped, too.
func (e *Engine) same(ctx context.Context) (bool, error) {
	if e.st.Stopped != "" {
		return false, nil
	}
	equal, change, err := e.group(ctx)
	switch {
	case err != nil:
		return false, err
	case !equal:
		return false, e.stop("the members are not the four that were paired")
	case change != "":
		return false, e.stop(change)
	}
	return true, nil
}

// group looks at the members, and then for notes, so that it also sees a change that
// was taken back. The other new messages wait for the next round.
func (e *Engine) group(ctx context.Context) (equal bool, change string, err error) {
	members, err := e.transport.Members(ctx)
	if err != nil {
		return false, "", err
	}
	members = slices.Sorted(slices.Values(members))
	_, change, err = e.look(ctx)
	return slices.Equal(members, e.keys.all()), change, err
}

// hear takes the file with the word of the owner. It counts one time, for the stop
// that it names, and only when the group has the four again and nothing was changed
// since that stop.
func (e *Engine) hear(ctx context.Context) error {
	path := filepath.Join(e.dir, yesFile)
	raw, err := strict.ReadFile(path, yesFile, 1<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var stop string
	if err == nil {
		err = strict.Decode(raw, &stop)
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	if err != nil || e.st.Stopped == "" || stop != e.st.Stop {
		e.log.Warn("a yes was refused", "why", "it is not for this stop")
		return nil
	}
	equal, change, err := e.group(ctx)
	switch {
	case err != nil:
		return err
	case change != "":
		return e.stop(change)
	case !equal:
		e.log.Warn("a yes was refused", "why", "the members are not the four")
		return nil
	}
	e.st.Stopped, e.st.Stop = "", ""
	e.log.Info("the owner said yes")
	return e.save()
}

// take handles one message. All that it causes is saved together with it.
func (e *Engine) take(m arrival) error {
	e.point("read")
	e.st.handle(m.id)
	e.st.forget(keepHandled, m.id) // not more, because the later ones still wait
	switch m.Key {
	case e.keys.Self:
		// A crash came before its id was saved.
		for n := range e.st.Outbox {
			if i := &e.st.Outbox[n]; i.Msg == 0 && i.Text == m.Text {
				i.Msg = m.id
				e.log.Info("found", "id", i.ID)
			}
		}
	case e.keys.Peer:
		if err := e.read(m); err != nil {
			return err
		}
	default:
		// What a person writes is for people.
		e.log.Info("ignored", "message", m.id)
	}
	if err := e.save(); err != nil {
		return err
	}
	e.point("saved")
	return e.step()
}

func (e *Engine) read(m arrival) error {
	if m.Altered {
		e.log.Warn("unreadable", "message", m.id, "why", "it was edited or forwarded")
		return nil
	}
	in, err := message.Decode(m.Text)
	if err != nil {
		// The error can have words of the peer, and a bot can read the log.
		e.log.Warn("unreadable", "message", m.id, "why", "it is not an order or an answer in the right form")
		return nil
	}
	if in.Kind == message.Answer {
		return e.answered(in)
	}
	e.accept(in)
	return nil
}

// accept puts an order of the peer into the job list, or answers it at once. Only an
// order that has one of these effects goes into the ledger, and the caps limit both. So
// a peer cannot fill the ledger.
func (e *Engine) accept(in message.Message) {
	if _, twice := e.st.Seen[in.ID]; twice {
		e.log.Info("repeated", "id", in.ID)
		return
	}
	e.today()
	refuse := func(err error) {
		e.log.Warn("refused", "id", in.ID, "why", err)
		if e.st.Used["refused"] < maxRefused {
			e.st.Used["refused"]++
			e.st.Seen[in.ID] = e.now()
			e.reply(in.ID, "", err)
		}
	}
	if age := e.now().Sub(in.Sent); age > maxAge {
		refuse(message.Refusal{Status: message.Expired, Text: "the order is too old"})
		return
	} else if age < -maxAhead {
		refuse(message.Refusal{Status: message.Failed, Text: "the order is from the future. look at the clocks"})
		return
	}
	if _, err := e.jobs.Prepare(e.list, in.Job, in.Input); err != nil {
		refuse(err)
		return
	}
	if e.st.Used["in "+in.Job] >= e.list[in.Job].Day {
		// The peer reads this one time a day for each job, and then nothing.
		e.log.Warn("over the limit", "id", in.ID)
		if e.st.Used["told "+in.Job] == 0 {
			e.st.Used["told "+in.Job]++
			e.st.Seen[in.ID] = e.now()
			e.reply(in.ID, "", message.Refusal{Status: message.Limit, Text: "no more of this job today"})
		}
		return
	}
	e.st.Used["in "+in.Job]++
	e.st.Seen[in.ID] = e.now()
	e.st.Jobs = append(e.st.Jobs, accepted{Order: in})
	e.log.Info("accepted", "id", in.ID, "job", in.Job)
}

// today starts the caps again on a new day. A clock that goes back gives no new ones: the
// caps of the later day count until it comes.
func (e *Engine) today() {
	day := e.now().UTC().Format(time.DateOnly)
	if day > e.st.Day {
		e.st.Day, e.st.Used = day, map[string]int{}
	}
	back := day < e.st.Day
	if back && !e.behind {
		e.log.Error("the clock went back, so there are no new caps before the day that it had", "today", day, "caps of", e.st.Day)
	}
	e.behind = back
}

// answered keeps an answer in a file for the owner. It starts nothing. An answer that
// comes after the order expired is marked as late, and counts one time too.
func (e *Engine) answered(in message.Message) error {
	o, ours := e.st.Orders[in.Re]
	if !ours || o.Status != "" && o.Status != noAnswer {
		e.log.Warn("an answer was dropped", "id", in.ID, "ours", ours)
		return nil
	}
	late := o.Status == noAnswer
	o.Status = in.Status
	if err := e.write(in.Re, o, in.Text, late); err != nil {
		return err
	}
	e.st.Orders[in.Re] = o
	e.log.Info("answer", "order", in.Re, "status", in.Status, "late", late)
	return nil
}

// write makes the file for the owner. After a crash it is written again. A terminal
// can show the file: it has no control characters, and none that nobody sees.
func (e *Engine) write(id string, o own, text string, late bool) error {
	if err := os.MkdirAll(filepath.Join(e.dir, answers), 0o700); err != nil {
		return err
	}
	err := save(filepath.Join(e.dir, answers, id+".json"), answerFile{Order: id, Job: o.Job, Input: o.Input,
		Status: o.Status, Late: late, At: e.now().UTC(), Text: plain(secret.Clean(text))}, e.sync)
	e.point("written")
	return err
}

// tidy closes what is too old. It forgets only what is old and also too much, so that
// one moment with a wrong clock does not empty the ledger.
func (e *Engine) tidy() error {
	changed := false
	for id, o := range e.st.Orders {
		if e.now().Sub(o.Sent) > maxAge && o.Status == "" {
			o.Status = noAnswer
			if err := e.write(id, o, "", false); err != nil {
				return err
			}
			e.st.Orders[id] = o
			e.log.Warn("an order got no answer", "id", id)
			changed = true
		}
	}
	forgot := forgetOld(e.st.Orders, keepOwn, func(o own) time.Duration { return e.now().Sub(o.Sent) })
	changed = forgetOld(e.st.Seen, keepSeen, func(at time.Time) time.Duration { return e.now().Sub(at) }) || forgot || changed
	// Here and not in work, because a job can wait for a yes or for a full outbox.
	e.st.Jobs = slices.DeleteFunc(e.st.Jobs, func(a accepted) bool {
		old := e.now().Sub(a.Order.Sent) > maxAge
		if old {
			e.log.Warn("a job waited for too long", "id", a.Order.ID)
			e.reply(a.Order.ID, "", message.Refusal{Status: message.Expired, Text: "the order waited for too long"})
			changed = true
		}
		return old
	})
	e.st.Outbox = slices.DeleteFunc(e.st.Outbox, func(i item) bool {
		old := e.now().Sub(i.At) > maxAge
		if old {
			e.log.Warn("a message did not go out", "id", i.ID)
			changed = true
		}
		return old
	})
	if !changed {
		return nil
	}
	return e.save()
}

// forgetOld deletes the oldest entries over the number to keep, when they are older than
// keepIDs.
func forgetOld[T any](all map[string]T, keep int, age func(T) time.Duration) (changed bool) {
	if len(all) <= keep {
		return false
	}
	ids := slices.SortedFunc(maps.Keys(all), func(a, b string) int { return cmp.Compare(age(all[b]), age(all[a])) })
	for _, id := range ids[:len(all)-keep] {
		if age(all[id]) > keepIDs {
			delete(all, id)
			changed = true
		}
	}
	return changed
}

// reply queues an answer. With an error, its status and text are the answer.
func (e *Engine) reply(re, text string, err error) {
	status := message.Done
	if err != nil {
		var r message.Refusal
		if !errors.As(err, &r) {
			r = message.Refusal{Status: message.Failed, Text: "the job failed"}
		}
		status, text = r.Status, r.Text
	}
	e.queue(message.Message{Kind: message.Answer, ID: message.NewID(), Re: re, Status: status,
		Text: message.Cut(secret.New().Redact(secret.Clean(text)))})
}

func (e *Engine) queue(m message.Message) {
	m.Version, m.Sent = 1, e.now().UTC()
	text, err := message.Encode(m)
	if err != nil { // Cut and the check of an order leave no such case
		e.log.Error("a message was lost", "id", m.ID, "error", err)
		return
	}
	e.st.Outbox = append(e.st.Outbox, item{ID: m.ID, Text: text, At: e.now()})
}

// takeOrders queues what the owner of this side wants from the peer.
func (e *Engine) takeOrders() error {
	files, err := filepath.Glob(filepath.Join(e.dir, orders, "*.json"))
	if err != nil {
		return err
	}
	for _, file := range files {
		if err := e.order(file); err != nil {
			return err
		}
		if err := os.Remove(file); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) order(file string) error {
	id := strings.TrimSuffix(filepath.Base(file), ".json")
	if _, there := e.st.Orders[id]; there {
		return nil // a crash came before the file was removed
	}
	raw, err := strict.ReadFile(file, "the order", 4<<10)
	var r request
	if err == nil {
		err = strict.Decode(raw, &r)
	}
	if err == nil {
		err = job.Check(r.Job, r.Input)
	}
	if err != nil || !message.ValidID(id) {
		e.log.Error("an order of the owner was dropped", "file", filepath.Base(file), "error", err)
		return nil
	}
	e.today()
	o := own{Job: r.Job, Input: r.Input, Sent: e.now().UTC()}
	if e.st.Used["out "+r.Job] >= maxOwn {
		e.log.Warn("over the own limit", "id", id)
		o.Status = message.Limit
		return e.write(id, o, "no more orders of this job today", false)
	}
	e.st.Used["out "+r.Job]++
	e.st.Orders[id] = o
	e.queue(message.Message{Kind: message.Order, ID: id, Job: r.Job, Input: r.Input})
	e.log.Info("ordered", "id", id, "job", r.Job)
	if err := e.save(); err != nil {
		return err
	}
	e.point("ordered")
	return nil
}

// work does the first job. After a crash in it, it runs again: a job only reads public
// pages, and nothing of it was sent. The tries are saved before the run, so a kill loop
// ends.
func (e *Engine) work(ctx context.Context) error {
	in := &e.st.Jobs[0]
	text := ""
	// The list can be another one than when the order came.
	run, err := e.jobs.Prepare(e.list, in.Order.Job, in.Order.Input)
	switch {
	case in.Tries >= maxTries:
		err = message.Refusal{Status: message.Failed, Text: "the job was stopped too many times"}
	case err == nil:
		in.Tries++
		if err := e.save(); err != nil {
			return err
		}
		e.log.Info("run", "id", in.Order.ID, "job", in.Order.Job, "try", in.Tries)
		e.point("running")
		text, err = run(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		e.point("ran")
	}
	e.log.Info("worked", "id", in.Order.ID, "error", err)
	e.reply(in.Order.ID, text, err)
	e.st.Jobs = slices.Delete(e.st.Jobs, 0, 1)
	if err := e.save(); err != nil {
		return err
	}
	e.point("queued")
	return nil
}

// send gives the messages to the transport, one after the other, and looks at the group
// before each one. A message is done when the relay has it.
func (e *Engine) send(ctx context.Context) error {
	for n := 0; n < len(e.st.Outbox); {
		i := &e.st.Outbox[n]
		done, err := false, error(nil)
		if i.Msg != 0 {
			done, err = e.follow(ctx, i)
		} else {
			if err := e.pause(ctx); err != nil {
				return err
			}
			if same, err := e.same(ctx); err != nil || !same {
				return err
			}
			e.point("checked")
			err = e.give(ctx, i)
		}
		if err != nil {
			return err
		}
		if !done {
			n++
			continue
		}
		e.st.Outbox = slices.Delete(e.st.Outbox, n, n+1)
		if err := e.save(); err != nil {
			return err
		}
	}
	return nil
}

// give sends a message. When a crash came during an earlier send, take has looked for
// the message, and did not find it.
func (e *Engine) give(ctx context.Context, i *item) error {
	e.point("sending")
	id, err := e.transport.Send(ctx, i.Text)
	if err != nil {
		return err
	}
	e.point("sent")
	e.log.Info("gave", "id", i.ID)
	i.Msg, e.given[id] = id, e.now()
	return e.save()
}

// follow returns true when nothing more is to do for a message. A transport can keep a
// message and lose the job to send it, so after a start each one that waits is sent
// again.
func (e *Engine) follow(ctx context.Context, i *item) (bool, error) {
	m, err := e.transport.Message(ctx, i.Msg)
	if err != nil && !errors.Is(err, ErrGone) && !errors.Is(err, ErrUnreadable) {
		return false, err
	}
	if err != nil || m.Key != e.keys.Self || m.Text != i.Text {
		// A person or a timer deleted it, and nobody knows if it went out. The peer
		// drops a second one by its id.
		e.log.Warn("a message is gone", "id", i.ID)
		i.Msg = 0
		i.Gone++
		return i.Gone >= maxGone, e.save()
	}
	if m.Out == Delivered {
		e.log.Info("delivered", "id", i.ID)
		return true, nil
	}
	at, ours := e.given[i.Msg]
	if ours && (m.Out == Waiting || e.now().Sub(at) < resendWait) {
		return false, nil
	}
	// This writes the message for the members of now, so they are looked at.
	if same, err := e.same(ctx); err != nil || !same {
		return false, err
	}
	e.given[i.Msg] = e.now()
	e.log.Info("resent", "id", i.ID)
	return false, e.transport.Resend(ctx, i.Msg)
}
