package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb/chatdbtest"
	"github.com/cortexobscura/orca-bridges/imessage/internal/gate"
	"github.com/cortexobscura/orca-bridges/imessage/internal/messages"
)

// This test program is also the osascript and the bot that gets killed.
func TestMain(m *testing.M) {
	switch os.Getenv("PROBE_CHILD") {
	case "osascript":
		os.Exit(osascript())
	case "bot":
		os.Exit(childBot())
	}
	os.Exit(m.Run())
}

// osascript stands for the real one and for Messages. FAKE_MODE says what it does
// with a send, and each send is one line in the file FAKE_LOG.
func osascript() int {
	args := os.Args[1:]
	if len(args) != 2 || args[0] != "-e" {
		return 3
	}
	if !strings.Contains(args[1], "send messageText") {
		fmt.Printf("iMessage\ton\tconnected\tE:%s\n", chatdbtest.Bot)
		return 0
	}
	var in struct{ Chat, Owner, Text string }
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil || in.Chat != chatdbtest.Chat || in.Owner != chatdbtest.Owner {
		fmt.Fprintln(os.Stderr, "execution error: (1001)")
		return 1
	}
	mode := os.Getenv("FAKE_MODE")
	if mode == "refuses" {
		fmt.Fprintln(os.Stderr, "execution error: nothing (1003)")
		return 1
	}
	f, err := os.OpenFile(os.Getenv("FAKE_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 3
	}
	_, _ = fmt.Fprintf(f, "%q\n", in.Text)
	_ = f.Close()
	fmt.Fprintln(os.Stderr, "started")
	db := chatdbtest.DB{Path: os.Getenv("FAKE_DB")}
	if mode == "kills the bot before" {
		_ = syscall.Kill(os.Getppid(), syscall.SIGKILL)
	}
	m := chatdbtest.Message{Text: in.Text, Mine: true, Set: "is_sent = 1, is_delivered = 1"}
	switch mode {
	case "lies":
		return 0
	case "looks received":
		m.Mine = false
	case "looks received and is changed":
		m.Mine, m.Text = false, alter(in.Text)
	case "not delivered":
		m.Set = "is_sent = 1"
	case "downgraded":
		m.Set = "is_sent = 1, is_delivered = 1, was_downgraded = 1"
	case "over sms":
		m.Set = "service = 'SMS'"
	case "to another chat":
		m.Chat = 2
	case "fails later":
		m.Set = "error = 22"
	}
	if _, err := db.Run(m.SQL()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 3
	}
	switch mode {
	case "kills the bot after":
		_ = syscall.Kill(os.Getppid(), syscall.SIGKILL)
	case "fails after the send":
		fmt.Fprintln(os.Stderr, "execution error: (-1712)")
		return 1
	}
	return 0
}

// alter changes a text in the ways that SameText does not know: another form of an
// accent, a variation selector, a lost emoji.
func alter(text string) string {
	return strings.NewReplacer("é", "e\u0301", "\U0001F44B\U0001F3FD", "\U0001F44B\uFE0F", "\U0001F469\u200D\U0001F469\u200D\U0001F467", "",
		"answer", "answer\uFE0F", "straight", "stra\u0131ght").Replace(text)
}

// fast is a clock that runs 20 times faster.
func fast() func() time.Time {
	start := time.Now()
	return func() time.Time { return start.Add(20 * time.Since(start)) }
}

// childBot runs the bot like the real program. KILL_AT is a step and how often it
// must come before the process kills itself there.
func childBot() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	step, n, _ := strings.Cut(os.Getenv("KILL_AT"), ":")
	left, _ := strconv.Atoi(n)
	db := chatdbtest.DB{Path: os.Getenv("FAKE_DB")}
	b := Bot{Dir: os.Getenv("PROBE_DIR"), DB: db.Reader(), App: messages.App{Osascript: os.Getenv("FAKE_OSASCRIPT"), Patience: 20 * time.Second},
		Log: slog.New(slog.NewTextHandler(os.Stdout, nil)), Poll: 50 * time.Millisecond, Retry: 50 * time.Millisecond, Now: fast(),
		Step: func(s string) {
			if s == step {
				if left--; left == 0 {
					_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
					select {}
				}
			}
		}}
	if err := b.Run(ctx); err != nil {
		fmt.Println("end:", err)
		return 1
	}
	return 0
}

type screen struct {
	lock sync.Mutex
	text bytes.Buffer
}

func (s *screen) Write(b []byte) (int, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.text.Write(b)
}

func (s *screen) String() string {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.text.String()
}

// world is a database, a paired folder and a fake osascript.
type world struct {
	t     *testing.T
	db    chatdbtest.DB
	dir   string
	fake  string
	sends string
	log   *screen
	clock time.Time // it moves only when the test says so
	ahead time.Duration
	bot   *Bot
}

// newWorld makes a world with a pairing that is one minute old.
func newWorld(t *testing.T, mode string) *world {
	t.Helper()
	tmp := t.TempDir()
	w := &world{t: t, db: chatdbtest.New(t), dir: filepath.Join(tmp, "bot"), fake: filepath.Join(tmp, "osascript"),
		sends: filepath.Join(tmp, "sends"), log: &screen{}, clock: time.Now()}
	if err := os.Mkdir(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w.mode(mode)
	info, err := w.db.Reader().Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s := state{Version: version, File: info.File, High: info.High, After: info.High, Pairing: gate.Pairing{
		Owner: chatdbtest.Owner, Bot: chatdbtest.Bot, Chat: chatdbtest.Chat, Row: info.High,
		Date: time.Since(time.Unix(978307200, 0)).Nanoseconds() - int64(time.Minute)}}
	if err = s.save(w.dir); err != nil {
		t.Fatal(err)
	}
	w.start()
	return w
}

// mode writes the fake osascript.
func (w *world) mode(mode string) {
	w.t.Helper()
	self, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nPROBE_CHILD=osascript FAKE_MODE='%s' FAKE_LOG='%s' FAKE_DB='%s' exec '%s' \"$@\"\n", mode, w.sends, w.db.Path, self)
	if err := os.WriteFile(w.fake, []byte(script), 0o700); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) now() time.Time { return w.clock.Add(w.ahead) }

// start makes a bot that knows only what is on the disk.
func (w *world) start() {
	w.t.Helper()
	w.bot = &Bot{Dir: w.dir, DB: w.db.Reader(), App: messages.App{Osascript: w.fake, Patience: 20 * time.Second},
		Log: slog.New(slog.NewTextHandler(w.log, nil)), Poll: 10 * time.Millisecond, Retry: 10 * time.Millisecond,
		Now: w.now, Step: func(string) {}}
	if err := w.bot.load(); err != nil {
		w.t.Fatal(err)
	}
}

// round does one round and waits for the send that it began.
func (w *world) round() error {
	err := w.bot.round(w.t.Context())
	if err == nil && w.bot.sending != nil {
		err = w.bot.sent(<-w.bot.sending)
	}
	return err
}

// rounds does some rounds, with more time between them than a row must be stable
// and than there must be between two answers.
func (w *world) rounds(n int) {
	w.t.Helper()
	for range n {
		if err := w.round(); err != nil {
			w.t.Fatal(err)
		}
		w.ahead += gate.Settle + time.Second
	}
}

// sent returns the numbers of the texts that were given to Messages.
func (w *world) sent() (all []int) {
	w.t.Helper()
	b, err := os.ReadFile(w.sends)
	if err != nil && !os.IsNotExist(err) {
		w.t.Fatal(err)
	}
	for line := range strings.Lines(string(b)) {
		text, err := strconv.Unquote(strings.TrimSpace(line))
		if err != nil {
			w.t.Fatal(err)
		}
		all = append(all, numberOf(text))
	}
	return all
}

func (w *world) want(what string, ok bool) {
	w.t.Helper()
	if !ok {
		w.t.Errorf("not so: %s\nstate: %+v\nsent: %v\nlog:\n%s", what, w.bot.state, w.sent(), w.log)
	}
}
