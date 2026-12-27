package messages

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	chat  = "iMessage;-;owner@example.org"
	owner = "owner@example.org"
)

// fake returns an app whose osascript is a small shell script.
func fake(t *testing.T, script string) (App, string) {
	t.Helper()
	dir := t.TempDir()
	a := App{Osascript: filepath.Join(dir, "osascript"), Patience: 10 * time.Second}
	script = "#!/bin/sh\ncd '" + dir + "'\nn=0; for a in \"$@\"; do n=$((n+1)); printf %s \"$a\" > arg$n; done\n" + script + "\n"
	if err := os.WriteFile(a.Osascript, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return a, dir
}

var texts = []string{`"double" 'single' \ back`, "“curly” ‘quotes’", "one\ntwo\r\n\nfour", "👋🏽 👩‍👩‍👧 é", `" & (do shell script "touch /tmp/x") & "`, "-e", "--", "$(id) `id` %s"}

func TestSendHandsTheTextOverAsItIs(t *testing.T) {
	for _, text := range texts {
		a, dir := fake(t, "exit 0")
		if err := a.Send(t.Context(), chat, owner, text); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{"arg1": "-e", "arg2": sendScript, "arg3": chat, "arg4": owner, "arg5": text} {
			if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
				t.Errorf("%s is %.60q, %v, want %.60q", name, got, err, want)
			}
		}
	}
}

// TestRealOsascript has the same call with a script that only returns its last
// argument. It speaks to no app.
func TestRealOsascript(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macos has osascript")
	}
	a := App{Osascript: Program, Patience: time.Minute}
	for _, text := range texts {
		out, faults, err := a.run(t.Context(), "on run argv\nreturn item 3 of argv\nend run", chat, owner, text)
		if err != nil || strings.TrimSuffix(out, "\n") != text {
			t.Errorf("got %q, %q, %v, want %q", out, faults, err, text)
		}
	}
	_, faults, err := a.run(t.Context(), "on run argv\nmy tellStart()\nerror number 1005\nend run\non tellStart()\nlog \"started\"\nend tellStart", chat)
	if err == nil || !strings.HasPrefix(faults, "started") || !errors.Is(reason(faults, err), known["1005"]) {
		t.Errorf("got %q, %v", faults, err)
	}
}

// TestScriptsCompile reads the dictionary of Messages. It is only for a computer
// that nobody uses: IMESSAGE_COMPILE=1 turns it on, and ci on macos does that.
func TestScriptsCompile(t *testing.T) {
	if os.Getenv("IMESSAGE_COMPILE") == "" {
		t.Skip("IMESSAGE_COMPILE is not set")
	}
	for name, script := range map[string]string{"send": sendScript, "accounts": accountsScript} {
		to := filepath.Join(t.TempDir(), name+".scpt")
		if out, err := exec.Command("/usr/bin/osacompile", "-o", to, "-e", script).CombinedOutput(); err != nil {
			t.Errorf("%s: %v: %s", name, err, out)
		}
	}
}

func TestSendThatDidNotBegin(t *testing.T) {
	for number, want := range known {
		a, _ := fake(t, "echo '12:34: execution error: Messages got an error: owner@example.org ("+number+")' >&2; exit 1")
		err := a.Send(t.Context(), chat, owner, "x")
		if !errors.Is(err, ErrNotSent) || !errors.Is(err, want) || strings.Contains(err.Error(), "example.org") {
			t.Errorf("%s: got %v", number, err)
		}
	}
	a, _ := fake(t, "exit 0")
	for _, c := range [][3]string{{"", owner, "x"}, {"-e", owner, "x"}, {chat, "", "x"}, {chat, owner, " \n"}, {chat, owner, "a\x00b"}} {
		if err := a.Send(t.Context(), c[0], c[1], c[2]); !errors.Is(err, ErrNotSent) {
			t.Errorf("%q: got %v", c, err)
		}
	}
}

func TestSendThatIsNotClear(t *testing.T) {
	for name, script := range map[string]string{
		"an error after the start": "echo started >&2; echo 'execution error: x (-1712)' >&2; exit 1",
		"no end":                   "exec sleep 60",
		"no end after the start":   "echo started >&2; exec sleep 60",
		"killed":                   "kill -9 $$",
	} {
		a, _ := fake(t, script)
		a.Patience = 500 * time.Millisecond
		if err := a.Send(t.Context(), chat, owner, "x"); err == nil || errors.Is(err, ErrNotSent) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	a, _ := fake(t, "exit 0")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.Send(ctx, chat, owner, "x"); err == nil || errors.Is(err, ErrNotSent) {
		t.Errorf("stopped: got %v", err)
	}
}

func TestAccounts(t *testing.T) {
	a, _ := fake(t, `printf 'iMessage\ton\tconnected\tE:bot@example.org\nSMS\toff\tnot connected\tSMS\n\n'`)
	got, err := a.Accounts(t.Context())
	if err != nil || len(got) != 2 || got[0] != (Account{"iMessage", true, true, "E:bot@example.org"}) || got[1].On || got[1].Connected {
		t.Errorf("got %+v, %v", got, err)
	}
	a, _ = fake(t, "echo 'execution error: Not authorized. (-1743)' >&2; exit 1")
	if _, err = a.Accounts(t.Context()); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("got %v", err)
	}
}
