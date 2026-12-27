package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/service"
	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb/chatdbtest"
)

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

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
}

// TestMain takes the real database and the real osascript away from each test.
func TestMain(m *testing.M) {
	database = func() (string, error) { return "/nonexistent/chat.db", nil }
	osascript = "/nonexistent/osascript"
	newService = func(io.Writer) (*service.Service, error) { panic("a test without a fake launchd") }
	os.Exit(m.Run())
}

// setup has an invented database and an osascript that sends nothing.
func setup(t *testing.T, script string) chatdbtest.DB {
	t.Helper()
	db := chatdbtest.New(t)
	oldDatabase, oldScript := database, osascript
	database = func() (string, error) { return db.Path, nil }
	osascript = filepath.Join(t.TempDir(), "osascript")
	write(t, osascript, "#!/bin/sh\n"+script+"\n")
	t.Cleanup(func() { database, osascript = oldDatabase, oldScript })
	return db
}

const connected = `[ $# -eq 2 ] && printf 'iMessage\ton\tconnected\tE:bot@example.org\n'; exit 0`

func until(t *testing.T, out *screen, text string) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); !strings.Contains(out.String(), text); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%q did not come:\n%s", text, out)
		}
	}
}

func TestCheck(t *testing.T) {
	db := setup(t, connected)
	db.Add(t, chatdbtest.Message{Text: "secret", Handle: 4, Set: "service = 'SMS'"})
	out := &screen{}
	if err := run(t.Context(), []string{"check"}, nil, out); err != nil {
		t.Fatal(err, out)
	}
	for _, text := range []string{"has the known columns", `"SMS" 1, "iMessage" 1`, "can be controlled", "iMessage, on, "} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("%q is not there:\n%s", text, out)
		}
	}
	if strings.Contains(out.String(), "secret") || strings.Contains(out.String(), "5550100") {
		t.Error("a text or a sender is there")
	}
}

func TestCheckNamesWhatIsMissing(t *testing.T) {
	db := setup(t, "echo 'execution error: x (-1743)' >&2; exit 1")
	if os.Getuid() != 0 {
		if err := os.Chmod(db.Path, 0); err != nil {
			t.Fatal(err)
		}
	}
	out := &screen{}
	if err := run(t.Context(), []string{"check"}, nil, out); err == nil || !strings.Contains(out.String(), "automation permission is missing") ||
		os.Getuid() != 0 && !strings.Contains(out.String(), "full disk access is missing") {
		t.Errorf("got %v:\n%s", err, out)
	}
	setup(t, "exit 0")
	out = &screen{}
	if err := run(t.Context(), []string{"check"}, nil, out); err == nil || !strings.Contains(out.String(), "no iMessage account") {
		t.Errorf("got %v:\n%s", err, out)
	}
}

// TestAll goes the way of docs/hand-test.md: pair, mark, echo, report.
func TestAll(t *testing.T) {
	db := setup(t, connected)
	dir := filepath.Join(t.TempDir(), "bot")
	out, done := &screen{}, make(chan error, 1)
	in, typed := io.Pipe()
	go func() {
		done <- run(t.Context(), []string{"pair", "-dir", dir, "-owner", chatdbtest.Owner, "-bot", chatdbtest.Bot}, in, out)
	}()
	until(t, out, "10 minutes")
	db.Add(t, chatdbtest.Message{Text: regexp.MustCompile(`[A-Z2-7]{8}`).FindString(out.String())})
	until(t, out, "type yes")
	_, _ = io.WriteString(typed, "yes\n")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"mark", "-dir", dir, "unlocked", "1"}, nil, out); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	log := filepath.Join(t.TempDir(), "logs", "x.log")
	go func() { done <- run(ctx, []string{"service", "-dir", dir, "-log", log}, nil, io.Discard) }()
	db.Add(t, chatdbtest.Message{Text: "hello"})
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if b, _ := os.ReadFile(log); strings.Contains(string(b), "osascript is done") {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no answer")
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	out = &screen{}
	if err := run(t.Context(), []string{"report", "-dir", dir}, nil, out); err != nil || !strings.Contains(out.String(), "unlocked") {
		t.Fatalf("got %v:\n%s", err, out)
	}
	// A replaced database ends the service with no error, so launchd lets it be.
	other := chatdbtest.New(t)
	if err := os.Rename(other.Path, db.Path); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"service", "-dir", dir, "-log", log}, nil, io.Discard); err != nil {
		t.Error(err)
	}
	if err := run(t.Context(), []string{"echo", "-dir", dir}, nil, io.Discard); err == nil {
		t.Error("echo in a terminal says nothing about it")
	}
}

// fakeLaunchd writes each call of launchctl into a file.
func fakeLaunchd(t *testing.T) (calls, file string) {
	t.Helper()
	home := t.TempDir()
	calls, file = filepath.Join(home, "calls"), filepath.Join(home, "LaunchAgents", "x.plist")
	control := filepath.Join(home, "launchctl")
	write(t, control, fmt.Sprintf(`#!/bin/sh
echo "$@" >> '%s'
case "$1" in
bootstrap) touch '%s/on';;
bootout) rm -f '%[2]s/on';;
print) [ -e '%[2]s/on' ] || exit 113; echo '	pid = 4242';;
esac
`, calls, home))
	old := newService
	newService = func(out io.Writer) (*service.Service, error) {
		return &service.Service{Program: service.Program{Name: name, Option: "-dir"}, Label: "com.github.cortexobscura.imessage-probe",
			Bin: "/Users/bot/imessage-probe", Log: filepath.Join(home, "x.log"), File: file, Control: control, Out: out,
			Patience: 5 * time.Second, StartWait: 5 * time.Second, Poll: 10 * time.Millisecond}, nil
	}
	t.Cleanup(func() { newService = old })
	return calls, file
}

func TestInstallAndUninstall(t *testing.T) {
	calls, file := fakeLaunchd(t)
	dir := t.TempDir()
	if err := run(t.Context(), []string{"install", "-dir", dir}, nil, io.Discard); err == nil || !strings.Contains(err.Error(), "not paired") {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(calls); err == nil {
		t.Error("launchd was asked before the pairing")
	}
	write(t, filepath.Join(dir, "state.json"), `{"version":1,"file":"1","pairing":{"owner":"a@example.org","bot":"b@example.org","chat":"c","row":1,"date":1}}`)
	if err := run(t.Context(), []string{"install", "-dir", dir}, nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"<string>/Users/bot/imessage-probe</string>", "<string>service</string>", "<string>" + dir + "</string>", "<string>Aqua</string>"} {
		if !strings.Contains(string(b), text) {
			t.Errorf("%s is not in the file", text)
		}
	}
	for range 2 { // a second time does no harm
		if err = run(t.Context(), []string{"uninstall"}, nil, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = os.Stat(file); !os.IsNotExist(err) {
		t.Error("the file is still there")
	}
	if b, _ = os.ReadFile(calls); !strings.Contains(string(b), "bootstrap gui/") || !strings.Contains(string(b), "bootout gui/") {
		t.Errorf("launchctl got:\n%s", b)
	}
}

func TestInstallNeedsABuiltProgram(t *testing.T) {
	calls, _ := fakeLaunchd(t)
	inner := newService
	newService = func(out io.Writer) (*service.Service, error) {
		s, err := inner(out)
		s.Bin = "/tmp/go-build123/b001/exe/imessage-probe"
		return s, err
	}
	if err := run(t.Context(), []string{"install", "-dir", t.TempDir()}, nil, io.Discard); err == nil || !strings.Contains(err.Error(), "build the program first") {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(calls); err == nil {
		t.Error("launchd was asked")
	}
}

func TestUmask(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	_ = run(t.Context(), nil, nil, io.Discard)
	if now := syscall.Umask(0); now != 0o077 {
		t.Errorf("others can read the files: %o", now)
	}
}

// TestRealService looks at the names that the program has for launchd, and calls
// nothing.
func TestRealService(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macos has launchd")
	}
	t.Setenv("HOME", t.TempDir())
	s, err := service.New(service.Program{Name: name, Option: "-dir"}, name, io.Discard)
	if err != nil || !strings.HasSuffix(s.File, "/Library/LaunchAgents/com.github.cortexobscura.imessage-probe.plist") {
		t.Errorf("got %+v, %v", s, err)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"x"}, {"echo"}, {"echo", "-dir", "x", "y"}, {"pair", "-dir", "x"}, {"mark", "-dir", "x"},
		{"mark", "-dir", "x", "locked", "many"}, {"check", "x"}, {"uninstall", "x"}, {"service", "-dir", "x"}} {
		if err := run(t.Context(), args, nil, io.Discard); err == nil {
			t.Errorf("%q", args)
		}
	}
}
