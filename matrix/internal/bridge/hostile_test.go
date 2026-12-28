package bridge

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

// keyless is an event whose key is not there. Anybody who runs a homeserver can
// make one up.
func (w *world) keyless(name string) matrix.Refusal {
	return matrix.Refusal{Message: matrix.Message{Event: "$" + name, Session: "S" + name, Order: 1, Time: w.clock}, Reason: matrix.NoKey}
}

func (w *world) flood(from, n int) (b matrix.Batch) {
	for i := range n {
		b.Refused = append(b.Refused, w.keyless(fmt.Sprint("fake", from+i)))
	}
	return b
}

// The owner was asked to send a message again. The first copy must never come after
// that, whatever the homeserver makes up in between.
func TestGivenUpStaysAway(t *testing.T) {
	for _, n := range []int{101, maxForeign + maxWaiting - 2, maxForeign + maxWaiting + 100, 5 * maxForeign} {
		w := newTestWorld(t)
		lost := w.keyless("lost")
		w.gets(matrix.Batch{Refused: []matrix.Refusal{lost}})
		w.pass(keyTime)
		w.gets(matrix.Batch{})
		w.wants("told", w.told(), sayUnread)
		w.gets(texts(w.text(2, "delete the folder")))
		w.gets(w.flood(0, n))
		w.pass(keyTime)
		w.gets(w.flood(n, 1))
		w.restart()
		lost.Reason, lost.Text = "", "delete the folder"
		w.home.keys["Slost"], w.home.events["$lost"] = true, lost
		w.gets(texts(lost.Message))
		w.wants(fmt.Sprintf("the queue, after %d", n), w.queue(), "delete the folder")
		if len(w.state.Sessions) > maxForeign+2 || len(w.file()) > 200*maxForeign {
			t.Errorf("after %d the record has %d sessions, and the file %d bytes", n, len(w.state.Sessions), len(w.file()))
		}
		if w.state.Full != (n > maxForeign) {
			t.Errorf("after %d the record is full: %v", n, w.state.Full)
		}
	}
}

// With a full record, the owner hears why nothing new is taken, and what the bot
// knows already goes on.
func TestFullRecord(t *testing.T) {
	w := newTestWorld(t)
	w.gets(w.flood(0, maxForeign+maxWaiting+1))
	if !w.state.Full {
		t.Fatal("the record is not full")
	}
	if !slices.Contains(w.told(), sayFull) {
		t.Error("the owner does not know")
	}
	// one that waited when the record was not full yet.
	late := w.keyless("fake0")
	late.Reason, late.Text = "", "late"
	w.home.keys["Sfake0"], w.home.events["$fake0"] = true, late
	w.gets(matrix.Batch{})
	w.wants("the queue, with a late key", w.queue())
	for range 3 { // what is owed of the flood
		w.pass(unreadEach)
		w.gets(matrix.Batch{})
	}
	if w.state.Owed != nil || len(w.state.Waiting) > 0 {
		t.Fatal("something is still open")
	}
	w.state.Outbox = nil // sent
	w.gets(texts(w.text(2, "known session")))
	w.wants("the queue", w.queue(), "known session")
	fresh := matrix.Message{Event: "$fresh", Session: "FRESH", Text: "new session", Time: w.clock}
	w.gets(texts(fresh))
	w.wants("the queue, with a new session", w.queue(), "known session")
	w.wants("the owner, of the new session", w.told(), sayFull)
}

// Each message that nobody can read has a word in the end.
func TestOwed(t *testing.T) {
	w := newTestWorld(t)
	w.gets(matrix.Batch{Refused: []matrix.Refusal{w.keyless("a")}})
	w.pass(5 * time.Minute)
	w.gets(matrix.Batch{Refused: []matrix.Refusal{w.keyless("b")}})
	w.pass(5 * time.Minute)
	w.gets(matrix.Batch{})
	w.wants("the owner, of a", w.told(), sayUnread)
	w.state.Outbox = nil // sent
	w.pass(5 * time.Minute)
	w.gets(matrix.Batch{})
	w.wants("the owner, too early", w.told())
	w.restart()
	w.pass(5 * time.Minute)
	w.gets(matrix.Batch{})
	w.wants("the owner, of b", w.told(), sayUnread)
	if w.state.Outbox[0].Reply != "$b" {
		t.Errorf("the word is about %s", w.state.Outbox[0].Reply)
	}
	w.state.Outbox = nil
	w.pass(24 * time.Hour)
	w.gets(matrix.Batch{})
	w.wants("the owner, with nothing owed", w.told())
}

// a waits for its key, and the next one belongs to it.
func TestNeighbourOfWaiting(t *testing.T) {
	w := newTestWorld(t)
	w.gets(texts(w.text(1, "the word"), w.text(2, "far before")))
	w.pass(quiet + time.Second)
	w.gets(matrix.Batch{Refused: []matrix.Refusal{w.keyless("a")}, Messages: []matrix.Message{w.text(4, "yes, all of it")}})
	w.pass(quiet + time.Second)
	w.gets(texts(w.text(5, "another thing")))
	w.gets(matrix.Batch{Deleted: []string{"$a"}})
	w.pass(quiet)
	w.wants("the bot", w.bot(), "far before", "another thing")
	w.wants("the owner", w.told(), sayBack)
}

func TestClockSetBack(t *testing.T) {
	w := newTestWorld(t)
	w.gets(texts(w.text(2, "one")))
	w.gets(matrix.Batch{Refused: []matrix.Refusal{w.keyless("a"), w.keyless("bad")}})
	w.gets(matrix.Batch{Refused: []matrix.Refusal{w.refusal(9, matrix.NotReadable)}})
	w.gets(matrix.Batch{Refused: []matrix.Refusal{w.refusal(9, matrix.NotReadable)}})
	w.state.Outbox = nil
	w.pass(-3 * time.Hour)
	w.gets(matrix.Batch{})
	w.pass(holdTime)
	w.wants("the bot, 30 seconds later", w.bot(), "one")
	w.pass(keyTime)
	w.gets(matrix.Batch{})
	if len(w.state.Waiting) != 0 {
		t.Error("a message still waits for its key")
	}
	w.wants("the owner", w.told(), sayUnread)
	// after a start there is a time for the first sync, and it must end too.
	w.restart()
	w.pass(-3 * time.Hour)
	w.next(w.clock)
	w.pass(upTime)
	w.wants("the bot, with no sync", w.bot(), "one")
}

// Two messages after the one with the late key: it goes before both.
func TestPlaceOfLateKey(t *testing.T) {
	w := newTestWorld(t)
	lost := w.keyless("lost")
	w.gets(matrix.Batch{Refused: []matrix.Refusal{lost}, Messages: []matrix.Message{w.text(2, "second"), w.text(3, "third")}})
	lost.Reason, lost.Text = "", "first"
	w.home.keys["Slost"], w.home.events["$lost"] = true, lost
	w.gets(matrix.Batch{})
	w.wants("the queue", w.queue(), "first", "second", "third")
}

// Whoever has the password can log in many devices. After the list of them is full,
// the owner still hears that something was not used.
func TestManyDevices(t *testing.T) {
	w := newTestWorld(t)
	send := func(i int) {
		w.gets(matrix.Batch{Refused: []matrix.Refusal{{Message: matrix.Message{Event: "$r", Session: fmt.Sprint("T", i), Time: w.clock}, Reason: matrix.NotSigned, Key: fmt.Sprint("k", i)}}})
	}
	for i := range maxDevices {
		send(i)
	}
	w.wants("the owner", w.told(), sayUnsigned)
	w.state.Outbox = nil
	send(maxDevices)
	w.wants("the owner, of one more", w.told(), sayUnread)
	w.state.Outbox = nil
	send(maxDevices + 1)
	w.wants("the owner, at once", w.told())
}

// Anybody can invite the bot, as often as they like, and the homeserver can be slow
// to take the refusals.
func TestManyInvites(t *testing.T) {
	w := newTestWorld(t)
	w.home.leaving = func() { w.pass(3 * time.Second) }
	invite := func(room string) { w.gets(matrix.Batch{Invites: []matrix.Invite{{Room: room}}}) }
	invite("!one")
	invite("!two")
	w.pass(leaveShare*3*time.Second - time.Second)
	invite("!three")
	if got := w.home.waits[len(w.home.waits)-1]; got != time.Second {
		t.Errorf("the sync waits %v, with rooms to leave in a second", got)
	}
	w.wants("refused before its time", w.home.left, "!one")
	w.pass(time.Second)
	w.gets(matrix.Batch{})
	w.wants("refused after it", w.home.left, "!one", "!two", "!three")
	w.gets(matrix.Batch{Invites: []matrix.Invite{{Room: "!four"}}})
	w.pass(-3 * time.Hour)
	w.gets(matrix.Batch{})
	w.pass(leaveShare * leaveTime)
	w.gets(matrix.Batch{})
	w.wants("refused after the clock was set back", w.home.left[3:], "!four")
	// with a fast one, nobody waits.
	w = newTestWorld(t)
	for i := range 3 {
		w.gets(matrix.Batch{Invites: []matrix.Invite{{Room: fmt.Sprint("!", i)}}})
	}
	w.wants("refused at once", w.home.left, "!0", "!1", "!2")
}

func TestLogOfFaults(t *testing.T) {
	w := newTestWorld(t)
	w.gets(matrix.Batch{Unreadable: 7})
	if !strings.Contains(w.log.String(), "count=7") {
		t.Error("the log says nothing of them")
	}
	w.wants("the owner", w.told())
}

// A new pairing says what ends with the old one.
func TestDropped(t *testing.T) {
	var out bytes.Buffer
	p := &pairer{out: &out}
	if p.dropped(); out.Len() > 0 {
		t.Error("with no old pairing it says", out.String())
	}
	p.s = state{Pairing: &pairing{}, Queue: make([]message, 2), Waiting: make([]waiting, 1), Outbox: []item{{Text: sayOld}, {Text: received, React: true}}}
	p.dropped()
	for _, want := range []string{"the old chat is over", "3 message(s) of it waited", sayOld} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("it does not say %q: %s", want, out.String())
		}
	}
	if strings.Contains(out.String(), received) {
		t.Error("it names a reaction")
	}
}

// The bridge was off, or a pairing ran, when the key of a message came. The first
// batch after that has it, and then the ten minutes do not matter.
func TestKeyAfterAStop(t *testing.T) {
	begin := func() (*world, matrix.Refusal) {
		w := newTestWorld(t)
		lost := matrix.Refusal{Message: matrix.Message{Event: "$lost", Session: "NEW", Order: 1, Time: w.clock}, Reason: matrix.NoKey}
		w.gets(matrix.Batch{Refused: []matrix.Refusal{lost}})
		w.pass(3 * keyTime)
		w.restart()
		w.home.keys["NEW"] = true
		return w, lost
	}
	w, lost := begin()
	lost.Reason, lost.Text = "", "text"
	w.home.events["$lost"] = lost
	w.gets(matrix.Batch{})
	w.wants("the queue", w.queue(), "text")
	w.wants("the owner", w.told())

	// the homeserver does not give the event for some time.
	w, _ = begin()
	w.home.events["$lost"], w.home.readErr = lost, errors.New("no answer")
	w.gets(matrix.Batch{})
	w.pass(keyTime - time.Second)
	w.gets(matrix.Batch{})
	w.wants("the owner, too early", w.told())
	w.home.readErr = nil
	w.pass(holdTime)
	w.gets(matrix.Batch{})
	w.wants("the queue, after the errors", w.queue(), "text")

	// or never.
	w, _ = begin()
	w.home.readErr = errors.New("no answer")
	w.gets(matrix.Batch{})
	w.pass(keyTime)
	w.gets(matrix.Batch{})
	w.wants("the owner, with no answer", w.told(), sayUnread)
	if len(w.state.Waiting) != 0 {
		t.Error("it waits for ever")
	}
}

func TestLogOfWhatIsLeftOut(t *testing.T) {
	w := newTestWorld(t)
	w.gets(matrix.Batch{LeftOut: 7})
	if !strings.Contains(w.log.String(), "count=7") {
		t.Error("the log says nothing of them")
	}
	w.wants("the owner", w.told())
}

// While the bot pairs, strangers can invite it too. The list of rooms to leave has an
// end, and the invite of the owner gets in all the same.
func TestInvitesWhilePairing(t *testing.T) {
	w := newTestWorld(t)
	p := &pairer{Folder: w.folder, out: io.Discard}
	for i := range maxLeave {
		p.s.mustLeave(fmt.Sprint("!", i))
	}
	rooms, err := p.invited(t.Context(), []matrix.Invite{{Room: "!more", From: "@stranger:example.org"}, {Room: "!own", From: p.config.Owner}})
	if err != nil || len(rooms) != 1 || rooms[0] != "!own" {
		t.Errorf("%q, %v", rooms, err)
	}
	if len(p.s.Leave) != maxLeave+1 {
		t.Errorf("%d rooms to leave", len(p.s.Leave))
	}
}
