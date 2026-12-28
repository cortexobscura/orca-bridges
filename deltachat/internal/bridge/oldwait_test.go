package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
)

// childOrca is for a TestBridgeProcess that uses the orca program below, and
// programDir makes the test binary that program.
const childOrca, programDir = "KALI_DELTA_TEST_ORCA", "FAKE_ORCA_DIR"

// oldWaitInTest is long enough for the start of a second bridge.
const oldWaitInTest = 8 * time.Second

// The bridge starts the test binary as orca, as it does with the real program. The
// folder has the file mail when an answer came, and the file read when a check
// brought it. The file calls has a line for each wait.
func init() {
	dir := os.Getenv(programDir)
	if dir == "" {
		return
	}
	args := strings.Join(os.Args[1:], " ")
	path := func(name string) string { return filepath.Join(dir, name) }
	there := func(name string) bool { _, err := os.Stat(path(name)); return err == nil }
	messages := []map[string]any{}
	answer := map[string]any{"id": "msg_a", "from_handle": "orca_session_id:" + uuidOf(100), "thread_id": "msg_q", "body": "the answer",
		"payload": `{"requestId":"msg_q","botAnswer":{}}`}
	switch {
	case strings.Contains(args, "check") && strings.Contains(args, "--all"):
		if there("mail") {
			messages = append(messages, answer)
		}
	case strings.Contains(args, "check"):
		calls, err := os.OpenFile(path("calls"), os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			os.Exit(3)
		}
		_, _ = calls.WriteString("wait\n")
		ms, _ := strconv.Atoi(os.Args[slices.Index(os.Args, "--timeout-ms")+1])
		oldest := false
		for end := time.Now().Add(time.Duration(ms) * time.Millisecond); len(messages) == 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			// The oldest wait has the lock until its end, and only it gets mail.
			oldest = oldest || syscall.Flock(int(calls.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
			if oldest && there("mail") && !there("read") {
				_ = os.WriteFile(path("read"), nil, 0o600)
				messages = append(messages, answer)
			}
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true, "result": map[string]any{"messages": messages,
		"terminal": map[string]any{"connected": true}, "chats": []map[string]any{{"id": homeID, "home": true}, {"id": uuidOf(100)}}}})
	os.Exit(0)
}

// shortWait is the orca client with waits for mail that a test can see the end of.
type shortWait struct {
	*orca.Client
	wait time.Duration
}

func (o shortWait) Wait(ctx context.Context, box string, wait time.Duration) ([]orca.Message, error) {
	return o.Client.Wait(ctx, box, min(wait, o.wait))
}

func programOrca(t *testing.T, dir string, wait time.Duration) Orca {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := orca.New(self)
	// A program built with -race sleeps for a second when it ends.
	c.Env = append(c.Env, programDir+"="+dir, "GORACE=atexit_sleep_ms=0")
	return shortWait{c, wait}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timeout: %s", what)
		}
	}
}

// The bridge is killed while it waits for an answer. The orca program that waits
// for it lives on, and gets the answer in place of the new bridge.
func TestKillWhileAQuestionIsOpen(t *testing.T) {
	t.Parallel()
	x := paired(t)
	x.edit(t, func(s *state) {
		s.Mailbox = "term_" + uuidOf(1)
		s.Open = &question{Reply: 20, Question: mailbox.Question{Sent: time.Now(), ID: "msg_q", Chat: uuidOf(100), Mailbox: s.Mailbox}}
	})
	world := t.TempDir()
	old := startBridge(t, x, x.dir, childOrca+"="+world)
	waits := func() int {
		b, _ := os.ReadFile(filepath.Join(world, "calls"))
		return strings.Count(string(b), "wait")
	}
	eventually(t, "the wait of the old bridge", func() bool { return waits() == 1 })
	if err := old.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	old.ends(t, -1)

	b, err := newBridge(x.Folder, slog.New(slog.NewTextHandler(&x.log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	b.orca = programOrca(t, world, 200*time.Millisecond)
	b.bot.oldWaits = b.now().Add(oldWaitInTest + time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	end := make(chan error, 1)
	go func() { end <- b.run(ctx) }()
	defer func() {
		cancel()
		if err := <-end; err != nil {
			t.Error(err)
		}
	}()
	eventually(t, "the wait of the new bridge", func() bool { return waits() > 1 })
	if err = os.WriteFile(filepath.Join(world, "mail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "somebody takes the mail", func() bool { _, err := os.Stat(filepath.Join(world, "read")); return err == nil })
	equal(t, "the phone while the old wait has the answer", len(x.phone()), 0)
	eventually(t, "the answer", func() bool { return len(x.phone()) > 0 })
	equal(t, "the phone", x.phone(), []string{"the answer"})
}

// The old wait gets the answer to a question of each age.
func TestOldWaitTakesTheAnswer(t *testing.T) {
	t.Parallel()
	for name, one := range map[string]struct {
		age  time.Duration // of the question at the kill
		want []string
	}{
		"a new question":                  {time.Minute, []string{"real"}},
		"one that is late in a moment":    {answerWait - 20*time.Second, []string{"real"}},
		"one that is too old in a moment": {lateAge - 20*time.Second, []string{sayWaiting, "real"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			talk(t, func(t *testing.T, x *fixture) {
				x.orca.reply = nil
				x.ok(t, func() {
					x.says("one")
					nap(30 * time.Second)
					s := x.saved(t)
					nap(time.Until(s.sent()[0].Sent.Add(one.age)))
				})
				x.orca.orphan = time.Now().Add(mailWait)
				x.ok(t, func() {
					nap(2 * time.Second)
					x.orca.answer(x.orca.questions[0], "real")
					nap(oldWait + 5*time.Second)
				})
				equal(t, "the phone", x.phone(), one.want)
			})
		})
	}
}

// The clock is set back after a start. The look at all mail does not wait for it.
func TestClockSetBackAfterAKill(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.orca.reply = nil
		x.ok(t, func() { x.says("one"); nap(time.Minute) })
		x.orca.orphan = time.Now().Add(mailWait)
		var jump time.Duration
		err := x.running(t, x.sleeps(&jump), func() {
			nap(2 * time.Second)
			x.change(func(*database) { jump = -24 * time.Hour })
			x.orca.answer(x.orca.questions[0], "real")
			nap(oldWait + mailWait + 5*time.Second)
		})
		equal(t, "the end", err, nil)
		equal(t, "the phone", x.phone(), []string{"real"})
	})
}

// The mail cannot be read at the end of a question. That holds the next one only for
// a time.
func TestNoLookAtTheEnd(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.orca.reply = nil
		x.ok(t, func() {
			x.says("one")
			nap(answerWait - 4*time.Minute)
			broken := errors.New("orca result has no messages field")
			x.orca.change(func() { x.orca.fail["Wait"], x.orca.fail["All"] = broken, broken })
			x.says("two")
			nap(4*time.Minute + faultWait + time.Minute)
		})
		equal(t, "the phone", x.phone(), []string{sayMail, sayWaiting})
		equal(t, "the questions", x.questions(t), [][]string{{"one"}, {"two"}})
	})
}

// An Orca that gives the same mail each time must not keep the computer busy.
func TestSameMailAgainAndAgain(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.orca.reply = nil
		x.orca.junk = []orca.Message{{ID: "msg_x", Body: "x"}}
		x.ok(t, func() { x.says("one"); nap(5 * time.Minute) })
		if n := x.orca.waits; n < 60 || n > 301 {
			t.Errorf("%d checks in 5 minutes", n)
		}
	})
}
