package bridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

var noon = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

// home is a homeserver that gives a batch again until it was saved.
type home struct {
	batches []matrix.Batch
	err     error // of the next sync
	third   bool
	noRoom  error // of the question who is there
	keys    map[string]bool
	events  map[string]matrix.Refusal
	readErr error
	reads   int
	asked   int
	left    []string
	waits   []time.Duration
	during  func() // runs while the homeserver waits
	leaving func() // the same, for each room that the bot leaves
}

func (h *home) Put(context.Context, string, matrix.Out) (string, error) {
	return "", errors.New("this test has no way out")
}

func (h *home) Listen(_ context.Context, wait time.Duration, _ <-chan struct{}, take func(matrix.Batch) error) error {
	h.waits = append(h.waits, wait)
	if h.during != nil {
		h.during()
	}
	if h.err != nil {
		return h.err
	}
	var b matrix.Batch
	if len(h.batches) > 0 {
		b = h.batches[0]
	}
	if err := take(b); err != nil {
		return err
	}
	h.batches = h.batches[min(1, len(h.batches)):]
	return nil
}

func (h *home) Read(_ context.Context, event string) (matrix.Refusal, error) {
	h.reads++
	return h.events[event], h.readErr
}
func (h *home) HasKey(_ context.Context, session string) (bool, error) { return h.keys[session], nil }
func (h *home) Alone(context.Context) (bool, error) {
	h.asked++
	return !h.third, h.noRoom
}
func (h *home) Leave(_ context.Context, room string) error {
	h.left = append(h.left, room)
	if h.leaving != nil {
		h.leaving()
	}
	return nil
}

// world is a bridge with a clock and a homeserver of the test.
type world struct {
	*Bridge
	t      *testing.T
	home   *home
	clock  time.Time
	paused []time.Duration
	asleep time.Duration
	log    bytes.Buffer
}

const (
	room   = "!room:example.org"
	device = "SESSION" // the session of the device that sent the word at index 1
)

func newTestWorld(t *testing.T) *world {
	t.Helper()
	f, err := Open(folder(t, `{`+good+`}`), Options{Shared: t.TempDir(), Deaf: true})
	if err != nil {
		t.Fatal(err)
	}
	s := state{Pairing: &pairing{Pairing: matrix.Pairing{Room: room, Owner: "@owner:example.org", MasterKey: "m", Word: "$word"}, BotKey: "b"}}
	if err = s.floor([]string{"OTHER", device}, device, 1); err != nil {
		t.Fatal(err)
	}
	if err = f.saveState(s); err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, home: &home{keys: map[string]bool{}, events: map[string]matrix.Refusal{}}, clock: noon}
	w.Bridge = &Bridge{folder: f}
	w.restart()
	return w
}

// restart is a kill and a new start: only the file stays.
func (w *world) restart() {
	w.t.Helper()
	s, err := w.folder.loadState()
	if err != nil {
		w.t.Fatal(err)
	}
	w.Bridge = newBridge(w.folder, w.home, nil, s, slog.New(slog.NewTextHandler(&w.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	w.now = func() time.Time { return w.clock }
	w.pause = func(_ context.Context, d time.Duration, _ <-chan struct{}) {
		w.paused = append(w.paused, d)
		if w.homeAfter.After(w.clock) {
			w.pass(d)
		}
	}
	w.drift = func() time.Duration { d := w.asleep; w.asleep = 0; return d }
	w.syncBy = w.clock.Add(upTime)
}

func (w *world) pass(d time.Duration) { w.clock = w.clock.Add(d) }

// gets runs one round with this batch.
func (w *world) gets(b matrix.Batch) {
	w.t.Helper()
	w.home.batches = append(w.home.batches, b)
	for w.homeAfter.After(w.clock) { // this one is the pause
		if err := w.round(w.t.Context()); err != nil {
			w.t.Fatal(err)
		}
	}
	if err := w.round(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) text(index uint, text string) matrix.Message {
	return matrix.Message{Event: fmt.Sprint("$", index), Session: device, Index: index, Text: text, Time: w.clock, Order: int(index)} // #nosec G115 -- small
}

func (w *world) refusal(index uint, why matrix.Reason) matrix.Refusal {
	return matrix.Refusal{Message: w.text(index, ""), Reason: why}
}

func (w *world) edit(index uint, target string) matrix.Batch {
	r := w.refusal(index, matrix.NotText)
	r.Edits = target
	return matrix.Batch{Refused: []matrix.Refusal{r}}
}

func texts(list ...matrix.Message) matrix.Batch { return matrix.Batch{Messages: list} }

func (w *world) queue() (list []string) {
	for _, m := range w.state.Queue {
		list = append(list, m.Text)
	}
	return list
}

// told returns what the owner will hear, with no reactions.
func (w *world) told() (list []string) {
	for _, i := range w.state.Outbox {
		if !i.React {
			list = append(list, i.Text)
		}
	}
	return list
}

func (w *world) wants(what string, got []string, want ...string) {
	w.t.Helper()
	if !slices.Equal(got, want) {
		w.t.Errorf("%s: want %q, got %q", what, want, got)
	}
}

// bot returns what the bot would get now.
func (w *world) bot() (list []string) {
	w.t.Helper()
	got, err := w.next(w.clock)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, m := range got {
		text := m.Text
		if m.Missing {
			text = "?" + text
		}
		list = append(list, text)
	}
	return list
}

func TestBatchTwice(t *testing.T) {
	w := newTestWorld(t)
	file := w.refusal(4, matrix.NotText)
	file.Content = true
	b := matrix.Batch{
		Messages: []matrix.Message{w.text(2, "one"), w.text(3, "two")},
		Refused:  []matrix.Refusal{file, w.refusal(5, matrix.NotReadable), {Message: matrix.Message{Event: "$x", Session: "NEW", Order: 9}, Reason: matrix.NoKey}},
	}
	for range 3 {
		w.gets(b)
		w.restart() // killed before the token was saved
		w.wants("the queue", w.queue(), "one", "two")
		w.wants("the owner", w.told(), sayTextOnly, sayUnread)
		if n := len(w.state.Outbox); n != 4 || len(w.state.Waiting) != 1 {
			t.Fatalf("%d items for the owner, %d waiting", n, len(w.state.Waiting))
		}
	}
	if w.state.Outbox[0].Key == w.state.Outbox[1].Key || w.state.Outbox[0].Key == "" {
		t.Error("the items have no transaction ID of their own")
	}
}

// The homeserver can give the same text a new name and a new time.
func TestOldTextAsNew(t *testing.T) {
	w := newTestWorld(t)
	w.gets(texts(w.text(2, "one"), w.text(4, "three")))
	again := w.text(2, "one")
	again.Event = "$other"
	w.gets(texts(again))
	w.gets(texts(w.text(3, "two"))) // late, and never seen: a client can send it again
	w.gets(texts(w.text(3, "two")))
	w.wants("the queue", w.queue(), "one", "three", "two")

	// also after a day, a restart and thousands of sessions.
	w.state.Queue = nil
	w.pass(48 * time.Hour)
	for i := range 3000 {
		w.state.handle(fmt.Sprint("S", i), 0, false)
	}
	w.changed = true
	if err := w.commit(); err != nil {
		t.Fatal(err)
	}
	w.restart()
	again.Time = w.clock
	first := matrix.Message{Event: "$n", Session: "S0", Text: "s0", Time: w.clock}
	w.gets(texts(again, first))
	w.wants("the queue after thousands", w.queue())
}

func TestRecord(t *testing.T) {
	var s state
	for _, i := range []uint{0, 1, 2, 5, 4} {
		if !s.isNew("A", i) {
			t.Errorf("%d is new", i)
		}
		s.handle("A", i, false)
	}
	m := s.mark("A")
	if m.From != 3 || !slices.Equal(m.Seen, []uint{4, 5}) {
		t.Errorf("the record: %+v", m)
	}
	for i, want := range map[uint]bool{0: false, 2: false, 3: true, 4: false, 5: false, 6: true} {
		if s.isNew("A", i) != want {
			t.Errorf("index %d: new is not %v", i, want)
		}
	}
	// with holes, the record of one session has an end.
	for i := uint(10); i < 1000; i += 2 {
		s.handle("A", i, false)
	}
	if m = s.mark("A"); len(m.Seen) != keepSeen || s.isNew("A", 11) || s.isNew("A", 998) || !s.isNew("A", 997) {
		t.Errorf("the record with holes: from %d, %d seen", m.From, len(m.Seen))
	}

	if err := s.floor([]string{"OLD", "A"}, "A", 3); err != nil || s.isNew("OLD", 7) || s.isNew("A", 3) || !s.isNew("A", 4) || !s.isNew("NEW", 0) {
		t.Errorf("the floor: %+v, %v", s.Sessions, err)
	}
	s.handle("F", 0, true)
	s.handle("F", 1, false) // the owner has signed the device
	if s.foreign() != 0 || s.isNew("F", 0) {
		t.Error("a session of the owner still counts as a foreign one")
	}
	for i := range maxForeign + 1 {
		s.handle(fmt.Sprint("F", i), 0, true)
	}
	if !s.Full || s.isNew("NEW", 0) || s.isNew("F0", 0) || !s.isNew("A", 4) {
		t.Error("the full record")
	}
	if err := s.floor(make([]string, maxForeign+1), "A", 0); err == nil {
		t.Error("a floor with keys without an end")
	}
}

func TestFloor(t *testing.T) {
	w := newTestWorld(t)
	other := matrix.Message{Event: "$o", Session: "OTHER", Index: 7, Text: "old, from another device", Time: w.clock}
	w.gets(texts(w.text(0, "from before"), w.text(1, "the word"), other))
	w.wants("the queue", w.queue())
	w.wants("the owner", w.told(), sayClosed)
	w.state.Outbox = nil
	other.Index++
	w.gets(texts(other, w.text(2, "new")))
	w.wants("the queue", w.queue(), "new")
	w.wants("the owner a second time", w.told())
}

func TestKeyComesLater(t *testing.T) {
	w := newTestWorld(t)
	lost := matrix.Refusal{Message: matrix.Message{Event: "$lost", Session: "NEW", Index: 0, Order: 1, Time: w.clock}, Reason: matrix.NoKey}
	w.gets(matrix.Batch{Refused: []matrix.Refusal{lost}, Messages: []matrix.Message{w.text(2, "second")}})
	w.wants("the queue", w.queue(), "second")
	w.pass(20 * time.Second)
	w.wants("the bot, while the line is held", w.bot())
	w.restart()
	w.home.keys["NEW"] = true
	lost.Reason, lost.Text = "", "first"
	w.home.readErr = errors.New("cut")
	w.home.events["$lost"] = lost
	w.gets(matrix.Batch{})
	w.wants("the queue, when the answer is cut", w.queue(), "second")
	w.home.readErr = nil
	w.gets(matrix.Batch{})
	if w.home.reads != 1 {
		t.Errorf("%d questions at once", w.home.reads)
	}
	w.pass(holdTime)
	w.gets(matrix.Batch{})
	w.wants("the queue, with the key", w.queue(), "first", "second")
	w.restart()
	w.gets(texts(lost.Message)) // the same batch again
	w.pass(quiet)
	w.wants("the bot", w.bot(), "first", "second")
	if len(w.state.Waiting) != 0 {
		t.Error("it still waits")
	}
	w.wants("the owner", w.told())
}

func TestKeyNeverComes(t *testing.T) {
	for _, why := range []matrix.Reason{matrix.NoKey, matrix.NotDirect} {
		w := newTestWorld(t)
		lost := matrix.Refusal{Message: matrix.Message{Event: "$lost", Session: "NEW", Order: 1, Time: w.clock}, Reason: why}
		w.home.events["$lost"], w.home.keys["NEW"] = lost, why == matrix.NotDirect
		w.gets(matrix.Batch{Refused: []matrix.Refusal{lost}, Messages: []matrix.Message{w.text(2, "second")}})
		w.pass(holdTime - time.Second)
		w.wants("the bot before 30 seconds", w.bot())
		w.pass(time.Second)
		w.wants("the bot after 30 seconds", w.bot(), "?second")
		w.pass(keyTime - holdTime - time.Second)
		w.gets(matrix.Batch{})
		w.wants("the owner before 10 minutes", w.told())
		w.pass(time.Second)
		w.gets(matrix.Batch{})
		w.wants("the owner after 10 minutes", w.told(), sayUnread)
		w.wants("the bot after 10 minutes", w.bot(), "?second")
		// the owner was asked to send it again, so the old one must not come too.
		w.home.keys["NEW"] = true
		lost.Reason, lost.Text = "", "first"
		w.restart()
		w.gets(texts(lost.Message))
		w.wants("the queue", w.queue(), "second")
	}
}

// A homeserver can make up as many unreadable events as it likes.
func TestFloodOfUnreadable(t *testing.T) {
	w := newTestWorld(t)
	for round := range 5 {
		var b matrix.Batch
		for i := range 100 {
			name := fmt.Sprint("$", round, "-", i)
			why := matrix.NoKey
			if i%2 == 0 {
				why = matrix.NotReadable
			}
			b.Refused = append(b.Refused, matrix.Refusal{Message: matrix.Message{Event: name, Session: name}, Reason: why})
		}
		w.gets(b)
	}
	if len(w.state.Waiting) != maxWaiting || w.state.Full {
		t.Errorf("%d waiting, %d sessions", len(w.state.Waiting), len(w.state.Sessions))
	}
	w.wants("the owner", w.told(), sayUnread)
	w.state.Outbox = nil // sent
	w.gets(matrix.Batch{Refused: []matrix.Refusal{w.refusal(3, matrix.NotReadable)}})
	w.wants("the owner, at once", w.told())
	w.pass(unreadEach)
	w.gets(matrix.Batch{Refused: []matrix.Refusal{w.refusal(3, matrix.NotReadable)}})
	w.wants("the owner, later", w.told(), sayUnread)
	// a text of the owner still goes to the bot in the end.
	w.gets(texts(w.text(9, "text")))
	w.pass(holdTime)
	w.gets(matrix.Batch{Refused: []matrix.Refusal{{Message: matrix.Message{Event: "$z", Session: "Z"}, Reason: matrix.NoKey}}})
	w.wants("the bot", w.bot(), "text")
}

func TestQuietTime(t *testing.T) {
	w := newTestWorld(t)
	w.gets(texts(w.text(2, "one")))
	w.pass(quiet - time.Millisecond)
	w.wants("too early", w.bot())
	w.gets(texts(w.text(3, "two")))
	w.pass(quiet - time.Millisecond)
	w.wants("too early again", w.bot())
	w.pass(time.Millisecond)
	w.wants("after 6 seconds", w.bot(), "one", "two")
	// one who writes all the time does not wait for ever.
	w = newTestWorld(t)
	for i := range uint(4) {
		w.gets(texts(w.text(2+i, "x")))
		w.pass(5 * time.Second)
		if got := len(w.bot()); (got > 0) != (i >= 2) {
			t.Errorf("after %d seconds the bot gets %d", 5*(i+1), got)
		}
	}
}

func TestTakenBack(t *testing.T) {
	deleted := func(_ *world, event string) matrix.Batch { return matrix.Batch{Deleted: []string{event, "$unknown"}} }
	edited := func(w *world, event string) matrix.Batch { return w.edit(9, event) }
	for name, change := range map[string]func(*world, string) matrix.Batch{"an edit": edited, "a delete": deleted} {
		t.Run(name, func(t *testing.T) {
			w := newTestWorld(t)
			w.gets(texts(w.text(2, "far before")))
			w.pass(quiet + time.Second)
			w.gets(texts(w.text(3, "delete all")))
			w.pass(time.Second)
			w.gets(texts(w.text(4, "yes, really")))
			w.pass(time.Second)
			w.gets(change(w, "$3"))
			w.restart()
			w.pass(quiet)
			w.gets(texts(w.text(5, "after")))
			w.pass(quiet)
			w.wants("the bot", w.bot(), "far before", "after")
			w.wants("the owner", w.told(), sayBack)
			if w.state.Outbox[len(w.state.Outbox)-1].Reply != "$4" || len(w.state.Outbox) != 3 {
				t.Errorf("the note answers the wrong message, or a dropped one has a reaction: %+v", w.state.Outbox)
			}
			w.restart()
			w.wants("the queue after a restart", w.queue(), "far before", "after")

			// what the bot has already does not change.
			w = newTestWorld(t)
			w.gets(texts(w.text(2, "one")))
			w.state.Queue = nil
			w.gets(change(w, "$2"))
			w.wants("the owner, when the bot has it", w.told())
			w.wants("the queue, when the bot has it", w.queue())

			// in the same batch, and for a message that nobody can read yet.
			w = newTestWorld(t)
			b := change(w, "$2")
			b.Messages = texts(w.text(2, "one")).Messages
			w.gets(b)
			w.pass(quiet)
			w.wants("the bot, in one batch", w.bot())
			w.wants("the owner, in one batch", w.told(), sayGone)
			w = newTestWorld(t)
			lost := matrix.Refusal{Message: matrix.Message{Event: "$lost", Session: "NEW"}, Reason: matrix.NoKey}
			w.gets(matrix.Batch{Refused: []matrix.Refusal{lost}})
			w.gets(change(w, "$lost"))
			w.home.keys["NEW"] = true
			lost.Reason, lost.Text = "", "first"
			w.home.events["$lost"] = lost
			w.gets(texts(lost.Message))
			w.pass(quiet)
			w.wants("the bot, with a key after it", w.bot())
			w.wants("the owner, with a key after it", w.told(), sayGone)
		})
	}
	// only the owner can edit.
	for _, why := range []matrix.Reason{matrix.NotSigned, matrix.UnknownDevice, matrix.Removed, matrix.OwnerChanged, matrix.NotEncrypted, matrix.OtherSender, matrix.Replayed} {
		w := newTestWorld(t)
		w.gets(texts(w.text(2, "one")))
		b := w.edit(3, "$2")
		b.Refused[0].Reason = why
		w.gets(b)
		w.pass(quiet)
		w.wants(string(why), w.bot(), "one")
	}
	// a message that the owner deleted while its key was on the way.
	w := newTestWorld(t)
	w.gets(matrix.Batch{Refused: []matrix.Refusal{{Message: matrix.Message{Event: "$lost", Session: "NEW"}, Reason: matrix.NoKey}}})
	w.home.keys["NEW"] = true
	w.home.events["$lost"] = matrix.Refusal{Message: matrix.Message{Event: "$lost"}, Reason: matrix.Deleted}
	w.gets(matrix.Batch{})
	w.pass(quiet)
	w.wants("the bot, after a delete", w.bot())
	w.wants("the owner, after a delete", w.told(), sayGone)
	if len(w.state.Waiting) != 0 {
		t.Error("a deleted message still waits")
	}
}

func TestThirdPerson(t *testing.T) {
	w := newTestWorld(t)
	w.gets(texts(w.text(2, "before")))
	w.home.third = true
	in := matrix.Batch{Room: true, Messages: []matrix.Message{w.text(3, "while")},
		Refused: []matrix.Refusal{{Message: matrix.Message{Event: "$k", Session: "NEW"}, Reason: matrix.NoKey}}}
	w.gets(in)
	w.restart()
	w.gets(in)
	w.gets(texts(w.text(4, "while, too")))
	w.pass(time.Hour)
	w.wants("the bot, with a third person", w.bot())
	w.wants("the owner", w.told(), sayThird)
	w.home.third = false
	w.gets(matrix.Batch{Room: true, OnlyUs: true})
	w.gets(in) // the homeserver brings it again
	w.gets(texts(matrix.Message{Event: "$k", Session: "NEW", Text: "while, and its key comes later", Time: w.clock}))
	w.wants("the bot, alone again", w.bot(), "before")
	w.wants("the owner, alone again", w.told(), sayThird)
	w.gets(texts(w.text(5, "after")))
	w.pass(quiet)
	w.wants("the bot, with a new text", w.bot(), "before", "after")
	w.home.asked = 0
	w.gets(texts(w.text(6, "more")))
	if w.home.asked != 0 {
		t.Error("it asks who is there for each batch")
	}

	// the third person goes, and all of that is in one batch.
	w = newTestWorld(t)
	w.home.third = true
	w.gets(matrix.Batch{})
	w.home.third = false
	one, two := w.text(2, "while"), w.text(4, "after")
	w.gets(matrix.Batch{Room: true, Third: true, OnlyUs: true, RoomAt: 3, Messages: []matrix.Message{one, two}})
	w.wants("the queue, after a batch with the change in it", w.queue(), "after")
	w.wants("the owner, after a batch with the change in it", w.told(), sayThird)
	if w.state.Quiet {
		t.Error("the bridge is still quiet")
	}

	// with no answer, nothing is decided and nothing is saved.
	w = newTestWorld(t)
	w.home.noRoom = errors.New("cut")
	w.gets(texts(w.text(2, "one")))
	w.wants("the queue, with no answer", w.queue())
	w.home.noRoom, w.home.third = nil, true
	w.gets(matrix.Batch{})
	w.wants("the queue, with a third person from the start", w.queue())
	w.wants("the owner, from the start", w.told(), sayThird)

	// an answer can be wrong for a moment, so the bridge asks again.
	w.home.third = false
	w.gets(matrix.Batch{})
	if !w.state.Quiet {
		t.Error("it asks at once")
	}
	w.pass(lookEach)
	w.gets(matrix.Batch{})
	if w.state.Quiet {
		t.Error("it never asks again")
	}
}

// The homeserver says who is there now. What a batch has can be from before that.
func TestThirdPersonInTheMiddle(t *testing.T) {
	batch := func(b matrix.Batch, m ...matrix.Message) matrix.Batch {
		b.Room, b.Messages = true, m
		return b
	}
	// the join and a text, and the leave only in the next batch.
	w := newTestWorld(t)
	w.gets(texts(w.text(2, "before")))
	came := batch(matrix.Batch{Third: true, RoomAt: 3}, w.text(4, "while"))
	went := batch(matrix.Batch{Third: true, OnlyUs: true, RoomAt: 6}, w.text(5, "while, too"), w.text(7, "after"))
	w.gets(came)
	w.wants("the queue, after the join", w.queue(), "before")
	w.gets(went)
	w.wants("the queue, after the leave", w.queue(), "before", "after")
	w.wants("the owner", w.told(), sayThird)

	// the same with a kill between the two.
	w = newTestWorld(t)
	w.gets(came)
	w.restart()
	w.gets(came)
	w.gets(went)
	w.wants("the queue, after a kill", w.queue(), "after")

	// the homeserver never tells of the leave. the bridge asks again.
	w = newTestWorld(t)
	w.gets(came)
	w.gets(texts(w.text(5, "while, or after")))
	w.gets(texts(w.text(6, "after")))
	w.wants("the queue, with no leave", w.queue(), "after")
	w.wants("the owner, with no leave", w.told(), sayThird)

	// the join and the leave, both in one batch.
	w = newTestWorld(t)
	w.gets(batch(matrix.Batch{Third: true, OnlyUs: true, RoomAt: 3}, w.text(2, "while"), w.text(4, "after")))
	w.wants("the queue, after a visit", w.queue(), "after")
	w.wants("the owner, after a visit", w.told(), sayThird)

	// and in a gap, with no place.
	w = newTestWorld(t)
	w.gets(batch(matrix.Batch{Third: true, OnlyUs: true}, w.text(2, "nobody knows when")))
	w.wants("the queue, after a visit in a gap", w.queue())
	w.wants("the owner, after a visit in a gap", w.told(), sayThird)

	// a new name of the owner is no third person.
	w = newTestWorld(t)
	w.gets(batch(matrix.Batch{OnlyUs: true, RoomAt: 3}, w.text(2, "one"), w.text(4, "two")))
	w.wants("the queue, after a new name", w.queue(), "one", "two")
	w.wants("the owner, after a new name", w.told())
}

func TestOldMessages(t *testing.T) {
	w := newTestWorld(t)
	one, two := w.text(2, "one"), w.text(3, "two")
	one.Time, two.Time = noon.Add(-messageAge-time.Minute), noon.Add(-messageAge-time.Second)
	w.gets(texts(one, two, w.text(4, "three")))
	w.wants("the queue", w.queue(), "three")
	w.wants("the owner", w.told(), sayOld)
	if w.state.Outbox[0].Reply != "$3" {
		t.Errorf("it names %s", w.state.Outbox[0].Reply)
	}
	w.pass(messageAge)
	w.gets(matrix.Batch{})
	w.wants("the queue after a day", w.queue(), "three")
	w.pass(time.Second)
	w.gets(matrix.Batch{})
	w.wants("the queue after more than a day", w.queue())
	w.wants("the owner after more than a day", w.told(), sayOld)
	if len(w.state.Outbox) != 1 || w.state.Outbox[0].Reply != "$4" {
		t.Errorf("the outbox: %+v", w.state.Outbox)
	}
}

func TestWhatTheOwnerHears(t *testing.T) {
	refused := func(why matrix.Reason, session, key string) matrix.Batch {
		return matrix.Batch{Refused: []matrix.Refusal{{Message: matrix.Message{Event: "$r", Session: session, Time: noon}, Reason: why, Key: key}}}
	}
	w := newTestWorld(t)
	w.gets(refused(matrix.NotSigned, "S1", "key1"))
	w.wants("an unsigned device", w.told(), sayUnsigned)
	w.state.Outbox = nil
	w.gets(refused(matrix.NotSigned, "S2", "key1"))
	w.wants("the same device", w.told())
	w.gets(refused(matrix.Removed, "S3", "key2"))
	w.wants("a removed device", w.told(), sayRemoved)
	w.state.Outbox = nil
	// the refused text does not come back when the device is signed later.
	w.gets(texts(matrix.Message{Event: "$r", Session: "S3", Text: "refused", Time: noon}))
	w.wants("the queue", w.queue())
	for i := range 100 {
		w.gets(refused(matrix.UnknownDevice, fmt.Sprint("T", i), fmt.Sprint("k", i)))
		w.state.Outbox = nil
	}
	if len(w.state.Devices) != maxDevices {
		t.Errorf("%d devices", len(w.state.Devices))
	}

	for _, why := range []matrix.Reason{matrix.OtherRoom, matrix.OtherSender, matrix.NotEncrypted, matrix.Replayed, matrix.NotText, matrix.OwnerChanged} {
		w.gets(refused(why, "Q", ""))
	}
	w.wants("what is not for the bot", w.told())
	w.gets(texts(w.text(8, " \n ")))
	w.wants("an empty text", w.told(), sayTextOnly)
	w.gets(matrix.Batch{Lost: true})
	w.wants("a gap", w.told(), sayTextOnly, sayLost)
	w.gets(matrix.Batch{Lost: true})
	w.wants("the same text while it waits", w.told(), sayTextOnly, sayLost)
}

func TestInvites(t *testing.T) {
	w := newTestWorld(t)
	w.folder.step = func(name string) {
		if name == "left" && !strings.Contains(w.file(), "!new:") {
			t.Error("the bot left a room that is not in the state")
		}
	}
	w.gets(matrix.Batch{Invites: []matrix.Invite{{Room: "!new:example.org", From: "@owner:example.org"}, {Room: room, From: "@x:example.org"}}})
	w.wants("refused", w.home.left, "!new:example.org")
	w.folder.step = func(string) {}
	// killed after the save: the homeserver does not tell of the invite again.
	w.state.mustLeave("!killed:example.org")
	if err := w.saveState(); err != nil {
		t.Fatal(err)
	}
	w.home.left = nil
	w.restart()
	w.gets(matrix.Batch{})
	w.wants("refused after a kill", w.home.left, "!killed:example.org")
	if len(w.state.Leave) != 0 || strings.Contains(w.file(), "killed") {
		t.Error("the room is still in the state")
	}
	var many matrix.Batch
	for i := range 1000 {
		many.Invites = append(many.Invites, matrix.Invite{Room: fmt.Sprint("!", i)})
	}
	if err := w.take(t.Context(), many); err != nil || len(w.state.Leave) != maxLeave {
		t.Errorf("a flood of invites: %d noted, %v", len(w.state.Leave), err)
	}
}

func (w *world) saveState() error { return w.folder.saveState(w.state) }

func (w *world) file() string {
	b, err := os.ReadFile(w.folder.dir + "/" + stateFile)
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

// With a full disk nothing is saved and nothing goes on. The next start, with
// space again, gets the same batch.
func TestFullDisk(t *testing.T) {
	w := newTestWorld(t)
	full := errors.New("no space left on device")
	saves := 0
	w.save = func(state) error { saves++; return full }
	w.home.batches = []matrix.Batch{texts(w.text(2, "one"))}
	if err := w.run(t.Context()); !errors.Is(err, full) || saves != 1 || len(w.home.batches) != 1 {
		t.Fatalf("%v, after %d saves, with %d batches left", err, saves, len(w.home.batches))
	}
	if _, err := w.next(w.clock.Add(time.Minute)); !errors.Is(err, full) {
		t.Errorf("the bot gets a message that is not saved: %v", err)
	}
	w.save = func(state) error { return nil }
	if err := w.commit(); !errors.Is(err, full) {
		t.Errorf("the bridge goes on after a save that failed: %v", err)
	}
	w.restart()
	w.wants("the queue on the disk", w.queue())
	if err := w.round(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.wants("the queue after a new start", w.queue(), "one")

	// also for the save that is not in a batch.
	w.home.batches = nil
	w.pass(2 * messageAge)
	w.save = func(state) error { return full }
	if err := w.run(t.Context()); !errors.Is(err, full) {
		t.Errorf("a save between two batches: %v", err)
	}
}

func TestNoHomeserver(t *testing.T) {
	w := newTestWorld(t)
	w.gets(texts(w.text(2, "one")))
	w.home.err = errors.New("cut: @owner:example.org")
	w.pass(quiet)
	var pauses []time.Duration
	for range 9 {
		w.gets(matrix.Batch{})
		pauses = append(pauses, w.homeAfter.Sub(w.clock))
	}
	if since := noon.Add(quiet); !w.state.Away.Equal(since) {
		t.Errorf("the homeserver is away since %v", w.state.Away)
	}
	w.syncBy = w.clock.Add(upTime)
	want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60, 60}
	for i := range want {
		want[i] *= time.Second
	}
	if !slices.Equal(pauses, want) {
		t.Errorf("the pauses: %v", pauses)
	}
	w.wants("the bot, when the bridge does not know the newest", w.bot())
	w.pass(upTime - time.Second)
	w.wants("just before a minute", w.bot())
	w.pass(time.Second)
	w.wants("after a minute", w.bot(), "one")
	w.home.err, w.paused = nil, nil
	w.home.batches = []matrix.Batch{{Deleted: []string{"$2"}}}
	w.gets(matrix.Batch{})
	w.wants("after a good sync", w.bot())
	if !w.state.Away.IsZero() {
		t.Error("the homeserver is still away")
	}
	for _, fatal := range []error{matrix.ErrStore, matrix.ErrDamaged} {
		w.home.err = fmt.Errorf("x: %w", fatal)
		if err := w.run(t.Context()); !errors.Is(err, fatal) {
			t.Errorf("want the end with %v, got %v", fatal, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	w.home.during = cancel // the user stops it in the middle
	if err := w.run(ctx); err != nil {
		t.Errorf("a stop: %v", err)
	}
}

// At a start and after a sleep, the first sync says what was taken back.
func TestUpToDate(t *testing.T) {
	w := newTestWorld(t)
	w.gets(texts(w.text(2, "one")))
	w.restart()
	w.pass(quiet)
	w.wants("before the first sync", w.bot())
	w.home.waits = nil
	w.gets(matrix.Batch{})
	w.wants("after it", w.bot(), "one")
	w.home.during = func() { w.pass(8 * time.Hour); w.asleep = 8 * time.Hour }
	w.gets(matrix.Batch{})
	w.wants("after a sleep", w.bot())
	w.home.during = nil
	w.gets(matrix.Batch{Deleted: []string{"$2"}})
	w.wants("after a sleep and a sync", w.bot())
	if !slices.Equal(w.home.waits, []time.Duration{0, pollTime, 0}) {
		t.Errorf("the waits: %v", w.home.waits)
	}
	// a slow homeserver is no sleep.
	w.home.during = func() { w.pass(3 * time.Minute) }
	w.gets(texts(w.text(3, "two")))
	w.pass(quiet)
	w.wants("with a slow homeserver", w.bot(), "two")
}

func TestNoBusyLoop(t *testing.T) {
	w := newTestWorld(t)
	w.gets(matrix.Batch{}) // the first one does not wait
	if len(w.paused) != 0 {
		t.Errorf("a pause at the start: %v", w.paused)
	}
	w.gets(matrix.Batch{})
	if !slices.Equal(w.paused, []time.Duration{pollMin}) {
		t.Errorf("a homeserver that answers at once with nothing: %v", w.paused)
	}
	w.paused = nil
	w.gets(texts(w.text(2, "one")))
	if len(w.paused) != 0 {
		t.Error("a pause after a message")
	}
}

func TestLogIsPrivate(t *testing.T) {
	w := newTestWorld(t)
	w.gets(texts(w.text(2, "secret text")))
	w.home.err = fmt.Errorf("get https://matrix.example.org/rooms/%s: %w", room, errors.New("@owner:example.org"))
	w.gets(matrix.Batch{})
	w.home.err = nil
	w.gets(matrix.Batch{Invites: []matrix.Invite{{Room: "!new:example.org", From: "@x:example.org"}},
		Refused: []matrix.Refusal{{Message: w.text(3, ""), Reason: matrix.NotSigned, Key: "KEY"}}})
	for _, word := range []string{"secret text", "example.org", "KEY", device} {
		if strings.Contains(w.log.String(), word) {
			t.Errorf("the log has %q:\n%s", word, w.log.String())
		}
	}
}

func TestRunNeedsPairing(t *testing.T) {
	dir := folder(t, `{`+good+`}`)
	f, err := Open(dir, Options{Shared: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	fails(t, "with no bot", f.Run(t.Context(), log), `"bot_id" is not set`)
	f.config.OrcaBot, f.config.Workspace, f.config.OrcaBin = "x", "/a", "/b"
	fails(t, "with no setup", f.Run(t.Context(), log), "run kali-matrix setup")
	p := &pairing{Pairing: matrix.Pairing{Room: "r", Owner: "@owner:example.org", MasterKey: "m", Word: "$w"}, BotKey: "b"}
	if !f.fits(p, "b") {
		t.Error("a good pairing does not fit")
	}
	for name, change := range map[string]func(*pairing){
		"another owner": func(p *pairing) { p.Owner = "@x:example.org" }, "another key of the bot": func(p *pairing) { p.BotKey = "x" },
		"a pairing with no word": func(p *pairing) { p.Word = "" },
	} {
		other := *p
		change(&other)
		if f.fits(&other, "b") {
			t.Error(name, "fits")
		}
	}
	if f.fits(nil, "b") {
		t.Error("no pairing fits")
	}
}

// The state was saved and the token was not, so the batch comes again, and now the
// key is there. The text takes its old place, and does not wait any more.
func TestBatchComesAgainWithTheKey(t *testing.T) {
	w := newTestWorld(t)
	lost := matrix.Refusal{Message: matrix.Message{Event: "$lost", Session: "NEW", Index: 0, Order: 1, Time: w.clock}, Reason: matrix.NoKey}
	second := w.text(2, "second")
	w.gets(matrix.Batch{Refused: []matrix.Refusal{lost}, Messages: []matrix.Message{second}})
	w.restart()
	w.home.keys["NEW"], w.home.readErr = true, errors.New("cut")
	first := lost.Message
	first.Text = "first"
	w.gets(texts(first, second))
	w.wants("the queue", w.queue(), "first", "second")
	if len(w.state.Waiting) != 0 {
		t.Error("it still waits")
	}
	w.pass(2 * keyTime)
	w.gets(matrix.Batch{})
	w.wants("the owner", w.told())
}
