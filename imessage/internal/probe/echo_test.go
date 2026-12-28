package probe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb"
	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb/chatdbtest"
	"github.com/cortexobscura/orca-bridges/imessage/internal/gate"
)

type msg = chatdbtest.Message

func TestEachMessageGetsOneAnswer(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	for i := range 5 {
		w.db.Add(t, msg{Text: fmt.Sprintf("secret %d “x”\n👋🏽", i)})
	}
	w.rounds(9)
	s := w.bot.state
	w.want("5 messages, each with one answer", len(s.Messages) == 5 && reflect.DeepEqual(w.sent(), []int{1, 2, 3, 4, 5}))
	for _, a := range s.Answers {
		w.want("delivered, with the same text", a.Row != 0 && !a.Delivered.IsZero() && !a.Changed && a.Failed == "")
	}
	w.want("nothing refused and nothing flipped", len(s.Refused) == 0 && len(s.Flips) == 0)
	b, err := os.ReadFile(statePath(w.dir))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b)+w.log.String(), "secret") || strings.Contains(w.log.String(), "example.org") {
		t.Error("a text or an address is in the state or in the log")
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	for _, m := range []msg{
		{Text: "a stranger", Handle: 2, Chat: 2},
		{Text: "a stranger in the chat", Handle: 2},
		{Text: "sms of the owner", Handle: 3, Set: "service = 'SMS'"},
		{Text: "sms that says it is imessage", Handle: 3},
		{Text: "in a group", Chat: 3},
		{Text: "old", Time: time.Now().Add(-time.Hour)},
		{Text: "a reaction", Set: "associated_message_type = 2000"},
	} {
		w.db.Add(t, m)
	}
	w.rounds(4)
	want := []string{
		string(gate.OtherSender), string(gate.OtherSender), string(gate.NotIMessage), string(gate.NotIMessage),
		string(gate.OtherChat), string(gate.Old), string(gate.NotPlain) + ": associated_message_type",
	}
	var got []string
	for _, r := range w.bot.state.Refused {
		got = append(got, r.Why)
	}
	w.want("each has its reason", reflect.DeepEqual(got, want))
	w.want("no answer", len(w.sent()) == 0 && len(w.bot.state.Messages) == 0)
}

// TestFlip has an answer of the bot that first looks like a message of the owner.
func TestFlip(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "looks received")
	w.db.Add(t, msg{Text: "hello"})
	w.rounds(2)
	w.want("the answer is out", len(w.sent()) == 1)
	if err := w.round(); err != nil { // the bot sees the row the first time
		t.Fatal(err)
	}
	w.ahead += time.Second
	w.db.Set(t, 3, "is_from_me = 1")
	w.rounds(4)
	s := w.bot.state
	w.want("no second answer", len(w.sent()) == 1 && len(s.Messages) == 1)
	w.want("the flip is in the report", len(s.Flips) == 1 && s.Flips[0].After >= time.Second && s.Stopped == "")
	w.want("the own row is found", s.Answers[0].Row == 3)
}

// TestFlipThatIsLate has the same, but the row looks received for a long time. Now
// only its text says that it is from the bot.
func TestFlipThatIsLate(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "looks received")
	w.db.Add(t, msg{Text: "hello"})
	w.rounds(6)
	s := w.bot.state
	w.want("refused by its text", len(s.Refused) == 1 && s.Refused[0].Why == string(gate.OwnText) && len(w.sent()) == 1)
	w.db.Set(t, 3, "is_from_me = 1")
	w.rounds(2)
	w.want("the own row is found", w.bot.state.Answers[0].Row == 3 && len(w.sent()) == 1)
}

// TestFlipAfterTheGate is the case that must never be. The bot stops for good.
func TestFlipAfterTheGate(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	id := w.db.Add(t, msg{Text: "hello"})
	w.rounds(3)
	w.want("one answer", len(w.sent()) == 1)
	w.db.Set(t, id, "is_from_me = 1")
	if err := w.round(); !errors.Is(err, ErrStopped) {
		t.Fatalf("got %v", err)
	}
	w.start()
	if err := w.bot.Run(t.Context()); !errors.Is(err, ErrStopped) || !errors.Is(Ready(w.dir), ErrStopped) {
		t.Errorf("a new start: got %v", err)
	}
}

// TestLateRow has a message that was sent an hour ago, while the computer slept,
// and a row that gets its chat only later.
func TestLateRow(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	w.bot.state.Pairing.Date -= int64(2 * time.Hour)
	w.db.Add(t, msg{Text: "in time"})
	w.db.Add(t, msg{Text: "late", Time: time.Now().Add(-time.Hour)})
	id := w.db.Add(t, msg{Text: "no chat yet", Chat: -1})
	w.db.Add(t, msg{Text: "after it"})
	w.rounds(6)
	s := w.bot.state
	w.want("three are there", len(s.Messages) == 3 && len(w.sent()) == 3)
	w.want("the late one is late", s.Messages[1].Arrived.Sub(s.Messages[1].Sent) > 50*time.Minute)
	w.want("the open row holds the place", s.After == id-1 && len(s.Refused) == 0)
	w.start() // also over a new start
	w.db.Do(t, fmt.Sprintf("INSERT INTO chat_message_join VALUES(1, %d);", id))
	w.rounds(4)
	s = w.bot.state
	w.want("the last one is there too, and none two times", len(s.Messages) == 4 && s.Messages[3].Row == id && len(w.sent()) == 4 && s.After == s.High)
}

func TestRowThatNeverGetsAChat(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	w.db.Add(t, msg{Text: "x", Chat: -1})
	w.rounds(3)
	w.want("it waits", len(w.bot.state.Refused) == 0)
	w.ahead += gate.JoinTime
	w.rounds(1)
	w.want("it is refused", len(w.bot.state.Refused) == 1 && w.bot.state.After == w.bot.state.High)
}

func TestSameGUIDComesAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	w.db.Add(t, msg{Text: "x", Set: "guid = 'one'"})
	w.rounds(3)
	w.db.Do(t, "DELETE FROM message WHERE guid = 'one';")
	w.db.Add(t, msg{Text: "x", Set: "guid = 'one'"})
	w.rounds(3)
	s := w.bot.state
	w.want("one answer, one refusal", len(w.sent()) == 1 && len(s.Refused) == 1 && s.Refused[0].Why == string(gate.Seen))
}

// TestSameGUIDIsRefusedOnce has a row with no chat, so that the row after it comes
// again in each look.
func TestSameGUIDIsRefusedOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	w.db.Add(t, msg{Text: "x", Set: "guid = 'one'"})
	w.rounds(3)
	w.db.Add(t, msg{Text: "no chat", Chat: -1})
	w.db.Do(t, "DELETE FROM message WHERE guid = 'one';")
	w.db.Add(t, msg{Text: "x", Set: "guid = 'one'"})
	w.rounds(6)
	s := w.bot.state
	w.want("one answer, one refusal", len(w.sent()) == 1 && len(s.Refused) == 1 && s.Refused[0].Why == string(gate.Seen))
}

// TestAcceptedGUIDIsNeverForgotten has a guid that is only in the messages.
func TestAcceptedGUIDIsNeverForgotten(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	w.db.Add(t, msg{Text: "x", Set: "guid = 'one'"})
	w.rounds(3)
	w.bot.state.Decided = nil
	w.db.Do(t, "DELETE FROM message WHERE guid = 'one';")
	w.db.Add(t, msg{Text: "x", Set: "guid = 'one'"})
	w.rounds(3)
	s := w.bot.state
	w.want("one answer, one refusal", len(w.sent()) == 1 && len(s.Refused) == 1 && s.Refused[0].Why == string(gate.Seen))
}

// TestFalseSuccess has an osascript that says that all is well and sends nothing.
func TestFalseSuccess(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "lies")
	w.db.Add(t, msg{Text: "x"})
	w.rounds(4)
	a := w.bot.state.Answers[0]
	w.want("tried, and nothing more", !a.Tried.IsZero() && a.Row == 0 && a.Sent.IsZero() && a.Fault == "")
	w.ahead += time.Hour
	w.start()
	w.rounds(4)
	w.want("never a second send", len(w.sent()) == 1)
	p := count(w.bot.state, nil, w.now())[0]
	w.want("the report has it as lost", p.lost == 1 && p.own == 0 && p.sent == 0 && p.delivered == 0)
	// The row can still come.
	w.db.Add(t, msg{Text: textOf(1), Mine: true, Set: "is_sent = 1, is_delivered = 1"})
	w.rounds(2)
	p = count(w.bot.state, nil, w.now())[0]
	w.want("it was only late", p.lost == 0 && p.delivered == 1 && p.slow == 1 && len(w.sent()) == 1)
}

func TestSendThatDidNotBegin(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "refuses")
	w.db.Add(t, msg{Text: "x"})
	w.rounds(4)
	w.want("the reason is there", strings.Contains(w.bot.state.Answers[0].Fault, "is off") && len(w.sent()) == 0)
	w.want("it is a failure", count(w.bot.state, nil, w.now())[0].failed == 1)
}

func TestErrorAfterTheSend(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "fails after the send")
	w.db.Add(t, msg{Text: "x"})
	w.rounds(5)
	w.want("one send, and its row counts", len(w.sent()) == 1 && w.bot.state.Answers[0].Row == 3 && w.bot.state.Answers[0].Fault == "")
}

func TestRowWithAnError(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "fails later")
	w.db.Add(t, msg{Text: "x"})
	w.rounds(4)
	p := count(w.bot.state, nil, w.now())[0]
	w.want("failed", w.bot.state.Answers[0].Failed == "22" && p.failed == 1 && p.own == 1 && len(w.sent()) == 1)
}

func TestAnswerThatGoesAnotherWay(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"over sms", "to another chat", "downgraded"} {
		w := newWorld(t, mode)
		w.db.Add(t, msg{Text: "x"})
		w.db.Add(t, msg{Text: "y"})
		w.rounds(2)
		if err := w.round(); !errors.Is(err, ErrStopped) {
			t.Errorf("%s: got %v", mode, err)
		}
		w.want("no more answers", len(w.sent()) == 1)
	}
}

func TestOwnRowThatIsNotTheAnswer(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "lies")
	w.db.Add(t, msg{Text: textOf(1), Mine: true}) // from an earlier test
	w.db.Add(t, msg{Text: "x"})
	w.db.Add(t, msg{Text: textOf(1), Mine: true}) // the same, after the message but before the send
	w.rounds(3)
	w.db.Add(t, msg{Text: "somebody writes as the bot", Mine: true})
	w.db.Add(t, msg{Text: textOf(11), Mine: true})
	w.rounds(3)
	w.want("not found", w.bot.state.Answers[0].Row == 0 && len(w.bot.state.Messages) == 1)
}

func TestReplacedAndChangedDatabase(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	w := newWorld(t, "sends")
	other := chatdbtest.New(t)
	if err := os.Rename(other.Path, w.db.Path); err != nil {
		t.Fatal(err)
	}
	// A new bot, which has the identity of the database only from the disk.
	w.bot.DB, w.bot.state = w.db.Reader(), state{}
	if err := w.bot.Run(ctx); !errors.Is(err, chatdb.ErrReplaced) || !Final(err) {
		t.Errorf("replaced: got %v", err)
	}
	w = newWorld(t, "sends")
	w.db.Add(t, msg{Text: "x"})
	w.db.Do(t, "ALTER TABLE message RENAME COLUMN service TO service2;")
	if err := w.bot.Run(ctx); !errors.Is(err, chatdb.ErrSchema) || !Final(err) {
		t.Errorf("a missing column: got %v", err)
	}
	w.want("nothing was decided", len(w.sent()) == 0)
}

// TestChangedCopies has rows of the bot that look received for good, with texts
// that Messages changed. Only a sign of the bot in the text can still refuse them.
func TestChangedCopies(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "looks received and is changed")
	w.db.Add(t, msg{Text: "hello"})
	w.rounds(12)
	w.want("one message, one send", len(w.sent()) == 1 && len(w.bot.state.Messages) == 1 && len(w.bot.state.Refused) == 1)

	w = newWorld(t, "sends")
	for i := range 4 { // one answer with each end
		w.db.Add(t, msg{Text: fmt.Sprint(i)})
	}
	w.rounds(8)
	w.want("four answers", len(w.sent()) == 4)
	copies := 0
	for n := 1; n <= 4; n++ {
		text := []rune(textOf(n))
		for _, changed := range []string{
			strings.ReplaceAll(textOf(n), "é", "e\u0301"), strings.ReplaceAll(textOf(n), "é", ""),
			textOf(n) + "\uFE0F", strings.ReplaceAll(textOf(n), "\U0001F44B", "\U0001F44B\uFE0F"),
			strings.ReplaceAll(textOf(n), "\U0001F44B\U0001F3FD", ""), alter(textOf(n)),
			string(text[:len(text)-1]), string(text[:14]), string(text[:len(front)]), string(text[4:]), strings.ToUpper(textOf(n)),
		} {
			w.db.Add(t, msg{Text: changed})
			copies++
		}
	}
	w.db.Add(t, msg{Text: "straight\" 'single' and curly"})
	w.db.Add(t, msg{Text: "line two\n\nline four"})
	copies += 2
	w.rounds(8)
	w.want("no copy is accepted", len(w.sent()) == 4 && len(w.bot.state.Messages) == 4 && len(w.bot.state.Refused) == copies)
	for _, r := range w.bot.state.Refused {
		w.want("refused by its text", r.Why == string(gate.OwnText))
	}
	w.db.Add(t, msg{Text: "5"})
	w.db.Add(t, msg{Text: "answer"})
	w.rounds(5)
	w.want("the owner can still write", len(w.bot.state.Messages) == 6 && len(w.sent()) == 6)
}

// TestLateDelivery has a delivery two hours after the send, when no message is
// looked at any more.
func TestLateDelivery(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "not delivered")
	w.db.Add(t, msg{Text: "x"})
	w.rounds(4)
	w.want("not delivered yet", w.bot.state.Answers[0].Row == 3 && w.bot.state.Answers[0].Delivered.IsZero())
	w.ahead += 2 * time.Hour
	w.rounds(1)
	w.db.Set(t, 3, "is_delivered = 1")
	w.rounds(1)
	w.want("delivered", !w.bot.state.Answers[0].Delivered.IsZero())
}

func TestFirstOwnRowCounts(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "not delivered")
	w.db.Add(t, msg{Text: "x"})
	w.rounds(3)
	w.db.Add(t, msg{Text: textOf(1), Mine: true})
	w.rounds(3)
	w.want("the first one", w.bot.state.Answers[0].Row == 3)
}

// TestOldGUIDsStay has more decided rows than the state keeps, while a row with no
// chat holds the place.
func TestOldGUIDsStay(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	open := w.db.Add(t, msg{Text: "no chat", Chat: -1})
	w.db.Add(t, msg{Text: "x"})
	w.rounds(3)
	s := &w.bot.state
	w.want("one answer, and the place is held", len(w.sent()) == 1 && s.After == open-1)
	for i := range maxDecided {
		s.decide(open+1000+int64(i), fmt.Sprint("other ", i))
	}
	w.rounds(3)
	w.want("no second answer", len(w.sent()) == 1 && len(s.Messages) == 1)
	w.want("no guid of a row that comes again is lost", len(s.Decided) >= maxDecided+1)
	s.After = open + 1000 + maxDecided
	s.forget()
	w.want("the old ones go", len(s.Decided) == maxDecided)
}

func TestRefusalsHaveALimit(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	w.bot.state.Refused = make([]refused, maxDecided)
	w.db.Add(t, msg{Text: "x", Handle: 2, Chat: 2})
	w.rounds(3)
	w.want("no more", len(w.bot.state.Refused) == maxDecided && w.bot.state.After == w.bot.state.High)
}

func TestNotTooManyAnswers(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	w.db.Add(t, msg{Text: "x"})
	w.db.Add(t, msg{Text: "y"})
	w.rounds(1)
	for range 3 {
		if err := w.round(); err != nil {
			t.Fatal(err)
		}
	}
	w.want("a pause between two", len(w.sent()) == 1)
	for range maxPerDay {
		w.bot.state.Answers = append([]answer{{Tried: w.now(), Fault: "x"}}, w.bot.state.Answers...)
	}
	w.ahead += time.Minute
	if err := w.round(); err == nil {
		t.Error("there is no limit for a day")
	}
	w.want("no more", len(w.sent()) == 1)
	w.ahead += 25 * time.Hour
	if err := w.round(); err != nil {
		t.Error("the next day:", err)
	}
	w.want("the next day has its own", len(w.sent()) == 2)
}

func TestTexts(t *testing.T) {
	t.Parallel()
	for n := 1; n < 30; n++ {
		if numberOf(textOf(n)) != n || numberOf(strings.ReplaceAll(textOf(n), "é", "e")+" ") != n {
			t.Errorf("%q", textOf(n))
		}
	}
	for _, text := range []string{"", "1", front, front + "x", "x" + front + "1", front + "99999999999999999999"} {
		if numberOf(text) != 0 {
			t.Errorf("%q", text)
		}
	}
}

// TestKill ends the bot with SIGKILL at each step of a send, starts it again, and
// looks how often the text was given to Messages.
func TestKill(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, at, mode string
		sends          int
		found          bool
	}{
		{"after the message was saved", "read:1", "sends", 1, true},
		{"after tried was saved, before the send", "tried:1", "sends", 0, false},
		{"in the send, before Messages has it", "", "kills the bot before", 1, true},
		{"in the send, after Messages has it", "", "kills the bot after", 1, true},
		{"after the send", "sent:1", "sends", 1, true},
		{"after the send that sent nothing", "sent:1", "lies", 1, false},
		{"after the own row was saved", "read:2", "sends", 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, c.mode)
			w.db.Add(t, msg{Text: "x"})
			first, out := w.child(c.at)
			err := first.Wait()
			if status, ok := first.ProcessState.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGKILL {
				t.Fatalf("it was not killed: %v\n%s", err, out)
			}
			if c.mode != "lies" {
				w.mode("sends")
			}
			second, out := w.child("")
			w.db.Add(t, msg{Text: "y"})
			for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				w.start()
				s := w.bot.state
				if len(s.Answers) == 2 && !s.Answers[1].Tried.IsZero() && (c.mode == "lies" && len(w.sent()) == 2 || !s.Answers[1].Delivered.IsZero()) {
					break
				}
				if time.Now().After(end) {
					t.Fatalf("the second message has no answer: %+v\n%s", s, out)
				}
			}
			_ = second.Process.Signal(syscall.SIGTERM)
			if err := second.Wait(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			w.start()
			n := 0
			for _, number := range w.sent() {
				if number == 1 {
					n++
				}
			}
			s := w.bot.state
			w.want(fmt.Sprintf("%d sends", c.sends), n == c.sends)
			w.want("one message, one answer", len(s.Messages) == 2 && len(s.Answers) == 2 && !s.Answers[0].Tried.IsZero())
			w.want("the own row", (s.Answers[0].Row != 0) == c.found)
		})
	}
}

func (w *world) child(killAt string) (*exec.Cmd, *screen) {
	w.t.Helper()
	self, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	cmd, out := exec.Command(self), &screen{}
	cmd.Env = append(os.Environ(), "PROBE_CHILD=bot", "PROBE_DIR="+w.dir, "FAKE_DB="+w.db.Path, "FAKE_OSASCRIPT="+w.fake, "KILL_AT="+killAt)
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = out, out, 5*time.Second
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd, out
}

// TestStopWaitsForTheSend stops the bot in the middle of a send.
func TestStopWaitsForTheSend(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	b, err := os.ReadFile(w.fake)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(w.fake, []byte(strings.Replace(string(b), "\n", "\ncase \"$2\" in *'send messageText'*) sleep 1;; esac\n", 1)), 0o700); err != nil {
		t.Fatal(err)
	}
	w.db.Add(t, msg{Text: "x"})
	cmd, out := w.child("")
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if w.start(); len(w.bot.state.Answers) == 1 && !w.bot.state.Answers[0].Tried.IsZero() {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no send:", out)
		}
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err, out)
	}
	w.want("the send came to its end", len(w.sent()) == 1 && strings.Contains(out.String(), "osascript is done"))
}

func TestOneProgramForEachFolder(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "sends")
	free, err := lockDir(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.bot.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "another") {
		t.Errorf("got %v", err)
	}
	free()
	if err = os.Chmod(w.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err = w.bot.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "chmod") {
		t.Errorf("got %v", err)
	}
}
