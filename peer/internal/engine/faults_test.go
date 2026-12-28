package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/peer/internal/job"
	"github.com/cortexobscura/orca-bridges/peer/internal/message"
)

// TestClockAhead: the clock is wrong for one round. The same order does not run again,
// and the own order still takes its answer.
func TestClockAhead(t *testing.T) {
	for _, jump := range []time.Duration{4 * day, 61 * day} {
		g, a, b := pair(t, goodList)
		text := b.from(nil)
		g.post(keyA, Message{Text: text})
		rounds(g, 3, b)
		own := b.order(job.ReleaseNotes, goodRepo)
		rounds(g, 1, b)
		right := b.clock
		b.clock = right.Add(jump)
		rounds(g, 1, b)
		b.clock = right.Add(time.Minute)
		g.post(keyA, Message{Text: text})
		rounds(g, 4, a, b)
		if b.reads != 1 || b.count("repeated") != 1 {
			t.Errorf("%s: the order ran %d times", jump, b.reads)
		}
		if got := b.answer(own); got.Status != message.Done || !got.Late {
			t.Errorf("%s: the own order has %+v", jump, got)
		}
	}
}

// TestClockBack: steps over midnight and back give no new caps, and the log says it one
// time.
func TestClockBack(t *testing.T) {
	g := newGroup()
	b := newSide(t, g, keyB, keyA, smallCap) // 2 a day
	midnight := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	send := func(at time.Time) {
		b.clock = at
		for range 3 {
			g.post(keyA, Message{Text: b.from(nil)})
		}
		rounds(g, 5, b)
	}
	send(midnight.Add(-time.Second))
	send(midnight.Add(time.Second))
	for range 4 {
		send(midnight.Add(-time.Second))
	}
	if b.reads != 4 || b.count("the clock went back") != 1 {
		t.Errorf("%d jobs ran on two days, %d lines", b.reads, b.count("the clock went back"))
	}
	send(midnight.Add(30 * day))
	send(midnight.Add(29 * day))
	if b.reads != 6 || b.count("the clock went back") != 2 {
		t.Errorf("%d jobs ran on three days, %d lines", b.reads, b.count("the clock went back"))
	}
	if send(midnight.Add(31 * day)); b.reads != 8 {
		t.Error("a later day gives no caps")
	}
}

// TestForget: an entry goes away only when it is old and there are too many.
func TestForget(t *testing.T) {
	g := newGroup()
	b := newSide(t, g, keyB, keyA, goodList)
	old := map[string]bool{}
	fill := func(number int, age time.Duration) {
		for range number {
			id := message.NewID()
			old[id] = age > keepIDs
			b.st.Seen[id] = b.clock.Add(-age)
		}
	}
	fill(5, keepIDs+2*time.Hour)
	fill(keepSeen-5, keepIDs-time.Hour)
	for range keepOwn + 3 {
		b.st.Orders[message.NewID()] = own{Job: job.ReleaseNotes, Input: []byte(goodRepo), Sent: b.clock.Add(-keepIDs - time.Hour), Status: message.Done}
	}
	rounds(g, 1, b)
	if len(b.st.Seen) != keepSeen || len(b.st.Orders) != keepOwn {
		t.Fatalf("%d in the ledger, %d own orders", len(b.st.Seen), len(b.st.Orders))
	}
	fill(3, 0)
	rounds(g, 1, b)
	if len(b.st.Seen) != keepSeen {
		t.Errorf("%d in the ledger", len(b.st.Seen))
	}
	fill(10, 0) // two old ones are left
	rounds(g, 1, b)
	if len(b.st.Seen) != keepSeen+8 {
		t.Errorf("%d in the ledger, so a younger one was forgotten", len(b.st.Seen))
	}
	for id := range b.st.Seen {
		if old[id] {
			t.Error("an old one is left, and a younger one is not")
		}
	}
	info := must[os.FileInfo](t)(os.Stat(filepath.Join(b.dir, stateFile)))
	if info.Size() > 3<<20 {
		t.Errorf("the state has %d bytes", info.Size())
	}
}

// TestJobsExpire: with no way out for the answers no job runs, and the jobs that wait
// still go away.
func TestJobsExpire(t *testing.T) {
	g := newGroup()
	b := newSide(t, g, keyB, keyA, `{"jobs":{"release-notes":{"repos":["`+repo+`"],"a_day":100}}}`)
	g.faults.fail = 1
	for range 8 {
		for range 25 {
			b.net.add(Message{Key: keyA, Ready: true, Text: b.from(nil)})
		}
		rounds(g, 1, b)
		b.clock = b.clock.Add(day)
	}
	if len(b.st.Jobs) > 100 || len(b.st.Outbox) > 130 || b.count("a job waited") == 0 {
		t.Errorf("%d jobs and %d messages wait", len(b.st.Jobs), len(b.st.Outbox))
	}
}

// TestUnreadable: a message that cannot be loaded stops the engine, and after a yes it
// goes on with the next one.
func TestUnreadable(t *testing.T) {
	g := newGroup()
	b := newSide(t, g, keyB, keyA, goodList)
	b.net.bad = b.net.add(Message{Change: true, Ready: true})
	b.net.add(Message{Key: keyA, Text: b.from(nil), Ready: true})
	rounds(g, 3, b)
	b.again()
	rounds(g, 1, b)
	if b.st.Stopped == "" || b.reads != 0 || b.count("stopped") != 1 {
		t.Fatalf("it is not stopped one time: %q", b.events)
	}
	b.yes(b.st.Stop)
	rounds(g, 3, b)
	if b.st.Stopped != "" || b.reads != 1 {
		t.Errorf("it does not go on: %q", b.events)
	}
}

// TestUnreadableOwn: an own message that cannot be loaded is a stop too, and is sent
// again after the yes.
func TestUnreadableOwn(t *testing.T) {
	g, a, b := pair(t, goodList)
	g.faults.stuck = 1
	id := a.order(job.ReleaseNotes, goodRepo)
	rounds(g, 1, a)
	a.net.bad = a.st.Outbox[0].Msg
	g.faults.stuck = 0
	rounds(g, 1, a)
	a.yes(a.st.Stop)
	rounds(g, 5, a, b)
	if a.st.Orders[id].Status != message.Done {
		t.Errorf("%q", a.events)
	}
}

// TestManyNotes: many changes during a stop do not push out an order that waits, also
// with a kill after the yes.
func TestManyNotes(t *testing.T) {
	g := newGroup()
	b := newSide(t, g, keyB, keyA, goodList)
	g.change()
	b.round()
	for range 2 {
		b.net.add(Message{Key: keyA, Text: b.from(nil), Ready: true})
	}
	for range 3 * keepHandled {
		g.change()
	}
	rounds(g, 2, b)
	b.yes(b.st.Stop)
	kills := 0
	b.die = func(point string) bool { kills++; return point == "saved" && kills < 3 }
	rounds(g, 4, b)
	if b.reads != 2 || b.st.Stopped != "" || len(b.st.Handled) > keepHandled {
		t.Errorf("%d jobs ran, stopped %q, %d handled", b.reads, b.st.Stopped, len(b.st.Handled))
	}
}

// TestEndOfProgram: a round with many messages ends at once when the program must end.
func TestEndOfProgram(t *testing.T) {
	g := newGroup()
	b := newSide(t, g, keyB, keyA, goodList)
	for range 50 {
		b.net.add(Message{Key: keyP, Text: "x", Ready: true})
	}
	ctx, cancel := context.WithCancel(t.Context())
	b.die = func(point string) bool {
		if point == "saved" {
			cancel()
		}
		return false
	}
	if err := b.Round(ctx); !errors.Is(err, context.Canceled) || len(b.st.Handled) != 1 {
		t.Errorf("%v after %d messages", err, len(b.st.Handled))
	}
}

// TestLookBeforeResend: a change during a job also holds back a message that waits from
// before a start.
func TestLookBeforeResend(t *testing.T) {
	g, a, b := pair(t, goodList)
	g.faults.stuck = 1
	b.order(job.ReleaseNotes, goodRepo)
	rounds(g, 1, b)
	g.faults.stuck = 0
	a.order(job.CheckPR, goodPull)
	rounds(g, 1, a)
	b.again()
	b.during = func() { g.members = append(four[:4:4], keyGuest) }
	rounds(g, 1, b)
	if b.runs != 1 || b.count("resent") != 0 || len(g.inbox(keyGuest, keyB)) != 0 || b.st.Stopped == "" {
		t.Errorf("%q", b.events)
	}
}

// TestWaiting: the transport still tries a message, so the engine does not send it again
// before a start.
func TestWaiting(t *testing.T) {
	g, a, _ := pair(t, goodList)
	g.faults.stuck = 1
	a.order(job.ReleaseNotes, goodRepo)
	for range 5 {
		rounds(g, 1, a)
		a.clock = a.clock.Add(time.Hour)
	}
	if a.count("resent") != 0 {
		t.Error("it was sent again")
	}
	a.again()
	if rounds(g, 1, a); a.count("resent") != 1 {
		t.Error("it was not sent again after a start")
	}
}

// TestSaveFails: the engine does not go on when it cannot save what it took or gave.
func TestSaveFails(t *testing.T) {
	g := newGroup()
	b := newSide(t, g, keyB, keyA, goodList)
	b.net.add(Message{Key: keyP, Text: "x", Ready: true})
	b.broken = func() error { return errBroken }
	if err := b.Round(t.Context()); !errors.Is(err, errBroken) {
		t.Errorf("after a message: %v", err)
	}
	b.broken = nil
	b.again()
	b.order(job.ReleaseNotes, goodRepo)
	b.die = func(point string) bool {
		if point == "sent" {
			b.broken = func() error { return errBroken }
		}
		return false
	}
	if err := b.Round(t.Context()); !errors.Is(err, errBroken) {
		t.Errorf("after a send: %v", err)
	}
	b.broken, b.die = nil, nil
	b.again()
	rounds(g, 2, b)
	if n := len(g.inbox(keyP, keyB)); n != 1 || len(b.st.Outbox) != 0 {
		t.Errorf("%d messages, %d wait", n, len(b.st.Outbox))
	}
}

// TestOpenEndsOldRun: Open ends a model run that a killed engine left behind.
func TestOpenEndsOldRun(t *testing.T) {
	g := newGroup()
	b := newSide(t, g, keyB, keyA, goodList)
	b.Close()
	lock := must[*os.File](t)(os.OpenFile(filepath.Join(b.dir, "run.lock"), os.O_CREATE|os.O_RDWR, 0o600))
	if err := statefile.Lock(lock, statefile.IsHeld); err != nil {
		t.Fatal(err)
	}
	run := exec.Command("sleep", "30")
	run.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	run.ExtraFiles = []*os.File{lock}
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- run.Wait() }()
	if err := errors.Join(statefile.Sign(lock, strconv.Itoa(run.Process.Pid)), lock.Close()); err != nil {
		t.Fatal(err)
	}
	b.open(b.dir)
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "killed") {
			t.Errorf("the run ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		_ = run.Process.Kill()
		t.Error("the old run goes on")
	}
}
