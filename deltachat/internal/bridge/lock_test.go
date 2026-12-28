package bridge

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const childDir, childShared = "KALI_DELTA_TEST_DIR", "KALI_DELTA_TEST_SHARED"

// TestBridgeProcess is no test. It is a bridge in a process of its own, with a
// fake core, for the tests below.
func TestBridgeProcess(t *testing.T) {
	dir := os.Getenv(childDir)
	if dir == "" {
		t.Skip("only for other tests")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	x := newFixture(t)
	x.dir, x.shared = dir, os.Getenv(childShared)
	x.config.Bot, x.config.Workspace, x.config.OrcaBin = botID, workspace, "/usr/bin/false"
	x.db.accounts, x.db.configured = []uint32{1}, true
	x.db.seen, x.db.emoji = map[uint32]bool{}, map[uint32]string{}
	if world := os.Getenv(childOrca); world != "" {
		b, err := newBridge(x.Folder, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		b.orca = programOrca(t, world, oldWaitInTest)
		t.Fatal(b.run(ctx)) // The test kills it.
	}
	switch err := x.Run(ctx, slog.New(slog.DiscardHandler)); {
	case errors.Is(err, errTwin) && errors.As(err, new(Stop)):
		os.Exit(4)
	case errors.Is(err, errActive) && !errors.As(err, new(Stop)):
		os.Exit(3)
	case err != nil:
		t.Fatal(err)
	}
}

type process struct {
	*exec.Cmd
	done chan int // the exit code
}

func startBridge(t *testing.T, x *fixture, dir string, env ...string) process {
	t.Helper()
	// #nosec G204 -- this test binary.
	p := process{exec.Command(os.Args[0], "-test.run=^TestBridgeProcess$"), make(chan int, 1)}
	p.Env = append(append(os.Environ(), childDir+"="+dir, childShared+"="+x.shared), env...)
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = p.Wait()
		p.done <- p.ProcessState.ExitCode()
	}()
	t.Cleanup(func() { _ = p.Process.Kill() })
	return p
}

func (p process) ends(t *testing.T, code int) {
	t.Helper()
	select {
	case got := <-p.done:
		equal(t, "the exit code", got, code)
	case <-time.After(30 * time.Second):
		t.Fatal("the process did not end")
	}
}

// has waits until the process has the folder.
func (p process) has(t *testing.T, dir string) {
	t.Helper()
	var h Holder
	for range 1000 {
		var err error
		if h, err = Running(dir); err != nil {
			t.Fatal(err)
		}
		if h == (Holder{Held: true, Bridge: true, PID: p.Process.Pid}) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process %d does not have the folder, but %+v", p.Process.Pid, h)
}

// Real processes, because the lock of the kernel is what keeps two bridges from
// one account.
func TestTwoBridges(t *testing.T) {
	t.Parallel()
	x := paired(t)
	dirCopy := filepath.Join(t.TempDir(), "copy")
	if err := os.CopyFS(dirCopy, os.DirFS(x.dir)); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(x.dir, link); err != nil {
		t.Fatal(err)
	}

	first := startBridge(t, x, x.dir)
	first.has(t, x.dir)
	startBridge(t, x, x.dir).ends(t, 3)
	startBridge(t, x, link).ends(t, 3)
	startBridge(t, x, dirCopy).ends(t, 4)
	first.has(t, x.dir)
	x2 := *x.Folder
	x2.dir = dirCopy
	if err := x2.checkTwin(*x.owner(t)); !errors.Is(err, errTwin) {
		t.Errorf("the check of the copy: %v", err)
	}
	if err := x2.Pair(t.Context(), io.Discard, io.Discard); !errors.Is(err, errTwin) {
		t.Errorf("a pairing in the copy: %v", err)
	}
	if err := x.checkTwin(*x.owner(t)); err != nil {
		t.Errorf("the check of the folder that runs: %v", err)
	}

	// The next one can start after a normal end and after a kill.
	if err := first.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	first.ends(t, 0)
	second := startBridge(t, x, x.dir)
	second.has(t, x.dir)
	if err := second.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	second.ends(t, -1)
	// A child that was just starting can keep the lock for a moment.
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		h, err := Running(x.dir)
		if err == nil && !h.Held {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("after a kill: %+v, %v", h, err)
		}
	}
	startBridge(t, x, x.dir).has(t, x.dir)
}

// The version before the service wrote no process id.
func TestLockOfAnOlderVersion(t *testing.T) {
	t.Parallel()
	x := paired(t)
	file, err := os.Create(lockPath(x.dir))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err = file.WriteString("run"); err == nil {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		t.Fatal(err)
	}
	if h, err := Running(x.dir); err != nil || h != (Holder{Held: true, Bridge: true}) {
		t.Errorf("%+v, %v", h, err)
	}
	if err := x.Run(t.Context(), nil); !errors.Is(err, errActive) {
		t.Errorf("run: %v", err)
	}
}

// A child that starts can have a copy of the file for a moment. The lock ends
// anyway.
func TestUnlockWithACopyOfTheFile(t *testing.T) {
	t.Parallel()
	x := paired(t)
	file, err := os.OpenFile(lockPath(x.dir), os.O_RDWR, 0o600)
	if err == nil {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Dup(int(file.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	statefile.Release(file)
	if h, err := Running(x.dir); err != nil || h.Held {
		t.Errorf("%+v, %v", h, err)
	}
}

// A look at the lock is short, and stops no bridge that starts at that moment.
func TestLookWhileABridgeStarts(t *testing.T) {
	t.Parallel()
	x := paired(t)
	end := make(chan struct{})
	defer close(end)
	go func() {
		for {
			select {
			case <-end:
				return
			case <-time.After(100 * time.Microsecond):
				_, _ = Running(x.dir)
			}
		}
	}()
	for range 200 {
		unlock, err := x.lock(lockOfRun)
		if err != nil {
			t.Fatal(err)
		}
		unlock()
	}
}

// The service restarts the bridge while the bot works on a question.
func TestRestartInTheMiddleOfAQuestion(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.orca.reply = func(int, string) (string, bool) { return "", false }
		x.ok(t, func() {
			x.write(deltachat.Message{Text: "one"}, true)
			nap(20 * time.Second)
		})
		q := x.orca.questions[0]
		// The answer and the next message come while no bridge runs.
		x.orca.answer(q, "the answer")
		x.orca.reply = func(_ int, body string) (string, bool) { return "next", strings.Contains(body, "two") }
		x.write(deltachat.Message{Text: "two"}, false)
		x.ok(t, func() { nap(time.Minute) })
		equal(t, "the phone", x.phone(), []string{"the answer", "next"})
		equal(t, "the questions", len(x.orca.questions), 2)
	})
}
