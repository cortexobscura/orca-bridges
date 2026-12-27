package bridge

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

var (
	errDeadline = context.DeadlineExceeded
	errDead     = errors.New("core ended: someone@relay.example.org")
	errCrash    = errors.New("the bridge crashed")
)

// world is the part of the fake database for messages, with the relay and the
// phone of the owner behind it. The mutex of the database guards it.
type world struct {
	list []uint32 // the chat with the owner, in the order of core
	last uint32   // the newest id
	jobs []uint32 // what core will send
	// relay is "" when all is well, "away" with no network, or "errors".
	relay string
	phone []string // the texts that the owner sees, each message one time
	seen  map[uint32]bool
	emoji map[uint32]string
	// broken has the errors of Message, by id.
	broken map[uint32]error
	// values are the config keys that run compares.
	values map[string]string
	// noKeys is how many reads of the keys fail.
	noKeys int
	// hang names a method that gives no answer.
	hang string
	// calls has the names of all calls. at runs at both sides of each one.
	calls []string
	at    func(point string)
	// timer is the one of the chat, for messages that disappear, and ends has the
	// time of the ones whose timer runs.
	timer time.Duration
	ends  map[uint32]int64
	// strip is what core does to the text of a message that it sends.
	strip func(string) string
}

// enter is the begin of each call: it fails when core is dead or hangs.
func (f *fakeCore) enter(ctx context.Context, method string) error {
	f.db.mu.Lock()
	f.db.calls = append(f.db.calls, method)
	for id, end := range f.db.ends {
		if time.Now().Unix() >= end {
			f.db.erase(id)
			delete(f.db.ends, id)
		}
	}
	at, hangs := f.db.at, f.db.hang == method
	f.db.mu.Unlock()
	if at != nil {
		at("before " + method)
	}
	if hangs {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.done:
		}
	}
	select {
	case <-f.done:
		return errDead
	default:
		return ctx.Err()
	}
}

func (f *fakeCore) leave(method string) {
	f.db.mu.Lock()
	at := f.db.at
	f.db.mu.Unlock()
	if at != nil {
		at("after " + method)
	}
}

func (f *fakeCore) Done() <-chan struct{} { return f.done }

// Kill loses the jobs: the messages stay as waiting and are never sent.
func (f *fakeCore) Kill() {
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	select {
	case <-f.done:
	default:
		f.db.jobs = nil
		close(f.done)
	}
}

func (f *fakeCore) MessageIDs(ctx context.Context, _, chat uint32) ([]uint32, error) {
	if err := f.enter(ctx, "MessageIDs"); err != nil {
		return nil, err
	}
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	if chat != 111 {
		f.t.Errorf("the chat %d was read", chat)
	}
	return slices.Clone(f.db.list), nil
}

func (f *fakeCore) Notice(ctx context.Context, _, chat uint32) error {
	if err := f.enter(ctx, "Notice"); err != nil {
		return err
	}
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	if err := f.err("Notice"); err != nil {
		return err
	}
	for id, m := range f.db.messages {
		if m.ChatID == chat && m.State == deltachat.StateFresh {
			m.State = 13
			f.db.messages[id] = m
			if f.db.timer != 0 {
				f.db.ends[id] = time.Now().Add(f.db.timer).Unix()
			}
		}
	}
	return nil
}

func (f *fakeCore) Expiry(ctx context.Context, _, id uint32) (int64, error) {
	if err := f.enter(ctx, "Expiry"); err != nil {
		return 0, err
	}
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	return f.db.ends[id], nil
}

func (f *fakeCore) Send(ctx context.Context, _, chat uint32, text string, quoted uint32) (uint32, error) {
	if err := f.enter(ctx, "Send"); err != nil {
		return 0, err
	}
	f.db.mu.Lock()
	err := f.fail["Send"]
	if quoted != 0 && !slices.Contains(f.db.list, quoted) {
		err = &deltachat.RPCError{Code: -1, Message: "no quoted message"}
	}
	if err != nil {
		f.db.mu.Unlock()
		return 0, err
	}
	if f.db.strip != nil {
		text = f.db.strip(text)
	}
	id := f.db.add(deltachat.Message{ChatID: chat, FromID: deltachat.SelfID, Text: text, State: deltachat.StatePending})
	f.db.jobs = append(f.db.jobs, id)
	f.db.work()
	f.db.mu.Unlock()
	f.leave("Send")
	return id, nil
}

func (f *fakeCore) Resend(ctx context.Context, _ uint32, ids ...uint32) error {
	if err := f.enter(ctx, "Resend"); err != nil {
		return err
	}
	f.db.mu.Lock()
	for _, id := range ids {
		m := f.db.messages[id]
		m.State = deltachat.StatePending
		f.db.messages[id] = m
		f.db.jobs = append(f.db.jobs, id)
	}
	f.db.work()
	f.db.mu.Unlock()
	f.leave("Resend")
	return nil
}

func (f *fakeCore) React(ctx context.Context, _, id uint32, emoji string) error {
	if err := f.enter(ctx, "React"); err != nil {
		return err
	}
	f.db.mu.Lock()
	err := f.fail["React"]
	if err == nil {
		f.db.emoji[id] = emoji
	}
	f.db.mu.Unlock()
	f.leave("React")
	return err
}

func (f *fakeCore) Config(_ context.Context, _ uint32, key string) (string, error) {
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	return f.db.values[key], f.err("Config")
}

func (f *fakeCore) UnsetConfig(_ context.Context, _ uint32, key string) error {
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	f.db.config = append(f.db.config, key)
	delete(f.db.values, key)
	return f.err("UnsetConfig")
}

func (f *fakeCore) MaybeNetwork(ctx context.Context) error { return f.enter(ctx, "MaybeNetwork") }

// add puts a message at the end of the chat. The caller has the mutex.
func (d *database) add(m deltachat.Message) uint32 {
	d.last++
	if m.Timestamp == 0 {
		m.Timestamp = time.Now().Unix()
	}
	if m.DownloadState == "" {
		m.DownloadState = deltachat.DownloadDone
	}
	if m.ViewType == "" {
		m.ViewType = "Text"
	}
	if m.State == 0 {
		m.State = deltachat.StateFresh
	}
	d.messages[d.last] = m
	if m.ChatID == 111 {
		d.list = append(d.list, d.last)
	}
	return d.last
}

// work sends what core has a job for. The caller has the mutex.
func (d *database) work() {
	if d.relay == "away" {
		return
	}
	for _, id := range d.jobs {
		m := d.messages[id]
		m.State = deltachat.StateFailed
		if d.relay == "" {
			m.State = deltachat.StateDelivered
			if !d.seen[id] { // the same Message-ID is one message
				d.seen[id] = true
				d.phone = append(d.phone, m.Text)
			}
		}
		d.messages[id] = m
	}
	d.jobs = nil
}

// change edits the fake database while a bridge runs.
func (x *fixture) change(f func(d *database)) {
	x.db.mu.Lock()
	defer x.db.mu.Unlock()
	f(x.db)
}

func (x *fixture) phone() (texts []string) {
	x.change(func(d *database) { texts = slices.Clone(d.phone) })
	return texts
}

// current is the newest core.
func (x *fixture) current() *fakeCore {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.core
}

// fail has the errors by method. It is for the time when no bridge runs.
func (x *fixture) fail() map[string]error { return x.current().fail }

// write is the owner who writes a message. Without an event, only a look finds
// it.
func (x *fixture) write(m deltachat.Message, event bool) (id uint32) {
	if m.ChatID == 0 {
		m.ChatID, m.FromID = 111, 11
	}
	x.change(func(d *database) { id = d.add(m) })
	if event {
		x.current().events <- deltachat.Event{Kind: deltachat.IncomingMsg, ChatID: m.ChatID, MsgID: id}
	}
	return id
}

// safeLog is the log of a bridge.
type safeLog struct {
	mu sync.Mutex
	bytes.Buffer
}

func (l *safeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Buffer.Write(p)
}

func (l *safeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Buffer.String()
}

// paired is a fixture with an account and the owner 11. The code message has the
// id 20.
func paired(t *testing.T) *fixture {
	t.Helper()
	x := newFixture(t)
	x.setup(t)
	x.orca = newOrca()
	// Without an answer of their own, the tests are about the side of the owner,
	// and Orca does not run.
	x.orca.offline = true
	x.config.Bot, x.config.Workspace, x.config.OrcaBin = botID, workspace, "/bin/false"
	d := x.db
	d.seen, d.emoji, d.broken = map[uint32]bool{}, map[uint32]string{}, map[uint32]error{}
	d.ends = map[uint32]int64{}
	d.config = nil
	d.last = 19
	d.add(deltachat.Message{ChatID: 111, FromID: 11, Text: "the code"})
	x.edit(t, func(s *state) {
		s.adopt(Owner{Contact: 11, Chat: 111, Floor: 20, Fingerprints: [2]string{"BOT", "KEY11"}})
	})
	return x
}

func (x *fixture) edit(t *testing.T, f func(s *state)) {
	t.Helper()
	s, err := x.loadState()
	if err != nil {
		t.Fatal(err)
	}
	f(&s)
	if err := x.saveState(s); err != nil {
		t.Fatal(err)
	}
}

func (x *fixture) saved(t *testing.T) state {
	t.Helper()
	s, err := x.loadState()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// running starts a bridge, runs f and stops the bridge. It works only in a
// synctest bubble.
func (x *fixture) running(t *testing.T, change func(b *Bridge), f func()) error {
	t.Helper()
	b, err := newBridge(x.Folder, slog.New(slog.NewTextHandler(&x.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	x.stop = cancel
	b.orca = x.orca
	if x.orca.offline {
		b.state.Outage = &outage{Since: b.now(), Told: true}
	}
	if change != nil {
		change(b)
	}
	end := make(chan error, 1)
	go func() { end <- b.run(ctx) }()
	synctest.Wait()
	f()
	cancel()
	return <-end
}

// nap lets the bridge work for a time, and then waits until it is idle, so that a
// test can read what the fake has.
func nap(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}
