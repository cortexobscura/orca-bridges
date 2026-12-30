package bridge

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/irc/internal/chat"
	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
)

// A history can be empty one time and be there again. Nothing runs two times then, and
// what the bridge never saw is still found.
func TestHistoryComesBack(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	w.untilLog("the history was read")
	w.room.write("alice", "one", true)
	w.untilRoom("alice: answer 1")
	_ = w.stop()
	w.room.write("alice", "two", false)
	var all []mail.Mail
	w.room.set(func() { all, w.room.history = w.room.history, nil })
	w.start()
	w.untilRoom("alice: answer 1", "alice: "+sayHole)
	again := func() {
		n := strings.Count(w.log.String(), "the history was read")
		w.room.disconnect()
		w.room.connect()
		w.until("both reads", func() bool { return strings.Count(w.log.String(), "the history was read") >= n+2 })
		w.until("an empty outbox", func() bool { return len(w.state().Outbox) == 0 })
	}
	again() // it is still empty
	w.room.set(func() { w.room.history = all })
	again()
	again()
	w.room.write("alice", "three", true)
	w.untilAsked("one / two / three")
	w.until("the last answer", func() bool { return strings.HasSuffix(w.room.got(), "answer 3") })
	if n := strings.Count(w.room.got(), sayHole); n != 1 {
		t.Errorf("%d words about the hole", n)
	}
}

// The order holds also when the connection or the bridge ends before the older
// messages were read.
func TestOldGoesFirstAfterAnEnd(t *testing.T) {
	for name, end := range map[string]func(w *world){
		"of the connection": func(w *world) { w.room.disconnect() },
		"of the bridge":     func(w *world) { _ = w.stop(); w.room.set(func() { w.room.shut = true }); w.start() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.save(state{})
			w.room.write("alice", "old", false)
			w.room.read = func(string) error { return chat.ErrOffline }
			w.start()
			w.until("a read", func() bool { return w.room.count(&w.room.reads) > 0 })
			w.room.write("bob", "new", true)
			w.until("the new one", func() bool { return len(w.state().Queue) == 1 })
			end(w)
			time.Sleep(100 * time.Millisecond)
			if got := w.orca.texts(); got != "" {
				t.Fatalf("the bot has %s", got)
			}
			w.room.set(func() { w.room.read = nil })
			w.room.connect()
			w.untilAsked("old / new")
		})
	}
}

// With a history that was complete, nothing older can come, so no server is needed.
func TestACompleteQuestionNeedsNoServer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	w.until("both reads", func() bool { return strings.Count(w.log.String(), "the history was read") == 2 })
	w.orca.set(func() { w.orca.find = offline() })
	w.room.write("alice", "one", true)
	w.until("the question", func() bool { return len(w.state().Queue) == 1 })
	w.room.disconnect()
	w.until("the end", func() bool { return !w.state().Link.Online })
	w.orca.set(func() { w.orca.find = nil })
	w.untilAsked("one")
}

// After a line that nobody could read, an older question can be missing.
func TestALostLineHoldsNewQuestions(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start(func(b *Bridge) { b.lostWait = 300 * time.Millisecond })
	w.until("both reads", func() bool { return strings.Count(w.log.String(), "the history was read") == 2 })
	w.room.write("alice", "lost", false)
	w.room.event(chat.Event{Lost: true})
	w.room.write("bob", "new", true)
	w.untilAsked("lost / new")
}

// Two messages can have the same time. The order is the one of the history, also when
// the second came live and before the first.
func TestTheSameTime(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{})
	w.room.read = func(string) error { return chat.ErrOffline }
	w.start()
	w.until("a read", func() bool { return w.room.count(&w.room.reads) > 0 })
	at := time.Now().Add(-time.Second).Truncate(time.Millisecond)
	var all []string
	for i := range 6 {
		m := mail.Mail{Account: "alice", Nick: "alice", To: "kali", Text: fmt.Sprint(i), ID: fmt.Sprint("same", i), Time: at}
		w.room.set(func() { w.room.history = append(w.room.history, m) })
		if i == 2 || i == 4 {
			w.room.event(chat.Event{Mail: &m})
		}
		all = append(all, m.Text)
	}
	w.until("the live ones", func() bool { return len(w.state().Queue) == 2 })
	w.room.set(func() { w.room.read = nil })
	w.untilAsked(strings.Join(all, " / "))
}

// Before Orca gets a question, and before the server gets an answer, the state file
// says so. Else a kill at this moment makes it two times.
func TestSavedBeforeItGoesOut(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var faults []string
	w.orca.onSend = func() {
		if s := w.state(); s.Open == nil || s.Open.InOrca() || s.Open.Text != "hi" || len(s.Queue) != 0 {
			faults = append(faults, fmt.Sprintf("orca gets a question, and the file has %+v", s))
		}
	}
	w.room.send = func(m sent) (bool, error) {
		if s := w.state(); len(s.Outbox) != 1 || s.Outbox[0].Going == nil || s.Outbox[0].Going.Ref != m.ref {
			faults = append(faults, fmt.Sprintf("the server gets an answer, and the file has %+v", s))
		}
		return true, nil
	}
	w.start()
	w.untilLog("the history was read")
	w.room.write("alice", "hi", true)
	w.untilRoom("alice: answer 1")
	_ = w.stop()
	for _, f := range faults {
		t.Error(f)
	}
}

// What the log says about the state is in the file.
func TestTheLogComesAfterTheSave(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var faults []string
	seen := 0
	w.log.on = func(line string) {
		for text, ok := range map[string]func(s state) bool{
			"question accepted": func(s state) bool { return s.Last == 1 },
			"question sent":     func(s state) bool { return s.Open != nil && s.Open.InOrca() },
			"msg=answer":        func(s state) bool { return s.Open == nil && len(s.Outbox) == 1 },
			"msg=sent":          func(s state) bool { return len(s.Outbox) == 0 },
		} {
			if strings.Contains(line, text) {
				seen++
				if s := w.state(); !ok(s) {
					faults = append(faults, fmt.Sprintf("%s: the file has %+v", text, s))
				}
			}
		}
	}
	w.start()
	w.untilLog("the history was read")
	w.room.write("alice", "hi", true)
	w.untilLog("msg=sent")
	_ = w.stop()
	if seen != 4 {
		t.Errorf("%d lines", seen)
	}
	for _, f := range faults {
		t.Error(f)
	}
}

// The largest state that the limits allow can be read again.
func TestTheStateFileCanAlwaysBeRead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{})
	s, err := openStore(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	b := newBridge(w.cfg, "", w.room, w.orca, w.logger())
	b.store = s
	for i := range maxQueue {
		b.take(mail.Mail{Account: "alice", ID: fmt.Sprint(i), Time: time.Now(), Text: strings.Repeat("<", maxQuestion)}, true)
	}
	for i := range maxOutbox {
		s.say(route{Owner: "alice"}, int64(i), strings.Repeat("&", maxAnswer))
		s.Outbox[len(s.Outbox)-1].Going = nil
	}
	s.Outbox[0].Going = &going{Ref: "r", Left: maxAnswer - 1}
	s.Open = &question{Text: strings.Repeat(">", maxQuestion)}
	for i := range maxOwners {
		p := &place{Place: mail.Place{Floor: time.Now(), Known: map[string]time.Time{}}, Told: map[string]bool{}}
		for j := range maxLive {
			id := fmt.Sprintf("%026d", j) // the size of the ids of ergo
			p.Known[id], p.Told[id] = time.Now().UTC().Truncate(time.Millisecond), true
		}
		s.Places[fmt.Sprintf("%032d", i)] = p
	}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(w.cfg.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	got := w.state()
	t.Logf("%d bytes, %d questions, %d answers", info.Size(), len(got.Queue), len(got.Outbox))
	if len(got.Queue) < 20 || len(got.Outbox) < 10 {
		t.Errorf("only %d questions and %d answers", len(got.Queue), len(got.Outbox))
	}
	if got.Outbox[0].Going == nil || got.Outbox[len(got.Outbox)-2].N != maxOutbox-1 && got.Outbox[len(got.Outbox)-1].N != maxOutbox-1 {
		t.Error("the one on its way, or the newest one, was dropped")
	}
}

// The case of an account in the configuration can change between two starts.
func TestAwayInAnotherCase(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.cfg.Owners = []string{"Alice", "bob"}
	away, tries := true, 0
	w.room.send = func(m sent) (bool, error) {
		if m.owner == "bob" {
			return true, nil
		}
		tries++
		if away {
			return false, chat.ErrAway
		}
		return true, nil
	}
	w.save(state{Outbox: []answer{{N: 1, Owner: "ALICE", Text: "x", At: time.Now()}, {N: 2, Owner: "bob", Text: "y", At: time.Now()}}})
	w.start()
	w.untilRoom("bob: y") // it is the second, so nobody tries the first one any more
	if n := w.room.count(&tries); n != 1 {
		t.Errorf("%d tries for an owner who is away", n)
	}
	w.room.set(func() { away = false })
	w.room.event(chat.Event{Back: "Alice"})
	w.untilRoom("bob: y", "ALICE: x")
}

// A chat that nobody can read must not keep a question open.
func TestTheEndComesWithoutTheChat(t *testing.T) {
	for want, ago := range map[string]time.Duration{sayWaiting: time.Hour, sayTooLate: mailbox.LateAge + time.Hour} {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.orca.gone, w.orca.turnsErr = false, errors.New("no chat")
			w.orca.reply = nil
			w.orca.note("msg_9", "the turn ended")
			w.save(state{Last: 1, Mailbox: boxID, Open: &question{N: 1, Owner: "alice", At: time.Now(),
				Question: mailbox.Question{ID: "msg_9", Chat: chatID, Mailbox: boxID, Sent: time.Now().Add(-ago)}}})
			w.start(func(b *Bridge) { b.faultWait = 300 * time.Millisecond })
			w.untilLog("a chat could not be read")
			w.untilRoom("alice: " + want)
			w.room.write("alice", "next", true)
			w.untilAsked("next")
		})
	}
}

// The look at the chat after a notice needs a moment, and its result is better than
// "no answer yet".
func TestTheChatIsReadBeforeTheEnd(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.orca.gone, w.orca.turn = false, orca.Turn{Found: true, Done: true, Text: "in the chat"}
	w.orca.note("msg_9", "the turn ended")
	w.save(state{Last: 1, Mailbox: boxID, Open: &question{N: 1, Owner: "alice", At: time.Now(),
		Question: mailbox.Question{ID: "msg_9", Chat: chatID, Mailbox: boxID, Sent: time.Now().Add(-time.Hour)}}})
	w.start()
	w.untilRoom("alice: in the chat")
}

func TestAnAnswerWaitsAWeek(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	old := func(n int64, ago time.Duration) answer {
		return answer{N: n, Owner: "alice", Text: fmt.Sprint(n), At: time.Now().Add(-ago)}
	}
	w.save(state{Outbox: []answer{old(1, 7*24*time.Hour+time.Minute), old(2, 7*24*time.Hour-time.Hour)}})
	w.start()
	w.untilRoom("alice: 2")
	// and while the bridge runs
	_ = w.stop()
	w.room.send = func(sent) (bool, error) { return false, chat.ErrAway }
	w.save(state{Outbox: []answer{old(3, 7*24*time.Hour-300*time.Millisecond), old(4, time.Hour)}})
	w.start()
	w.until("one is left", func() bool { s := w.state(); return len(s.Outbox) == 1 && s.Outbox[0].N == 4 })
}

// A line can also be lost while the history is read. The owner who was read first needs
// another read then, and the new question waits for it.
func TestALineLostInARead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{})
	done := false
	w.room.read = func(owner string) error { // the lock of the room is held
		if owner != "bob" || done {
			return nil
		}
		done = true
		at := time.Now().Truncate(time.Millisecond)
		w.room.history = append(w.room.history, mail.Mail{Account: "alice", Nick: "alice", Text: "lost", ID: "x1", Time: at})
		w.room.tell(chat.Event{Lost: true})
		m := mail.Mail{Account: "bob", Nick: "bob", Text: "new", ID: "x2", Time: at.Add(time.Millisecond)}
		w.room.history = append(w.room.history, m)
		w.room.tell(chat.Event{Mail: &m})
		return nil
	}
	w.start(func(b *Bridge) { b.lostWait = 300 * time.Millisecond })
	w.untilAsked("lost / new")
}

// A server that gives the same page for ever stops neither the bridge nor the questions,
// and the place stays.
func TestTheSamePageForEver(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{})
	floor := w.state().Places["alice"].Floor
	w.room.loop = true
	w.room.write("alice", "one", false)
	w.start()
	w.untilAsked("one")
	if n := w.room.count(&w.room.reads); n > 6 {
		t.Errorf("%d reads", n)
	}
	if got := w.state().Places["alice"].Floor; !got.Equal(floor) {
		t.Errorf("the place moved to %v", got)
	}
}

// While the history has a hole, the place stays at each read, also after another start.
// So a message that the bridge never saw is found when the history is there again. The
// owner hears of it one time, and the questions do not wait for it.
func TestThePlaceStaysAtAHole(t *testing.T) {
	for history, server := range map[string]string{chat.OnDisk: "one", chat.InMemory: "two"} {
		t.Run(history, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			now := time.Now()
			known := message("alice", "known", now.Add(-2*time.Minute))
			w.save(state{Places: map[string]*place{"alice": {Place: mail.Place{Floor: now.Add(-time.Hour), Known: map[string]time.Time{known.ID: known.Time}}}}})
			w.room.info.History, w.room.info.Start = history, server
			floor := w.state().Places["alice"].Floor
			reads := func(why string) {
				t.Helper()
				n := strings.Count(w.log.String(), "the history was read")
				w.until("more reads "+why, func() bool { return strings.Count(w.log.String(), "the history was read") >= n+6 })
				if got := w.state().Places["alice"].Floor; !got.Equal(floor) {
					t.Fatalf("%s the place moved from %v to %v", why, floor, got)
				}
			}
			often := func(b *Bridge) { b.readWait = 20 * time.Millisecond }
			w.start(often)
			w.until("the word", func() bool { return strings.Contains(w.room.got(), "alice: "+sayHole) })
			reads("from time to time")
			w.room.write("alice", "during", true)
			w.untilAsked("during")
			reads("after a new message")
			w.room.disconnect()
			w.room.connect()
			reads("after a new connection")
			_ = w.stop()
			w.start(often)
			reads("after another start")
			w.room.set(func() {
				w.room.history = append([]mail.Mail{message("alice", "never seen", now.Add(-30*time.Minute)), known}, w.room.history...)
			})
			w.untilAsked("during / never seen")
			w.until("the place moves", func() bool { return w.state().Places["alice"].Floor.After(now.Add(-2 * time.Minute)) })
			w.until("the answer", func() bool { return strings.Contains(w.room.got(), "answer 2") })
			w.room.disconnect()
			w.room.connect()
			w.room.write("bob", "last", true)
			w.untilAsked("during / never seen / last")
			if n := strings.Count(w.room.got(), "alice: "+sayHole); n != 1 {
				t.Errorf("%d words about the hole", n)
			}
		})
	}
}

// What is too old for a question does not hold the place.
func TestAHoleEndsAfterADay(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	now := time.Now()
	there := message("alice", "there", now.Add(-time.Hour))
	gone := now.Add(time.Second - queueAge)
	w.save(state{Places: map[string]*place{"alice": {Place: mail.Place{Floor: now.Add(-48 * time.Hour), Known: map[string]time.Time{there.ID: there.Time, "gone": gone}}}}})
	w.room.history = []mail.Mail{there}
	w.start(func(b *Bridge) { b.readWait = 10 * time.Millisecond })
	w.until("the word", func() bool { return w.room.got() == "alice: "+sayHole })
	if p := w.state().Places["alice"]; time.Since(gone) < queueAge && (p.Floor.After(gone) || p.Floor.Before(now.Add(-queueAge))) {
		t.Errorf("the place is at %v", p.Floor)
	}
	w.until("the place moves", func() bool { return w.state().Places["alice"].Floor.Equal(there.Time.Add(-mail.Overlap)) })
	if p := w.state().Places["alice"]; len(p.Known) != 1 || len(p.Told) != 0 {
		t.Errorf("the place is %+v", p)
	}
}

// The server gives a live message out a moment before its history has it. That is no
// hole, but the place waits for it.
func TestTheHistoryIsAMomentLate(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{})
	s := w.byHand()
	s.page()
	s.page()
	floor := s.place("alice").Floor
	late := message("alice", "late", time.Now())
	w.room.event(chat.Event{Mail: &late})
	s.must(s.hear())
	for range 2 {
		s.all(false)
		s.page()
		s.page()
	}
	if !s.place("alice").Floor.Equal(floor) || len(s.store.Outbox) != 0 {
		t.Errorf("the place is at %v, and the outbox has %+v", s.place("alice").Floor, s.store.Outbox)
	}
	w.room.history = append(w.room.history, late)
	s.all(false)
	s.page()
	s.page()
	if !s.place("alice").Floor.After(floor) || len(s.store.Outbox) != 0 {
		t.Errorf("the place is at %v, and the outbox has %+v", s.place("alice").Floor, s.store.Outbox)
	}
	s.wantQueue("late")
}

// Orca can say more than one time that a turn ended. The wait for the chat goes on from
// the first word.
func TestManyNoticesDoNotMoveTheEnd(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.orca.gone, w.orca.turnsErr, w.orca.reply = false, errors.New("no chat"), nil
	w.save(state{Last: 1, Mailbox: boxID, Open: &question{N: 1, Owner: "alice", At: time.Now(),
		Question: mailbox.Question{ID: "msg_9", Chat: chatID, Mailbox: boxID, Sent: time.Now().Add(-time.Hour)}}})
	w.orca.note("msg_9", "the turn ended")
	w.start(func(b *Bridge) { b.faultWait = 300 * time.Millisecond })
	notes := 1
	w.until("the end", func() bool {
		if notes < 900 { // the fake has room for so many
			w.orca.set(func() { w.orca.note("msg_9", "the turn ended") })
			notes++
		}
		return strings.Contains(w.room.got(), sayWaiting)
	})
	if notes < 10 || notes >= 900 {
		t.Errorf("%d notices", notes)
	}
}
