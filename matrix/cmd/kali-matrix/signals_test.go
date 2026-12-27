package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix/matrixtest"
)

// With this variable, the test program is kali-matrix.
const programEnv = "KALI_MATRIX_TEST_PROGRAM"

func TestMain(m *testing.M) {
	if os.Getenv(programEnv) != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// screen is what a person sees at a terminal.
type screen struct {
	t    *testing.T
	lock sync.Mutex
	text strings.Builder
}

func watchScreen(t *testing.T, person *os.File) *screen {
	s := &screen{t: t}
	go func() {
		b := make([]byte, 256)
		for {
			n, err := person.Read(b)
			s.lock.Lock()
			s.text.Write(b[:n])
			s.lock.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return s
}

func (s *screen) shown() string {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.text.String()
}

// sees waits until a text is there this many times.
func (s *screen) sees(text string, times int) {
	s.t.Helper()
	eventually(s.t, text, func() bool { return strings.Count(s.shown(), text) >= times }, s.shown)
}

func eventually(t *testing.T, what string, is func() bool, more func() string) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !is(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("this never came: %s\n%s", what, more())
		}
	}
}

// world is a homeserver, an owner and a home with a config.json.
type world struct {
	owner    *matrixtest.Owner
	home     string
	password string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	server := matrixtest.NewServer()
	t.Cleanup(server.Close)
	owner, bot, password, err := matrixtest.NewOwner(t.Context(), matrixtest.Env{URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	w := &world{owner, t.TempDir(), password}
	dir := filepath.Join(w.home, ".config", "kali-matrix")
	if err = os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]string{"homeserver": server.URL, "bot": bot, "owner": owner.ID()})
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(w.home, "password"), []byte(password), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *world) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], args...) // #nosec G204 G702 -- this program again
	cmd.Env = append(os.Environ(), programEnv+"=1", "HOME="+w.home, "XDG_CACHE_HOME="+filepath.Join(w.home, ".cache"))
	return cmd
}

// run starts the program with a terminal of its own, where keys make signals.
func (w *world) run(t *testing.T, args ...string) (person *os.File, s *screen, cmd *exec.Cmd) {
	t.Helper()
	cmd = w.command(t.Context(), args...)
	person, s = inTerminal(t, cmd)
	return person, s, cmd
}

func inTerminal(t *testing.T, cmd *exec.Cmd) (person *os.File, s *screen) {
	t.Helper()
	person, program := tty(t)
	s = watchScreen(t, person)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = program, program, program
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	return person, s
}

func typed(t *testing.T, person *os.File, text string) {
	t.Helper()
	if _, err := io.WriteString(person, text); err != nil {
		t.Fatal(err)
	}
}

const (
	passwordQuestion = "password of the bot account: "
	ctrlBackslash    = "\x1c"
	ctrlC            = "\x03"
	ctrlZ            = "\x1a"
)

// orderly wants the exit code 1 and the message of the program, and not the end by
// a signal or a stack trace.
func orderly(t *testing.T, s *screen, cmd *exec.Cmd) {
	t.Helper()
	err := cmd.Wait()
	failed, ok := errors.AsType[*exec.ExitError](err)
	if !ok || failed.ExitCode() != 1 {
		t.Errorf("the program ended with %v:\n%.2000s", err, s.shown())
	}
}

func TestPromptEndsInOrder(t *testing.T) {
	for name, key := range map[string]string{"ctrl-c": ctrlC, "ctrl-backslash": ctrlBackslash} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			person, s, cmd := w.run(t, "setup")
			s.sees(passwordQuestion, 1)
			if echoes(t, person) {
				t.Fatal("the terminal shows the password")
			}
			typed(t, person, "half")
			typed(t, person, key)
			orderly(t, s, cmd)
			s.sees("context canceled", 1)
			if !echoes(t, person) {
				t.Error("the terminal still hides what is typed")
			}
			if strings.Contains(s.shown(), "goroutine") || strings.Contains(s.shown(), "half") {
				t.Errorf("the screen has a stack trace or the password:\n%.2000s", s.shown())
			}
		})
	}
}

// TestPromptAfterStop is a person who presses ctrl-z at the password, and goes on
// with fg in a real shell. The shell makes the terminal show all in between.
func TestPromptAfterStop(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	cmd := w.command(t.Context())
	cmd.Path, cmd.Args = "/bin/sh", []string{"sh", "-i"}
	cmd.Env = append(cmd.Env, "ENV=", "PS1=ready> ", "TERM=dumb", "PROGRAM="+os.Args[0])
	person, s := inTerminal(t, cmd)
	s.sees("ready> ", 1)
	typed(t, person, "\"$PROGRAM\" setup\n")
	for round := 1; round <= 2; round++ {
		s.sees(passwordQuestion, round)
		typed(t, person, "half")
		typed(t, person, ctrlZ)
		s.sees("ready> ", 2*round)
		typed(t, person, "stty echo\n")
		s.sees("ready> ", 2*round+1)
		typed(t, person, "fg\n")
	}
	s.sees(passwordQuestion, 3)
	if echoes(t, person) {
		t.Error("the terminal shows the password after fg")
	}
	typed(t, person, w.password+"\n")
	s.sees("next: kali-matrix pair", 1)
	if strings.Contains(s.shown(), w.password) || strings.Contains(s.shown(), "half") {
		t.Errorf("the password is on the screen:\n%s", s.shown())
	}
}

// TestStopShowsAgain has a shell that does not repair the terminal after a stop,
// as one at a prompt does. It is there because a system can drop a ctrl-z for a
// program that has no shell.
func TestStopShowsAgain(t *testing.T) {
	t.Parallel()
	cmd := newWorld(t).command(t.Context())
	cmd.Path, cmd.Args = "/bin/sh", []string{"sh", "-mc", `sh -c 'echo "pid=$$."; exec "$PROGRAM" setup'; true`}
	cmd.Env = append(cmd.Env, "PROGRAM="+os.Args[0])
	person, s := inTerminal(t, cmd)
	s.sees(passwordQuestion, 1)
	_, after, _ := strings.Cut(s.shown(), "pid=")
	number, _, _ := strings.Cut(after, ".")
	pid, err := strconv.Atoi(number)
	if err != nil || pid <= 1 {
		t.Fatal("the program has no pid:", s.shown())
	}
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
	if echoes(t, person) {
		t.Fatal("the terminal shows the password")
	}
	typed(t, person, ctrlZ)
	eventually(t, "a terminal that shows what is typed", func() bool { return echoes(t, person) }, s.shown)
}

// TestPairEndsInOrder ends a pairing while the bot is in the room. The bot must
// leave it before the program ends, also when the terminal is gone.
func TestPairEndsInOrder(t *testing.T) {
	for name, end := range map[string]func(person *os.File, p *os.Process) error{
		"SIGTERM": func(_ *os.File, p *os.Process) error { return p.Signal(syscall.SIGTERM) },
		"SIGHUP":  func(_ *os.File, p *os.Process) error { return p.Signal(syscall.SIGHUP) },
		"ctrl-backslash": func(person *os.File, _ *os.Process) error {
			_, err := io.WriteString(person, ctrlBackslash)
			return err
		},
		"ctrl-c": func(person *os.File, _ *os.Process) error { _, err := io.WriteString(person, ctrlC); return err },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			if out, err := w.command(t.Context(), "setup", "-password-file", filepath.Join(w.home, "password")).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			person, s, cmd := w.run(t, "pair")
			s.sees("now open a new direct", 1)
			if err := w.owner.Invite(t.Context()); err != nil {
				t.Fatal(err)
			}
			s.sees("paste it here", 1)
			if alone, err := w.owner.Alone(t.Context()); err != nil || alone {
				t.Fatal("the bot is not in the room, so this proves nothing:", err)
			}
			if err := end(person, cmd.Process); err != nil {
				t.Fatal(err)
			}
			orderly(t, s, cmd)
			if alone, err := w.owner.Alone(t.Context()); err != nil || !alone {
				t.Error("the bot is still in the room:", err)
			}
		})
	}
}
