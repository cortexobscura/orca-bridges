package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

const (
	botID     = "00000000-0000-4000-8000-000000000001"
	homeID    = "00000000-0000-4000-8000-000000000002"
	workspace = "/a/workspace"
)

// maxBusy is how many rounds can follow each other with no pause. The clock of the
// test stands still in them, so without a limit a busy loop is a test with no end.
const maxBusy = 1000

func uuidOf(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-1%011d", n) }

var (
	errOffline = &orca.Error{Code: "runtime_unavailable", Unsent: true}
	errKilled  = errors.New("the process is dead")
	errCut     = errors.New("cut")
)

// sim is a bridge between a homeserver and an Orca of the test, with a clock that
// goes on only while the bridge waits. The two sides keep all when the bridge is
// killed. Calls to Orca run between two rounds, so each run is the same.
type sim struct {
	*Bridge
	t     *testing.T
	ctx   context.Context // of the rounds
	clock time.Time
	log   bytes.Buffer
	index uint // of the last text of the owner
	disk  []byte
	full  error // of each save

	// point is called at both sides of each effect, and the process dies at number
	// killAt of them. After that, nothing has an effect until the next start.
	points []string
	killAt int
	dead   bool

	lock sync.Mutex // the loop has it during a round
	// later has what happens at a time.
	later []event

	// the homeserver
	batches []matrix.Batch
	third   bool
	came    func()           // at the question who is there
	away    error            // of each request
	putErr  func(item) error // of one send, before it has an effect
	lost    bool             // the answer to the next send does not arrive
	got     []got            // what the owner has
	synced  bool             // there was a good sync in this run
	woken   time.Duration    // how long the machine slept since the last sync
	lag     time.Duration    // of each sync
	floor   time.Duration    // the shortest wait of a sync with no news

	// orca
	offline   bool
	junk      []orca.Message    // what each wait for mail gives at once
	waits     int               // how often it did
	slow      bool              // the bot answers before the send comes back
	calling   func(name string) // at the start of each call
	fail      map[string]error  // by the name of the call, before it has an effect
	broken    map[string]error  // the same, after it
	closed    map[string]bool   // the terminals that are gone
	made      int
	questions []asked
	mail      []letter
	turns     map[string]orca.Turn
	// reply is the bot: it gets the number of the question and gives its answer.
	reply func(n int) (string, bool)
	// held has the calls that wait for mail, and the sends that take the time hold.
	held []*waiter
	hold time.Duration
	// orphans has the ends of the waits for mail of a killed process, by terminal. Orca
	// gives new mail to the oldest wait.
	orphans map[string]time.Time
}

type waiter struct {
	box   string
	until time.Time
	ready chan struct{}
}

type event struct {
	at time.Time
	do func()
}

type got struct {
	key string
	matrix.Out
}

type asked struct{ id, chat, box, body string }

type letter struct {
	orca.Message
	box  string
	read bool
}

func newSim(t *testing.T) *sim {
	t.Helper()
	config := fmt.Sprintf(`{%s,"bot_id":%q,"mailbox_workspace":%q,"orca_bin":"/none"}`, good, botID, workspace)
	f, err := Open(folder(t, config), Options{Shared: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	s := state{Pairing: &pairing{Pairing: matrix.Pairing{Room: room, Owner: "@owner:example.org", MasterKey: "m", Word: "$word"}, BotKey: "b"}}
	if err = s.floor([]string{device}, device, 1); err != nil {
		t.Fatal(err)
	}
	w := &sim{t: t, ctx: t.Context(), clock: noon, index: 1, fail: map[string]error{}, broken: map[string]error{}, closed: map[string]bool{}, orphans: map[string]time.Time{}, turns: map[string]orca.Turn{}}
	w.Bridge = &Bridge{folder: f}
	w.write(s)
	w.begins()
	return w
}

// write is a save in the memory, which is faster. TestDamagedState has the file.
func (w *sim) write(s state) {
	b, err := json.Marshal(s)
	if err != nil {
		w.t.Fatal(err)
	}
	w.disk = b
}

// begins is a new process: only the files stay.
func (w *sim) begins() {
	w.t.Helper()
	var s state
	err := strict.Decode(w.disk, &s)
	if err != nil {
		w.t.Fatal(err)
	}
	w.lock.Lock()
	w.dead = true // the old one
	w.release()
	w.lock.Unlock()
	w.calls() // its calls must not see the new one
	w.dead, w.killAt, w.synced = false, 0, false
	w.Bridge = newBridge(w.folder, (*simHome)(w), (*simOrca)(w), s, slog.New(slog.NewTextHandler(&w.log, &slog.HandlerOptions{Level: slog.LevelDebug})), "the-own-token")
	w.now = func() time.Time { return w.clock }
	w.bot = newBot(w.clock)
	w.pause = func(_ context.Context, d time.Duration, _ <-chan struct{}) { w.wait(d) }
	w.drift = func() time.Duration {
		d := w.woken
		if w.woken = 0; d >= slept {
			w.synced = false // that sync can be from before the sleep
		}
		return d
	}
	w.save = func(s state) error {
		if !w.point("before save") {
			return errKilled
		}
		if w.full != nil {
			return w.full
		}
		w.write(s)
		if !w.point("save") {
			return errKilled
		}
		return nil
	}
	w.syncBy = w.clock.Add(upTime)
	if err = w.begin(); err != nil && !w.dead {
		w.t.Fatal(err)
	}
}

// point reports whether the process still lives after it.
func (w *sim) point(name string) bool {
	if w.dead {
		return false
	}
	w.points = append(w.points, name)
	if len(w.points) == w.killAt {
		w.dies()
	}
	return !w.dead
}

// dies is a kill -9. The calls to Orca are processes of their own, and live on.
func (w *sim) dies() {
	w.dead = true
	for _, h := range w.held {
		if h.box != "" {
			w.orphans[h.box] = h.until
		}
	}
}

func (w *sim) wait(d time.Duration) {
	end := w.clock.Add(d)
	for _, e := range w.later {
		if e.at.Before(end) {
			end = e.at
		}
	}
	for _, h := range w.held { // its result wakes the bridge
		if h.until.Before(end) {
			end = h.until
		}
	}
	if end.After(w.clock) {
		w.clock = end
	}
	w.happens()
}

func (w *sim) happens() {
	for i := 0; i < len(w.later); i++ {
		if e := w.later[i]; !e.at.After(w.clock) {
			w.later = slices.Delete(w.later, i, i+1)
			e.do()
			i = -1
		}
	}
}

func (w *sim) in(d time.Duration, do func()) { w.later = append(w.later, event{w.clock.Add(d), do}) }

// run lets the bridge work for so long. It returns the error that ended it.
func (w *sim) run(d time.Duration) error {
	w.t.Helper()
	busy, last := 0, w.clock
	for end := w.clock.Add(d); w.clock.Before(end) && !w.dead && w.ctx.Err() == nil; {
		if busy++; !w.clock.Equal(last) {
			busy, last = 0, w.clock
		}
		if busy > maxBusy {
			w.t.Fatalf("%d rounds with no pause", busy)
		}
		w.lock.Lock()
		err := w.round(w.ctx)
		w.release()
		w.lock.Unlock()
		if err != nil {
			return err
		}
		w.calls()
	}
	return nil
}

// release ends the waits for mail that have some, or whose time is over.
func (w *sim) release() {
	w.held = slices.DeleteFunc(w.held, func(h *waiter) bool {
		over := w.dead || w.closed[h.box] || w.offline || w.fail["Wait"] != nil || !w.clock.Before(h.until) ||
			slices.ContainsFunc(w.mail, func(l letter) bool { return l.box == h.box && !l.read })
		if over {
			close(h.ready)
		}
		return over
	})
}

// calls waits until all calls to Orca have a result, or wait for mail.
func (w *sim) calls() {
	for {
		w.lock.Lock()
		w.Bridge.lock.Lock()
		n := len(w.results) + len(w.held)
		w.Bridge.lock.Unlock()
		w.lock.Unlock()
		if n == w.pending {
			return
		}
		time.Sleep(10 * time.Microsecond)
	}
}

func (w *sim) works(d time.Duration) {
	w.t.Helper()
	if err := w.run(d); err != nil {
		w.t.Fatal(err)
	}
}

// says is a text of the owner.
func (w *sim) says(text string) string {
	w.index++
	m := matrix.Message{Event: fmt.Sprint("$", w.index), Session: device, Index: w.index, Text: text, Time: w.clock, Order: 1}
	w.batches = append(w.batches, matrix.Batch{Messages: []matrix.Message{m}})
	return m.Event
}

// asks is says, and then the time until the bot has it.
func (w *sim) asks(text string) (event string, q asked) {
	w.t.Helper()
	n := len(w.questions)
	event = w.says(text)
	w.works(quiet + 3*time.Second)
	if len(w.questions) != n+1 {
		w.t.Fatalf("the bot got %d questions for one text", len(w.questions)-n)
	}
	return event, w.questions[n]
}

// answer is the bot that replies to a question.
func (w *sim) answer(q asked, text string) {
	w.post(q, orca.Message{ID: fmt.Sprint("msg_a", len(w.mail)), From: "orca_session_id:" + q.chat, ThreadID: q.id, Body: text,
		Payload: `{"requestId":"` + q.id + `","botAnswer":{}}`})
}

func (w *sim) post(q asked, m orca.Message) {
	if !w.closed[q.box] { // mail to a closed terminal is lost
		w.mail = append(w.mail, letter{Message: m, box: q.box, read: w.clock.Before(w.orphans[q.box])})
	}
}

// heard has what the owner got, with no reactions, and with a mark for a word of the
// bridge.
func (w *sim) heard() (list []string) {
	for _, g := range w.got {
		switch {
		case g.Note:
			list = append(list, "note: "+strings.TrimPrefix(g.Text, ownMark))
		case !g.React:
			list = append(list, g.Text)
		}
	}
	return list
}

func (w *sim) wants(what string, got []string, want ...string) {
	w.t.Helper()
	if !slices.Equal(got, want) {
		w.t.Errorf("%s: want %q, got %q", what, want, got)
	}
}

// texts has the messages of the owner that the bot got, one list for each question.
func (w *sim) texts() (list []string) {
	for _, q := range w.questions {
		_, data, _ := strings.Cut(q.body, `{"source"`)
		var all []string
		for _, part := range strings.Split(data, `"text":"`)[1:] {
			text, _, _ := strings.Cut(part, `"`)
			all = append(all, text)
		}
		list = append(list, strings.Join(all, "+"))
	}
	return list
}

// atMail runs do one time, when the bridge gets its next mail.
func (w *sim) atMail(do func()) {
	w.calling = func(name string) {
		if name == "Wait" || name == "All" {
			w.calling = nil
			do()
		}
	}
}

type simHome sim

func (h *simHome) Listen(_ context.Context, wait time.Duration, _ <-chan struct{}, take func(matrix.Batch) error) error {
	w := (*sim)(h)
	w.happens()
	if w.dead {
		return errKilled
	}
	if w.away != nil {
		return w.away
	}
	start := w.clock
	if len(w.batches) == 0 {
		w.wait(max(wait, w.floor))
	}
	w.clock = w.clock.Add(w.lag)
	w.happens()
	var b matrix.Batch
	n := len(w.batches)
	if n > 0 {
		b = w.batches[0]
	} else if wait == 0 {
		b.Idle = w.clock.Sub(start)
	}
	if err := take(b); err != nil {
		return err
	}
	if n > 0 {
		if !w.point("before token") {
			return errKilled
		}
		w.batches = w.batches[1:]
		w.point("token")
	}
	w.synced = true
	return nil
}

func (h *simHome) Alone(context.Context) (bool, error) {
	if h.came != nil {
		h.came()
	}
	return !h.third, h.away
}

func (h *simHome) Put(_ context.Context, key string, o matrix.Out) (string, error) {
	w := (*sim)(h)
	if w.away != nil || !w.point("before put") {
		return "", errors.Join(w.away, errKilled)
	}
	if w.putErr != nil {
		if err := w.putErr(item{Key: key, Text: o.Text, React: o.React, Note: o.Note}); err != nil {
			return "", err
		}
	}
	if !slices.ContainsFunc(w.got, func(g got) bool { return g.key == key }) {
		if !w.synced {
			w.t.Errorf("%q went out before a good sync", o.Text)
		}
		if w.state.Quiet {
			w.t.Errorf("%q went out while the bridge was quiet", o.Text)
		}
		if w.third {
			w.t.Errorf("%q went out with a third person in the room", o.Text)
		}
		w.got = append(w.got, got{key, o})
	}
	if w.lost {
		w.lost = false
		return "", errCut
	}
	if !w.point("put") {
		return "", errKilled
	}
	return "$sent", nil
}

func (h *simHome) Read(context.Context, string) (matrix.Refusal, error) {
	return matrix.Refusal{}, errCut
}
func (h *simHome) HasKey(context.Context, string) (bool, error) { return false, nil }
func (h *simHome) Leave(context.Context, string) error          { return nil }

type simOrca sim

// call runs an effect. Before it and after it the process can die.
func (o *simOrca) call(name string, do func() error) error {
	o.lock.Lock()
	defer o.lock.Unlock()
	w := (*sim)(o)
	if w.calling != nil {
		w.calling(name)
	}
	if w.offline {
		return errOffline
	}
	if err := w.fail[name]; err != nil {
		return err
	}
	if !w.point("before " + name) {
		return errKilled
	}
	err := do()
	if !w.point(name) {
		return errKilled
	}
	return errors.Join(err, w.broken[name])
}

func (o *simOrca) CheckTerminal(_ context.Context, terminal string) error {
	return o.call("CheckTerminal", func() error {
		if o.closed[terminal] {
			return orca.ErrClosed
		}
		return nil
	})
}

func (o *simOrca) CreateTerminal(_ context.Context, folder, title string) (box string, err error) {
	err = o.call("CreateTerminal", func() error {
		if folder != workspace || title != mailboxTitle {
			return errors.New("no such workspace")
		}
		o.made++
		box = "term_" + uuidOf(o.made)
		return nil
	})
	return box, err
}

func (o *simOrca) Chats(_ context.Context, bot string) (all []orca.Chat, err error) {
	err = o.call("Chats", func() error {
		if bot != botID {
			return errors.New("no such bot")
		}
		all = []orca.Chat{{ID: homeID, Home: true}, {ID: uuidOf(100)}}
		return nil
	})
	return all, err
}

func (o *simOrca) Send(ctx context.Context, box, bot, chat, _, body string) (s orca.Sent, err error) {
	if o.hold > 0 {
		h := &waiter{"", time.Time{}, make(chan struct{})}
		o.lock.Lock()
		h.until = o.clock.Add(o.hold)
		o.held = append(o.held, h)
		o.lock.Unlock()
		<-h.ready
	}
	err = o.call("Send", func() error {
		if chat == orca.NewChat {
			chat = uuidOf(100)
		}
		q := asked{fmt.Sprintf("msg_q%d", len(o.questions)+1), chat, box, body}
		o.questions = append(o.questions, q)
		if o.reply != nil {
			if text, ok := o.reply(len(o.questions)); ok {
				(*sim)(o).answer(q, text)
			}
		}
		s = orca.Sent{ID: q.id, Chat: chat}
		(*sim)(o).release()
		return nil
	})
	if ctx.Err() != nil {
		return orca.Sent{}, ctx.Err() // the program is killed, and orca has it
	}
	if o.slow {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			o.Bridge.lock.Lock()
			n := len(o.results)
			o.Bridge.lock.Unlock()
			if n > 0 {
				break
			}
		}
	}
	return s, err
}

func (o *simOrca) letters(name, box string, all bool) (mail []orca.Message, err error) {
	err = o.call(name, func() error {
		if o.closed[box] && !all {
			return orca.ErrClosed
		}
		for i := range o.mail {
			if l := &o.mail[i]; l.box == box && (all || !l.read) {
				l.read = true
				mail = append(mail, l.Message)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return mail, nil
}

func (o *simOrca) Wait(_ context.Context, box string, wait time.Duration) ([]orca.Message, error) {
	if o.junk != nil {
		o.lock.Lock()
		defer o.lock.Unlock()
		o.waits++
		return o.junk, nil
	}
	h := &waiter{box, time.Time{}, make(chan struct{})}
	o.lock.Lock()
	h.until = o.clock.Add(wait)
	o.held = append(o.held, h)
	(*sim)(o).release()
	o.lock.Unlock()
	select {
	case <-h.ready:
	case <-o.t.Context().Done(): // the test is over, and nobody releases it
		return nil, errKilled
	}
	return o.letters("Wait", box, false)
}

func (o *simOrca) All(_ context.Context, box string) ([]orca.Message, error) {
	return o.letters("All", box, true)
}

func (o *simOrca) Turns(_ context.Context, _ string, ids ...string) (turns map[string]orca.Turn, err error) {
	turns = map[string]orca.Turn{}
	err = o.call("Turns", func() error {
		for _, id := range ids {
			turns[id] = orca.Turn{Found: true, Working: true}
			if t, ok := o.turns[id]; ok {
				turns[id] = t
			}
		}
		return nil
	})
	return turns, err
}
