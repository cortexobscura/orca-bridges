package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	matrixtest.Child()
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
	ctrlU            = "\x15" // drops the line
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

// shell starts a shell at a prompt, as in a terminal window.
func (w *world) shell(t *testing.T) (person *os.File, s *screen) {
	t.Helper()
	cmd := w.command(t.Context())
	cmd.Path, cmd.Args = "/bin/sh", []string{"sh", "-i"}
	cmd.Env = append(cmd.Env, "ENV=", "PS1=ready> ", "TERM=dumb", "PROGRAM="+os.Args[0])
	person, s = inTerminal(t, cmd)
	s.sees("ready> ", 1)
	return person, s
}

// setup starts the program, with a shell or with none that could resume it.
func (w *world) setup(t *testing.T, shell bool) (person *os.File, s *screen) {
	t.Helper()
	if !shell {
		person, s, _ = w.run(t, "setup")
		return person, s
	}
	person, s = w.shell(t)
	typed(t, person, "echo go; \"$PROGRAM\" setup\n")
	s.sees("\ngo\r", 1)
	return person, s
}

// showsAll checks that the terminal shows again what is typed.
func showsAll(t *testing.T, person *os.File, s *screen, shell bool) {
	t.Helper()
	if !shell {
		eventually(t, "a terminal that shows what is typed", func() bool { return echoes(t, person) }, s.shown)
		return
	}
	// the shell can hide at its prompt, and show by itself.
	typed(t, person, "stty -a; echo done\n")
	s.sees("\ndone\r", 1)
	if words := strings.Fields(strings.ReplaceAll(s.shown(), ";", " ")); slices.Contains(words, "-echo") || !slices.Contains(words, "echo") {
		t.Errorf("the terminal still hides what is typed:\n%s", s.shown())
	}
}

var withShell = map[string]bool{"with a shell": true, "with no shell": false}

// TestPromptStays presses ctrl-z at the password. The program does not stop, and
// at no time shows what is typed.
func TestPromptStays(t *testing.T) {
	for name, shell := range withShell {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			person, s := w.setup(t, shell)
			for round := 1; round <= 3; round++ {
				s.sees(passwordQuestion, round)
				if echoes(t, person) {
					t.Fatal("the terminal shows the password")
				}
				typed(t, person, "half"+ctrlZ)
				for range 5 {
					time.Sleep(time.Millisecond)
					typed(t, person, "late")
				}
			}
			s.sees(passwordQuestion, 4)
			typed(t, person, ctrlU+w.password+"\n")
			s.sees("next: kali-matrix pair", 1)
			showsAll(t, person, s, shell)
			for _, text := range []string{w.password, "half", "late", "topped"} {
				if strings.Contains(s.shown(), text) {
					t.Errorf("%q is on the screen:\n%s", text, s.shown())
				}
			}
		})
	}
}

// TestPromptAfterStop stops the program from outside at the password, and changes
// the terminal in between, as a shell does.
func TestPromptAfterStop(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	person, s, cmd := w.run(t, "setup")
	s.sees(passwordQuestion, 1)
	var shows syscall.Termios
	err := settings(person, getSettings, &shows)
	shows.Lflag |= syscall.ECHO
	if err == nil {
		err = cmd.Process.Signal(syscall.SIGSTOP)
	}
	if err == nil {
		err = settings(person, setSettings, &shows)
	}
	if err == nil {
		err = cmd.Process.Signal(syscall.SIGCONT)
	}
	if err != nil {
		t.Fatal(err)
	}
	s.sees(passwordQuestion, 2)
	if echoes(t, person) {
		t.Error("the terminal shows the password after a stop")
	}
	typed(t, person, w.password+"\n")
	s.sees("next: kali-matrix pair", 1)
	if strings.Contains(s.shown(), w.password) {
		t.Errorf("the password is on the screen:\n%s", s.shown())
	}
}

// TestStopAfterPrompt presses ctrl-z after the password, while the homeserver takes
// its time. There it stops the program, as in each other one.
func TestStopAfterPrompt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	path := filepath.Join(w.home, ".config", "kali-matrix", "config.json")
	b, err := os.ReadFile(path) // #nosec G304 -- a file of this test
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]string
	if err = json.Unmarshal(b, &config); err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(config["homeserver"])
	if err != nil {
		t.Fatal(err)
	}
	logsIn, goOn := make(chan bool, 1), make(chan bool)
	forward := httputil.NewSingleHostReverseProxy(target)
	slow := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/login") {
			logsIn <- true
			<-goOn
		}
		forward.ServeHTTP(rw, r)
	}))
	t.Cleanup(slow.Close)
	config["homeserver"] = slow.URL
	if b, err = json.Marshal(config); err == nil {
		err = os.WriteFile(path, b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	person, s := w.setup(t, true)
	s.sees(passwordQuestion, 1)
	typed(t, person, w.password+"\n")
	<-logsIn
	typed(t, person, ctrlZ)
	eventually(t, "a stop", func() bool { return strings.Contains(s.shown(), "Stopped") }, func() string { close(goOn); return s.shown() })
	close(goOn)
	typed(t, person, "fg\n")
	s.sees("next: kali-matrix pair", 1)
}

// TestStopAnyTime presses ctrl-z at a random time from the start on. The program
// must never hang, and never leave a terminal that hides what is typed.
func TestStopAnyTime(t *testing.T) {
	for name, shell := range withShell {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for range 5 {
				w := newWorld(t)
				person, s := w.setup(t, shell)
				wait := rand.N(stopWithin) // #nosec G404 -- no secret
				time.Sleep(wait)
				typed(t, person, ctrlZ)
				resumed := 0
				eventually(t, "the end after a ctrl-z at "+wait.String(), func() bool {
					shown := s.shown()
					switch {
					case strings.Contains(shown, "next: kali-matrix pair"):
						return true
					case strings.Count(shown, "Stopped") > resumed:
						resumed++
						typed(t, person, "fg\n")
					case strings.HasSuffix(shown, passwordQuestion) && !echoes(t, person):
						// a new question drops what was typed before it.
						time.Sleep(50 * time.Millisecond)
						if s.shown() == shown {
							typed(t, person, ctrlU+w.password+"\n")
							time.Sleep(200 * time.Millisecond)
						}
					}
					return false
				}, s.shown)
				t.Log(wait, "stops:", resumed, "questions:", strings.Count(s.shown(), passwordQuestion))
				showsAll(t, person, s, shell)
				if strings.Contains(s.shown(), w.password) {
					t.Errorf("the password is on the screen:\n%s", s.shown())
				}
			}
		})
	}
}

// stopWithin is longer than the program needs to come to its question.
const stopWithin = 30 * time.Millisecond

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

// TestHardKill has a kill that no program can answer. While pair waits for the key,
// the terminal stays as it was. At the password it goes on hiding, and the README
// says what to do.
func TestHardKill(t *testing.T) {
	for name, text := range map[string]string{"pair": "paste it here", "setup": passwordQuestion} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			if name == "pair" {
				if out, err := w.command(t.Context(), "setup", "-password-file", filepath.Join(w.home, "password")).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
			// a shell with no prompt, because the ones with a prompt can repair the
			// terminal. it lives on, or the system would take the terminal away.
			cmd := w.command(t.Context())
			cmd.Path, cmd.Args = "/bin/sh", []string{"sh", "-c", `stty -a; "$PROGRAM" ` + name + ` & echo "number $! "; wait; echo killed; stty -a; stty sane; echo repaired; sleep 60`}
			cmd.Env = append(cmd.Env, "PROGRAM="+os.Args[0])
			person, s := inTerminal(t, cmd)
			if name == "pair" {
				s.sees("now open a new direct", 1)
				if err := w.owner.Invite(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			s.sees(text, 1)
			_, after, _ := strings.Cut(s.shown(), "number ")
			pid := 0
			if _, err := fmt.Sscan(after, &pid); err != nil || pid < 2 {
				t.Fatalf("no number of the process: %v\n%s", err, s.shown())
			}
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			s.sees("repaired", 1)
			shown := s.shown()
			_, end, _ := strings.Cut(shown, "killed\r\n")
			end, _, _ = strings.Cut(end, "repaired")
			same := strings.HasPrefix(shown, end)
			if hides := strings.Contains(end, "-echo "); end == "" || same != (name == "pair") || hides != (name == "setup") {
				t.Errorf("the settings are the same: %v, it hides: %v\n%s", same, hides, shown)
			}
			if !echoes(t, person) {
				t.Error("stty sane does not help")
			}
		})
	}
}
