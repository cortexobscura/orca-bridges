package bridge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

func TestOneAnswer(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	event, q := w.asks("hello")
	if w.state.Open == nil || len(w.state.Open.Messages) != 0 {
		t.Error("the state still has the text of a question that orca has")
	}
	w.works(3 * time.Second)
	if len(w.got) != 1 || !w.got[0].React || w.got[0].Reply != event || w.got[0].Text != received {
		t.Errorf("the reaction: %+v", w.got)
	}
	w.answer(q, "hi")
	w.works(5 * time.Second)
	w.wants("the bot", w.texts(), "hello")
	w.wants("the owner", w.heard(), "hi")
	if last := w.got[len(w.got)-1]; last.Reply != event {
		t.Errorf("it answers %q", last.Reply)
	}
	if s := w.state; s.Open != nil || len(s.Outbox)+len(s.Late)+len(s.Queue) != 0 {
		t.Errorf("something is left: %+v", s)
	}
}

// A homeserver that waits when it was asked not to makes each question and each answer
// slower. The log says it one time in each run, and only when the time fits the setting.
func TestHomeserverThatWaits(t *testing.T) {
	t.Parallel()
	const warning = "the homeserver waits"
	two := func(w *sim) {
		w.reply = func(int) (string, bool) { return "hi", true }
		w.says("one")
		w.works(2 * time.Minute)
		w.says("two")
		w.works(2 * time.Minute)
	}
	for _, one := range []struct {
		floor, lag time.Duration
		want       int
	}{
		{0, 0, 0}, {500 * time.Millisecond, 0, 0}, {5 * time.Second, 0, 1}, {5 * time.Second, 800 * time.Millisecond, 1}, {0, 20 * time.Second, 0},
	} {
		w := newSim(t)
		w.floor, w.lag = one.floor, one.lag
		two(w)
		if got := strings.Count(w.log.String(), warning); got != one.want {
			t.Errorf("%+v: %d warnings:\n%s", one, got, w.log.String())
		}
		if one.want == 0 {
			continue
		}
		if !strings.Contains(w.log.String(), "timeout_min under [global.client.sync]") {
			t.Errorf("the warning does not name the setting:\n%s", w.log.String())
		}
		w.begins()
		two(w)
		if got := strings.Count(w.log.String(), warning); got != 2*one.want {
			t.Errorf("%+v: %d warnings after a new start", one, got)
		}
	}
	// the news came late, and not the answer: no sync of it was an empty one.
	w := newSim(t)
	w.works(time.Second)
	w.lag = 5 * time.Second
	w.says("one")
	w.current = false // so the next sync has no wait
	if err := w.round(w.ctx); err != nil {
		t.Fatal(err)
	}
	if len(w.state.Queue) != 1 || strings.Contains(w.log.String(), warning) {
		t.Errorf("%d messages, and the log:\n%s", len(w.state.Queue), w.log.String())
	}
}

// The process dies at each side of each effect. Each text of the owner reaches the
// bot at most one time. Each answer reaches the owner one time, or the owner is told.
func TestKilledAnywhere(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a line of an answer\n", partBytes/20+1)
	scenario := func(w *sim) {
		w.reply = func(n int) (string, bool) { return fmt.Sprintf("answer %d.\n%s", n, long), true }
		w.says("one")
		w.in(time.Second, func() { w.says("two") })
		w.in(30*time.Second, func() { w.says("three") })
	}
	const life = 2 * time.Minute
	whole := newSim(t)
	scenario(whole)
	whole.works(life)
	whole.wants("the bot, with no kill", whole.texts(), "one+two", "three")
	if n := len(whole.heard()); n != 4 {
		t.Fatalf("%d parts of two answers", n)
	}
	total := len(whole.points)
	t.Logf("%d places to die", total)
	for at := 1; at <= total; at++ {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			t.Parallel()
			w := newSim(t)
			scenario(w)
			w.killAt = at
			_ = w.run(life)
			if !w.dead {
				t.Fatalf("it is not dead after %d points", len(w.points))
			}
			where := fmt.Sprintf("killed at %d, %q", at, w.points[at-1])
			w.begins()
			w.works(life)
			all := strings.Join(w.texts(), "+")
			heard := w.heard()
			told := 0
			for _, text := range heard {
				if text == "note: "+sayUnknown {
					told++
				} else if strings.HasPrefix(text, "note: ") {
					t.Errorf("%s: the owner hears %q", where, text)
				}
			}
			if told > 1 {
				t.Errorf("%s: the owner is told %d times", where, told)
			}
			for _, text := range []string{"one", "two", "three"} {
				if n := strings.Count(all, text); n > 1 || n == 0 && told == 0 {
					t.Errorf("%s: the bot got %q %d times", where, text, n)
				}
			}
			for n := range w.questions {
				parts := split(w.secrets, fmt.Sprintf("answer %d.\n%s", n+1, long))
				count := 0
				for i, text := range heard {
					if text != parts[0] {
						continue
					}
					count++
					if i+1 >= len(heard) || heard[i+1] != parts[1] {
						t.Errorf("%s: the parts of answer %d are not in order", where, n+1)
					}
				}
				if count > 1 || count == 0 && told == 0 {
					t.Errorf("%s: the owner got answer %d %d times", where, n+1, count)
				}
			}
			if s := w.state; s.Open != nil || len(s.Outbox)+len(s.Late)+len(s.Queue) != 0 {
				t.Errorf("%s: something is left", where)
			}
		})
	}
}

// Orca does not run. The owner hears of it one time, and nothing is lost.
func TestNoOrca(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	w.offline = true
	w.says("one")
	w.works(time.Minute)
	w.says("two")
	w.works(time.Hour)
	w.wants("the owner", w.heard(), "note: "+sayOffline)
	if w.state.Outage == nil {
		t.Error("the state does not know of it")
	}
	w.begins()
	w.works(time.Minute)
	w.wants("the owner, after a new start", w.heard(), "note: "+sayOffline)
	w.offline = false
	w.reply = func(int) (string, bool) { return "both", true }
	w.works(time.Minute)
	w.wants("the bot", w.texts(), "one+two")
	w.wants("the owner, at the end", w.heard(), "note: "+sayOffline, "both")
	// it ends in the middle of a send that had no effect.
	w.fail["Send"] = errOffline
	w.says("three")
	w.works(time.Minute)
	w.says("four")
	w.works(time.Minute)
	delete(w.fail, "Send")
	w.works(time.Minute)
	w.wants("the bot, after the second time", w.texts(), "one+two", "three+four")
	w.wants("the owner, after the second time", w.heard(), "note: "+sayOffline, "both", "note: "+sayOffline, "both")
}

// Orca runs, and does not do what the bridge needs.
func TestFaultOfOrca(t *testing.T) {
	t.Parallel()
	broken := errors.New("orca output is not a result")
	for _, call := range []string{"CreateTerminal", "Chats"} {
		w := newSim(t)
		w.fail[call] = broken
		w.says("one")
		w.works(faultWait)
		w.wants(call+", for a short time", w.heard())
		w.works(time.Hour)
		w.wants(call+", for a long time", w.heard(), "note: "+sayFault)
		w.wants(call+": the bot", w.texts())
		delete(w.fail, call)
		w.works(2 * time.Minute)
		w.wants(call+", at the end", w.texts(), "one")
	}
}

// The send ends with an error. Only one that proves that nothing was sent can lead
// to a second try.
func TestSendFails(t *testing.T) {
	t.Parallel()
	for what, one := range map[string]struct {
		before, after error
		say           string
		bot           int
	}{
		"no answer, and the bot has it":       {nil, context.DeadlineExceeded, sayUnknown, 1},
		"no answer, and the bot has it not":   {context.DeadlineExceeded, nil, sayUnknown, 0},
		"a broken answer":                     {nil, errors.New("orca output is not a result"), sayUnknown, 1},
		"an error that says nothing about it": {nil, &orca.Error{Code: "runtime_unavailable"}, sayUnknown, 1},
		"orca refuses it":                     {&orca.Error{Code: "invalid_argument"}, nil, sayRefused, 0},
	} {
		w := newSim(t)
		w.reply = func(int) (string, bool) { return "too late", true }
		if one.before != nil {
			w.fail["Send"] = one.before
		}
		if one.after != nil {
			w.broken["Send"] = one.after
		}
		event := w.says("one")
		w.works(time.Hour)
		if len(w.questions) != one.bot {
			t.Errorf("%s: the bot got it %d times", what, len(w.questions))
		}
		w.wants(what, w.heard(), "note: "+one.say)
		if last := w.got[len(w.got)-1]; last.Reply != event {
			t.Errorf("%s: the word names %q", what, last.Reply)
		}
		// the next one goes.
		w.fail, w.broken = map[string]error{}, map[string]error{}
		w.says("two")
		w.works(time.Minute)
		w.wants(what+", and the next one", w.heard(), "note: "+one.say, "too late")
	}
}

// An answer comes one time, and only from the chat that got the question.
func TestMail(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	other := q
	other.chat = uuidOf(7)
	w.answer(other, "from another chat")
	other = q
	other.id = "msg_other"
	w.answer(other, "to another question")
	w.post(q, orca.Message{ID: "msg_x", From: "orca_session_id:" + q.chat, ThreadID: q.id, Body: "with no mark"})
	w.works(10 * time.Second)
	w.wants("the owner, with false mail", w.heard())
	w.answer(q, "right")
	w.answer(q, "again")
	w.works(10 * time.Second)
	w.answer(q, "and again")
	w.works(10 * time.Second)
	w.begins()
	w.answer(q, "after a new start")
	_, q = w.asks("two")
	w.answer(q, "second")
	w.works(10 * time.Second)
	w.wants("the owner", w.heard(), "right", "second")
}

// The answer comes while the bridge is off, or Orca gave it to a check whose result
// did not arrive.
func TestMailThatWasRead(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.answer(q, "one")
	w.begins()
	w.works(10 * time.Second)
	w.wants("after a new start", w.heard(), "one")

	// it was read before the start.
	_, q = w.asks("read")
	w.answer(q, "read")
	w.mail[len(w.mail)-1].read = true
	w.begins()
	w.in(5*time.Second, func() {})
	w.works(5 * time.Second)
	w.wants("at once after a new start", w.heard(), "one", "read")

	_, q = w.asks("two")
	w.broken["Wait"] = context.DeadlineExceeded
	w.works(2 * time.Second)
	w.answer(q, "two")
	w.works(2 * time.Second)
	delete(w.broken, "Wait")
	w.works(time.Minute)
	w.wants("after a lost check", w.heard(), "one", "read", "two")

	// a check for a late question gets the answer before the bridge knows the question.
	w = newSim(t)
	w.asks("late")
	w.works(answerWait + time.Minute)
	w.reply, w.slow = func(int) (string, bool) { return "at once", true }, true
	w.asks("three")
	w.works(time.Minute)
	w.wants("a fast answer", w.heard(), "note: "+sayWaiting, "at once")
}

func TestMailCannotBeRead(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	broken := errors.New("orca result has no messages field")
	w.fail["Wait"], w.fail["All"] = broken, broken
	w.works(faultWait)
	w.wants("for a short time", w.heard())
	w.works(faultWait)
	w.wants("for some minutes", w.heard(), "note: "+sayMail)
	clear(w.fail)
	w.works(2 * time.Minute)
	if w.state.MailWarned {
		t.Error("the fault is not over")
	}
	w.answer(q, "answer")
	w.works(time.Minute)
	w.wants("at the end", w.heard(), "note: "+sayMail, "answer")
}

func TestLateAnswer(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, one := w.asks("one")
	w.says("two")
	w.works(answerWait - time.Minute)
	w.wants("the bot, while it works", w.texts(), "one")
	w.works(2 * time.Minute)
	w.wants("the owner, after 10 minutes", w.heard(), "note: "+sayWaiting)
	w.wants("the bot, after 10 minutes", w.texts(), "one", "two")
	w.answer(w.questions[1], "to two")
	w.works(time.Minute)
	w.answer(one, "to one")
	w.works(time.Minute)
	w.wants("the owner, with both", w.heard(), "note: "+sayWaiting, "to two", "to one")

	// more than a day, with a part of it off.
	w = newSim(t)
	_, one = w.asks("one")
	w.works(answerWait + time.Minute)
	w.clock = w.clock.Add(lateAge)
	w.begins()
	w.works(time.Minute)
	w.answer(one, "too late")
	w.works(time.Minute)
	w.wants("the owner, after a day", w.heard(), "note: "+sayWaiting, "note: "+sayTooLate)

	// the bridge was off for a day, and the answer is there.
	w = newSim(t)
	_, one = w.asks("one")
	w.answer(one, "in time")
	w.clock = w.clock.Add(2 * lateAge)
	w.begins()
	w.works(time.Minute)
	w.wants("the owner, after two days", w.heard(), "in time")
}

func TestTooManyLate(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	for n := range maxLate + 1 {
		w.asks(fmt.Sprint("text ", n))
		w.clock = w.clock.Add(answerWait)
		w.works(time.Minute)
	}
	heard := strings.Join(w.heard(), "\n")
	if strings.Count(heard, sayWaiting) != maxLate+1 || strings.Count(heard, sayPushed) != 1 || len(w.state.Late) != maxLate {
		t.Errorf("%d late questions, the owner heard: %s", len(w.state.Late), heard)
	}
}

// Orca says that a turn ended with no mail. Then the chat says what became of it.
func TestTurnThatEnds(t *testing.T) {
	t.Parallel()
	const ended = `{"botRequestNotice":"%s"}`
	for what, one := range map[string]struct {
		notice string
		turn   orca.Turn
		want   string
	}{
		"an answer in the chat":  {"ended", orca.Turn{Found: true, Done: true, Text: "in the chat"}, "in the chat"},
		"no answer":              {"ended", orca.Turn{Found: true, Done: true}, "note: " + sayNothing},
		"a chat that forgot it":  {"ended", orca.Turn{Done: true, Text: "to another question"}, "note: " + sayNoRead},
		"a turn that failed":     {"The bot's turn failed: x", orca.Turn{Found: true, Text: "half of it"}, "note: " + sayFailed},
		"a turn that still runs": {"ended", orca.Turn{Found: true, Working: true}, ""},
	} {
		w := newSim(t)
		_, q := w.asks("one")
		w.turns[q.id] = one.turn
		w.post(q, orca.Message{ID: "msg_n", From: "run:x", ThreadID: q.id, Body: one.notice, Payload: fmt.Sprintf(ended, q.id)})
		w.works(time.Minute)
		var want []string
		if one.want != "" {
			want = append(want, one.want)
		}
		w.wants(what, w.heard(), want...)
		if what == "an answer in the chat" {
			continue
		}
		w.answer(q, "after all")
		w.works(2 * time.Minute)
		w.wants(what+", and an answer after it", w.heard(), append(want, "after all")...)
	}
}

// The mailbox was closed, so no mail can come. The bridge makes a new one for the
// next question, and looks for the answer in the chat.
func TestMailboxIsGone(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.closed[q.box] = true
	w.works(time.Minute)
	w.turns[q.id] = orca.Turn{Found: true, Done: true, Text: "in the chat"}
	w.works(time.Minute)
	w.wants("a turn that ended", w.heard(), "in the chat")
	_, two := w.asks("two")
	if two.box == q.box {
		t.Error("it uses the closed mailbox")
	}
	w.closed[two.box] = true
	w.turns[two.id] = orca.Turn{}
	w.works(faultWait)
	w.wants("a turn that nobody can see for a moment", w.heard(), "in the chat")
	w.works(10*time.Minute - faultWait)
	w.wants("a turn that nobody can see", w.heard(), "in the chat", "note: "+sayNoRead)
}

// Nothing goes out while somebody else is there, and an answer is not lost by that.
func TestThirdPersonAndTheAnswer(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.works(5 * time.Second)
	// the homeserver has not told of it: only the question right before a send sees it.
	w.third = true
	w.answer(q, "secret answer")
	w.works(time.Hour)
	w.wants("with a third person", w.heard())
	if !w.state.Quiet {
		t.Error("the bridge does not know of it")
	}
	w.batches = append(w.batches, matrix.Batch{Room: true, Third: true, RoomAt: 1})
	w.says("while they are there")
	w.works(time.Hour)
	w.wants("the bot", w.texts(), "one")
	w.begins()
	w.works(time.Minute)
	w.wants("after a new start", w.heard())
	w.third = false
	w.batches = append(w.batches, matrix.Batch{Room: true, Third: true, OnlyUs: true, RoomAt: 1})
	w.works(time.Minute)
	w.wants("alone again", w.heard(), "secret answer", "note: "+sayThird)

	// they come between two parts of an answer.
	w = newSim(t)
	_, q = w.asks("one")
	w.works(5 * time.Second)
	w.answer(q, strings.Repeat("x", partBytes+1))
	asked := 0
	w.came = func() { asked++; w.third = asked > 1 }
	w.works(time.Minute)
	if n := len(w.heard()); n != 1 {
		t.Errorf("%d parts went out", n)
	}
	w.came, w.third = nil, false
	w.batches = append(w.batches, matrix.Batch{Room: true, OnlyUs: true})
	w.works(time.Minute)
	w.wants("the rest", w.heard()[1:], "x")
}

// The bot was put out of the room, or the owner has left it. What waits stays for a
// day, and the bridge asks nobody anything meanwhile.
func TestRoomIsLost(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.works(5 * time.Second)
	w.third = true // for the bridge, all rooms that are not for the two alone are the same
	w.batches = append(w.batches, matrix.Batch{Room: true, Third: true, RoomAt: 1})
	w.answer(q, "answer")
	w.works(time.Hour)
	w.clock = w.clock.Add(21 * time.Hour)
	w.begins()
	w.works(time.Hour)
	if len(w.state.Outbox) != 1 || w.state.Outbox[0].Text != "answer" {
		t.Errorf("in the outbox after 23 hours: %+v", w.state.Outbox)
	}
	w.clock = w.clock.Add(2 * time.Hour)
	w.works(time.Minute)
	if len(w.state.Outbox) != 1 || w.state.Outbox[0].Text != sayLapsed {
		t.Errorf("in the outbox after a day: %+v", w.state.Outbox)
	}
	w.wants("the owner", w.heard())
}

// Somebody has upgraded the room. The owner hears of it one time.
func TestRoomIsReplaced(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	again := matrix.Batch{Replaced: true}
	w.batches = append(w.batches, again)
	w.works(time.Minute)
	w.batches = append(w.batches, again)
	w.works(time.Minute)
	w.begins()
	w.batches = append(w.batches, again)
	w.works(time.Minute)
	w.wants("the owner", w.heard(), "note: "+sayReplaced)
	_, q := w.asks("one")
	w.answer(q, "answer")
	w.works(time.Minute)
	w.wants("the owner, still in the old room", w.heard(), "note: "+sayReplaced, "answer")
}

func TestHomeserverIsAway(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.works(5 * time.Second)
	w.away = errCut
	w.answer(q, "answer")
	w.works(time.Hour)
	w.wants("while it is away", w.heard())
	if len(w.state.Outbox) != 1 || w.state.Away.IsZero() {
		t.Errorf("%d in the outbox, away since %v", len(w.state.Outbox), w.state.Away)
	}
	w.begins()
	w.works(time.Hour)
	w.away = nil
	w.lost = true // and the first answer to the send does not arrive
	w.works(2 * time.Minute)
	w.wants("when it is back", w.heard(), "answer")
	if len(w.state.Outbox) != 0 {
		t.Error("it is still in the outbox")
	}

	// for more than a day.
	w = newSim(t)
	_, q = w.asks("one")
	w.away = errCut
	w.answer(q, "one")
	w.works(time.Hour)
	w.clock = w.clock.Add(outboxAge)
	w.works(time.Hour)
	w.clock = w.clock.Add(outboxAge)
	w.away = nil
	w.works(5 * time.Minute)
	w.wants("after a day", w.heard(), "note: "+sayLapsed)
}

func TestSendToTheOwnerFails(t *testing.T) {
	t.Parallel()
	for what, one := range map[string]struct {
		err  error
		want []string
	}{
		"refused for good": {fmt.Errorf("send: %w", matrix.ErrRefused), []string{"note: " + sayNotTaken}},
		"no device":        {matrix.ErrNoDevice, []string{"answer"}},
		"another key":      {matrix.ErrOwnerChanged, []string{"answer"}},
		"any other error":  {errCut, []string{"answer"}},
	} {
		w := newSim(t)
		_, q := w.asks("one")
		w.works(5 * time.Second)
		tries := 0
		var keys []string
		w.putErr = func(i item) error {
			if i.Note {
				return nil
			}
			tries++
			keys = append(keys, i.Key)
			return one.err
		}
		w.answer(q, "answer")
		w.works(10 * time.Minute)
		if refused := errors.Is(one.err, matrix.ErrRefused); refused != (tries == 1) || tries > 70 {
			t.Errorf("%s: %d tries", what, tries)
		}
		w.putErr = nil
		w.works(2 * time.Minute)
		w.wants(what, w.heard(), one.want...)
		if last := w.got[len(w.got)-1]; !last.Note && last.key != keys[0] {
			t.Errorf("%s: another transaction for the same text", what)
		}
	}
	for _, fatal := range []error{matrix.ErrStore, matrix.ErrDamaged} {
		w := newSim(t)
		w.putErr = func(item) error { return fatal }
		w.says("one")
		if err := w.run(time.Minute); !errors.Is(err, fatal) {
			t.Errorf("want the end with %v, got %v", fatal, err)
		}
	}
}

// With a full disk nothing goes out that is not in the file.
func TestFullDiskOnTheWayOut(t *testing.T) {
	t.Parallel()
	full := errors.New("no space left")
	w := newSim(t)
	w.says("one")
	w.calling = func(string) { w.full = full }
	if err := w.run(time.Minute); !errors.Is(err, full) || len(w.questions) != 0 {
		t.Errorf("%d questions, %v", len(w.questions), err)
	}
	w.full, w.calling = nil, nil
	w.begins()
	w.works(time.Minute)
	w.wants("the bot, with room again", w.texts(), "one")

	w.answer(w.questions[0], "answer")
	w.full = full
	if err := w.run(time.Minute); !errors.Is(err, full) || len(w.heard()) != 0 {
		t.Errorf("the owner heard %q, %v", w.heard(), err)
	}
	w.full = nil
	w.begins()
	w.works(time.Minute)
	w.wants("the owner, with room again", w.heard(), "answer")
}

// A message that the owner takes back during the look for the mailbox does not go out.
func TestTakenBackInTheLastMoment(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	event := w.says("one")
	w.calling = func(name string) {
		if name == "Chats" {
			w.batches = append(w.batches, matrix.Batch{Deleted: []string{event}})
		}
	}
	w.works(time.Minute)
	w.wants("the bot", w.texts())
	w.wants("the owner", w.heard(), "note: "+sayGone)
}

// The clock is set back by days. Nothing waits until it is there again.
func TestClockGoesBack(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.putErr = func(item) error { return errCut }
	w.offline = true
	w.says("two")
	w.works(answerWait + time.Hour)
	w.clock = w.clock.Add(-10 * 24 * time.Hour)
	w.offline, w.putErr = false, nil
	w.answer(q, "to one")
	w.reply = func(int) (string, bool) { return "to two", true }
	w.works(3 * time.Minute)
	heard := strings.Join(w.heard(), "|")
	if !strings.Contains(heard, "to one") || !strings.Contains(heard, "to two") || len(w.state.Outbox) != 0 {
		t.Errorf("the owner heard %q", heard)
	}
	_, _ = w.asks("three")
	w.reply = nil
	w.asks("four")
	w.clock = w.clock.Add(-24 * time.Hour)
	w.works(answerWait + time.Minute)
	if len(w.state.Late) != 1 {
		t.Error("a question waits for longer than from the start")
	}
}

// After a sleep of the machine, the waits from before it are over, but nothing goes
// out before a sync says what happened meanwhile.
func TestSleep(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.works(5 * time.Second)
	w.putErr = func(item) error { return errCut }
	w.answer(q, "answer")
	w.works(5 * time.Minute)
	w.putErr = nil
	w.sendAfter = w.clock.Add(time.Hour)
	w.clock, w.woken = w.clock.Add(time.Second), time.Hour
	w.works(40 * time.Second)
	w.wants("the owner", w.heard(), "answer")
}

func TestLoopLogIsPrivate(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	w.reply = func(int) (string, bool) { return "a private answer, the-own-token", true }
	w.says("a private question")
	w.works(time.Minute)
	w.putErr = func(item) error { return fmt.Errorf("put https://matrix.example.org/%s: %w", room, errCut) }
	w.broken["Send"] = &orca.Error{Code: "x"}
	w.says("a private question")
	w.works(time.Minute)
	if len(w.questions) != 2 || !strings.Contains(w.log.String(), "a secret was removed") {
		t.Fatal("the log has too little for this test")
	}
	for _, word := range []string{"private", "example.org", "the-own-token", device} {
		if strings.Contains(w.log.String(), word) {
			t.Errorf("the log has %q", word)
		}
	}
	w.wants("the owner", w.heard(), "a private answer, [removed]")
}

// The bridge is stopped while a question goes to Orca. It waits for the ID, so the
// next start knows the question and gets its answer.
func TestStopDuringSend(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w.ctx = ctx
	w.calling = func(name string) {
		if name == "Send" {
			cancel()
		}
	}
	w.says("one")
	w.works(time.Minute)
	if len(w.questions) != 1 {
		t.Fatalf("%d questions", len(w.questions))
	}
	if err := w.finish(); err != nil {
		t.Fatal(err)
	}
	w.ctx, w.calling = t.Context(), nil
	w.begins()
	w.answer(w.questions[0], "hi")
	w.works(time.Minute)
	w.wants("the owner", w.heard(), "hi")
}

// An answer is there, and in the same moment something says that it must wait. The
// homeserver of the test complains when it goes out too early.
func TestAnswerMustWait(t *testing.T) {
	t.Parallel()
	for what, do := range map[string]func(*sim){
		"the machine slept": func(w *sim) { w.woken = time.Hour },
		"the members are in doubt": func(w *sim) {
			w.batches = append(w.batches, matrix.Batch{Room: true, Third: true, RoomAt: 1})
		},
		"a wrong answer about the members": func(w *sim) {
			w.came = func() { w.third = true; w.came = func() { w.third = false; w.came = nil } }
		},
	} {
		w := newSim(t)
		_, q := w.asks("one")
		w.works(5 * time.Second)
		w.atMail(func() { do(w) })
		w.answer(q, "hi")
		w.works(time.Minute)
		w.wants(what, w.heard(), "hi")
	}
}

// After a sleep of the machine nothing waits for the end of an old pause.
func TestSleepEndsThePauses(t *testing.T) {
	t.Parallel()
	const soon = 3 * time.Second
	w := newSim(t)
	_, q := w.asks("one")
	w.works(5 * time.Second)
	fails, last := 0, time.Time{}
	w.putErr = func(item) error { fails++; last = w.clock; return errCut }
	w.answer(q, "hi")
	for fails < 10 {
		w.works(time.Second)
	}
	w.putErr = func(item) error { last = w.clock; return nil }
	began := w.clock
	w.in(time.Second, func() { w.woken = time.Hour })
	w.works(2 * time.Minute)
	w.wants("the owner", w.heard(), "hi")
	if d := last.Sub(began); d > soon {
		t.Errorf("the answer waited for %v", d)
	}

	w = newSim(t)
	w.offline = true
	tries := 0
	w.says("one")
	w.calling = func(string) { tries++ }
	for tries < 10 {
		w.works(time.Second)
	}
	w.offline = false
	began, last = w.clock, time.Time{}
	w.calling = func(name string) {
		if last.IsZero() {
			last = w.clock
		}
	}
	w.in(time.Second, func() { w.woken = time.Hour })
	w.works(2 * time.Minute)
	if d := last.Sub(began); d > soon || len(w.questions) != 1 {
		t.Errorf("orca was asked after %v, %d questions", d, len(w.questions))
	}
}

// The clock was set back. What waits still gets too old after its time.
func TestClockSetBackWhileItWaits(t *testing.T) {
	t.Parallel()
	const back = 30 * 24 * time.Hour
	w := newSim(t)
	w.asks("one")
	w.works(answerWait + time.Minute)
	w.clock = w.clock.Add(-back)
	w.works(lateAge + time.Hour)
	w.wants("a late question", w.heard(), "note: "+sayWaiting, "note: "+sayTooLate)

	w = newSim(t)
	_, q := w.asks("one")
	w.works(5 * time.Second)
	w.putErr = func(item) error { return errCut }
	w.answer(q, "hi")
	w.works(time.Minute)
	w.clock = w.clock.Add(-back)
	w.works(outboxAge + time.Hour)
	w.putErr = nil
	w.works(5 * time.Minute)
	w.wants("an answer", w.heard(), "note: "+sayLapsed)
}

// Nobody misses a reaction that is too old.
func TestOldReaction(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	w.state.react("$x", w.clock, received)
	w.away = errCut
	w.works(outboxAge + time.Hour)
	w.away = nil
	w.works(10 * time.Minute)
	if len(w.got) != 0 || len(w.state.Outbox) != 0 {
		t.Errorf("the owner got %+v", w.got)
	}
}

// The bridge was killed, and its last wait for mail lives on. That one gets the
// answer, and Orca marks it as read.
func TestOldWaitTakesTheAnswer(t *testing.T) {
	t.Parallel()
	for what, one := range map[string]struct {
		age  time.Duration // of the question at the kill
		want []string
	}{
		"a new question":               {time.Minute, []string{"answer"}},
		"one that is late in a moment": {answerWait - 20*time.Second, []string{"answer"}},
		"one that is too old in a moment": {lateAge - 20*time.Second,
			[]string{"note: " + sayWaiting, "answer"}},
	} {
		w := newSim(t)
		_, q := w.asks("one")
		sent := w.state.Open.Sent
		if one.age > answerWait {
			w.works(answerWait + time.Minute)
			w.clock = sent.Add(one.age - time.Minute)
		}
		w.in(sent.Add(one.age).Sub(w.clock), func() {})
		w.works(sent.Add(one.age).Sub(w.clock))
		for len(w.held) == 0 || w.held[0].until.Sub(w.clock) < 5*time.Second {
			w.in(time.Second, func() {})
			w.works(time.Second)
		}
		w.dies()
		w.begins()
		w.in(2*time.Second, func() { w.answer(q, "answer") })
		w.works(2 * time.Second)
		if !w.mail[len(w.mail)-1].read {
			t.Fatalf("%s: the old wait did not get it", what)
		}
		w.works(oldWait + 5*time.Second)
		w.wants(what, w.heard(), one.want...)
	}
}

// The clock is set back after a start. The look at all mail does not wait for it.
func TestClockSetBackAfterAKill(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.begins()
	w.works(time.Second)
	w.clock = w.clock.Add(-24 * time.Hour)
	for _, h := range w.held { // its program has a clock that only goes on
		h.until = h.until.Add(-24 * time.Hour)
	}
	w.answer(q, "answer")
	w.mail[0].read = true
	w.works(oldWait + 5*time.Second)
	w.wants("the owner", w.heard(), "answer")
}

// The time of a question is over, and the mail cannot be read. The owner hears of
// both, and the next question can go.
func TestNoLookAtTheEnd(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	w.asks("one")
	w.works(answerWait - 4*time.Minute)
	broken := errors.New("orca result has no messages field")
	w.fail["Wait"], w.fail["All"] = broken, broken
	w.says("two")
	w.works(4*time.Minute + faultWait + time.Minute)
	w.wants("the owner", w.heard(), "note: "+sayMail, "note: "+sayWaiting)
	w.wants("the bot", w.texts(), "one", "two")
}

// A result is there, and somebody else took its signal.
func TestFinishWithNoSignal(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	ran := false
	w.start(func() func() error { return func() error { ran = true; return nil } })
	<-w.wake
	done := make(chan error, 1)
	go func() { done <- w.finish() }()
	select {
	case err := <-done:
		if err != nil || !ran {
			t.Errorf("the result was used: %v, %v", ran, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it hangs")
	}
}

// The owner deletes a message while it is on its way to Orca, and Orca does not get
// it.
func TestTakenBackDuringSend(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	w.hold, w.fail["Send"] = 5*time.Second, errOffline
	event := w.says("one")
	w.calling = func(name string) {
		if name == "Chats" {
			w.calling = nil
			w.in(2*time.Second, func() {
				if w.state.Open == nil || len(w.state.Open.Messages) != 1 {
					t.Error("the message is not on its way")
				}
				w.batches = append(w.batches, matrix.Batch{Deleted: []string{event}})
			})
		}
	}
	w.works(30 * time.Second)
	w.hold = 0
	delete(w.fail, "Send")
	w.works(time.Minute)
	w.wants("the bot", w.texts())
	heard := w.heard()
	w.wants("the owner", heard[max(0, len(heard)-1):], "note: "+sayGone)
}

// Each sync takes long. The questions still go.
func TestSlowHomeserver(t *testing.T) {
	t.Parallel()
	for _, lag := range []time.Duration{5 * time.Second, 16 * time.Second, 40 * time.Second, 3 * time.Minute} {
		w := newSim(t)
		w.lag = lag
		w.says("one")
		w.works(10*lag + time.Minute)
		w.wants(lag.String(), w.texts(), "one")
	}
}

// The mailbox was closed after the look at it, while the homeserver was away. An old
// look does not count.
func TestOldLook(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.answer(q, "answer")
	w.works(10 * time.Second)
	w.calling = func(name string) {
		if name == "Chats" {
			w.calling, w.away = nil, errCut
			w.closed[q.box] = true
			w.in(40*time.Second, func() { w.away = nil })
		}
	}
	w.says("two")
	w.works(3 * time.Minute)
	if len(w.questions) != 2 || w.questions[1].box == q.box {
		t.Errorf("%d questions, the last one from %s", len(w.questions), w.questions[len(w.questions)-1].box)
	}
}

// An Orca that ends each wait at once must not keep the computer busy.
func TestWaitThatDoesNotWait(t *testing.T) {
	t.Parallel()
	for what, mail := range map[string][]orca.Message{"no mail": {}, "the same mail": {{ID: "msg_x", Body: "x"}}} {
		w := newSim(t)
		w.asks("one")
		w.junk = mail
		w.works(5 * time.Minute)
		if w.waits < 60 || w.waits > 301 {
			t.Errorf("%s: %d calls in 5 minutes", what, w.waits)
		}
	}
}

// The end of a question waits for a good look at all mail, and each look finds a chat
// that does not work. That must not keep the computer busy.
func TestLookThatIsNeverGood(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, one := w.asks("one")
	w.works(answerWait + time.Minute)
	w.closed[one.box] = true
	w.asks("two")
	w.fail["Turns"] = errCut
	calls := 0
	w.calling = func(string) { calls++ }
	w.works(answerWait - time.Minute)
	calls = 0
	w.works(2*time.Minute + faultWait)
	if calls < 10 || calls > 500 {
		t.Errorf("%d calls in 4 minutes", calls)
	}
	w.wants("the owner", w.heard(), "note: "+sayWaiting, "note: "+sayWaiting)
}

// The machine sleeps while the end of a question waits for a look at the mail. The
// time of the sleep does not count as a try.
func TestSleepBeforeTheLastLook(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.works(answerWait - 5*time.Second)
	w.fail["Wait"], w.fail["All"] = errOffline, errOffline
	for w.bot.overdue.IsZero() {
		w.works(time.Second)
	}
	w.answer(q, "answer")
	w.mail[0].read = true
	clear(w.fail)
	w.clock, w.woken = w.clock.Add(time.Hour), time.Hour
	w.works(time.Minute)
	w.wants("the owner", w.heard(), "answer")
}

// The clock is set back after the last look at all mail. That look is from the
// future now, and still not from after the end of the question.
func TestClockSetBackBeforeTheLastLook(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.works(2 * oldWait)
	w.clock = w.clock.Add(-time.Hour)
	for _, h := range w.held {
		h.until = h.until.Add(-time.Hour)
	}
	w.works(5 * time.Minute)
	w.answer(q, "answer")
	w.mail[0].read = true
	w.works(answerWait)
	w.wants("the owner", w.heard(), "answer")
}

// The bridge was off until after the end of a question, and the mail cannot be read
// for some minutes after the start. The answer is there.
func TestNoMailAfterAStart(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	_, q := w.asks("one")
	w.answer(q, "answer")
	w.clock = w.clock.Add(time.Hour)
	w.begins()
	w.fail["Wait"], w.fail["All"] = errOffline, errOffline
	w.works(answerWait / 2)
	clear(w.fail)
	w.works(2 * time.Minute)
	w.wants("the owner", w.heard(), "answer")
}
