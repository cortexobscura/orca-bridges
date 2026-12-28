package messages

import (
	"context"
	"crypto/rand"
	"encoding/json"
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

func TestSendHandsTheValuesOverAsTheyAre(t *testing.T) {
	for _, text := range texts {
		a, dir := fake(t, "cat > stdin; env > env; exit 0")
		if err := a.Send(t.Context(), chat, owner, text); err != nil {
			t.Fatal(err)
		}
		read := func(name string) string {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		var got map[string]string
		if err := json.Unmarshal([]byte(read("stdin")), &got); err != nil || len(got) != 3 || got["chat"] != chat || got["owner"] != owner || got["text"] != text {
			t.Errorf("got %q, %v, want %q", got, err, text)
		}
		// The script is always the same one, and there is nothing next to it.
		if read("arg1") != "-e" || read("arg2") != sendScript {
			t.Error("the arguments are not the fixed script")
		}
		if _, err := os.Stat(filepath.Join(dir, "arg3")); err == nil {
			t.Error("there is an argument after the script")
		}
		if env := read("env"); strings.Contains(env, owner) || len(text) > 4 && strings.Contains(env, text) {
			t.Error("a value is in the environment")
		}
	}
}

// TestSendScriptChecksFirst finds each check of the script before the send. It is
// only a guard against a lost line. If the checks work in Messages, only a test by
// hand can tell.
func TestSendScriptChecksFirst(t *testing.T) {
	rest := sendScript
	for _, line := range []string{
		`if theValues is missing value then error number 1007`,
		`set chatID to my valueOf(theValues, "chat")`,
		`set ownerAddress to my valueOf(theValues, "owner")`,
		`set messageText to my valueOf(theValues, "text")`,
		`if application id "com.apple.MobileSMS" is not running then error number 1000`,
		`set foundChats to every chat whose id is chatID`,
		`if (count of foundChats) is not 1 then error number 1001`,
		`set theChat to item 1 of foundChats`,
		`considering case`,
		`if (id of theChat as text) is not chatID then error number 1001`,
		`end considering`,
		`set theAccount to account of theChat`,
		`if service type of theAccount is not iMessage then error number 1002`,
		`if enabled of theAccount is not true then error number 1003`,
		`if connection status of theAccount is not connected then error number 1004`,
		`set thePeople to every participant of theChat`,
		`if (count of thePeople) is not 1 then error number 1005`,
		`set theHandle to handle of item 1 of thePeople as text`,
		`if theHandle is not in {ownerAddress, "E:" & ownerAddress, "P:" & ownerAddress} then error number 1006`,
		`my tellStart()`,
		`send messageText to theChat`,
		`on valueOf(theValues, theName)`,
		`if theValue is missing value then error number 1007`,
		`if not ((theValue's isKindOfClass:(current application's NSString)) as boolean) then error number 1007`,
		`if theValue is "" then error number 1007`,
		`on tellStart()`,
		`log "started"`,
	} {
		_, after, found := strings.Cut(rest, "\t"+line+"\n")
		if !found {
			_, after, found = strings.Cut(rest, "\n"+line+"\n")
		}
		if !found {
			t.Fatalf("this line is not there, or not in its place: %s", line)
		}
		rest = after
	}
	if strings.Count(sendScript, "\t\tsend ") != 1 {
		t.Error("there is not exactly one send")
	}
}

// withoutApp is the script as it is, with other lines in the place of all that
// speaks to Messages.
func withoutApp(t *testing.T, lines string) string {
	t.Helper()
	head, rest, ok := strings.Cut(sendScript, "\t-- the app begins here.\n")
	_, handlers, ok2 := strings.Cut(rest, "\nend run\n")
	if !ok || !ok2 || strings.Contains(head+handlers, "tell application") {
		t.Fatal("the script has another form")
	}
	return head + lines + "\nend run\n" + handlers
}

func realOsascript(t *testing.T) App {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("only macos has osascript")
	}
	return App{Osascript: Program, Patience: time.Minute}
}

func input(t *testing.T, values map[string]string) []byte {
	t.Helper()
	b, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestRealOsascript has the real osascript and the real way of the values. It
// speaks to no app.
func TestRealOsascript(t *testing.T) {
	a := realOsascript(t)
	for _, text := range append(texts, strings.Repeat("“é👋🏽”\n", 20_000)) {
		for i, name := range []string{"messageText", "chatID", "ownerAddress"} {
			values := map[string]string{"chat": "c", "owner": "o", "text": "t"}
			values[[]string{"text", "chat", "owner"}[i]] = text
			out, faults, err := a.run(t.Context(), withoutApp(t, "\treturn "+name), input(t, values))
			if err != nil || strings.TrimSuffix(out, "\n") != text {
				t.Errorf("%s: got %.60q, %q, %v, want %.60q", name, out, faults, err, text)
			}
			if len(text) > 1000 {
				break
			}
		}
	}
}

// TestRealOsascriptWithNoValue ends before the line that says that it begins.
func TestRealOsascriptWithNoValue(t *testing.T) {
	a := realOsascript(t)
	script := withoutApp(t, "\tmy tellStart()")
	inputs := map[string][]byte{"nothing": nil, "no json": []byte("x"), "a list": []byte(`["a"]`)}
	for _, name := range []string{"chat", "owner", "text"} {
		values := map[string]string{"chat": "c", "owner": "o", "text": "t"}
		values[name] = ""
		inputs["empty "+name] = input(t, values)
		delete(values, name)
		inputs["no "+name] = input(t, values)
		for _, value := range []string{"null", "5", "0", "true", "{}", `{"a":"b"}`, "[]", `["a"]`} {
			rest := strings.TrimPrefix(string(input(t, values)), "{")
			inputs[name+" is "+value] = []byte(`{"` + name + `":` + value + "," + rest)
		}
	}
	for name, in := range inputs {
		_, faults, err := a.run(t.Context(), script, in)
		if e := sendError(faults, err); !errors.Is(e, ErrNotSent) {
			t.Errorf("%s: got %q, %v", name, faults, e)
		}
	}
}

// TestRealOsascriptTellsTheStart has an error, a kill and a timeout, before and
// after the line.
func TestRealOsascriptTellsTheStart(t *testing.T) {
	a := realOsascript(t)
	values := input(t, map[string]string{"chat": "c", "owner": "o", "text": "t"})
	for _, c := range []struct {
		name, lines string
		notSent     bool
	}{
		{"an error before", "\terror number 1005\n\tmy tellStart()", true},
		{"an error after", "\tmy tellStart()\n\terror number 1005", false},
		{"no end before", "\tdelay 60\n\tmy tellStart()", false},
		{"no end after", "\tmy tellStart()\n\tdelay 60", false},
	} {
		if strings.HasPrefix(c.name, "no end") {
			a.Patience = 2 * time.Second
		}
		_, faults, err := a.run(t.Context(), withoutApp(t, c.lines), values)
		if e := sendError(faults, err); e == nil || errors.Is(e, ErrNotSent) != c.notSent {
			t.Errorf("%s: got %q, %v", c.name, faults, e)
		}
		if after := strings.HasSuffix(c.name, "after"); strings.Contains(faults, "started") != after {
			t.Errorf("%s: got %q", c.name, faults)
		}
	}
}

// TestNoValueIsVisible looks at the processes while the real osascript has the
// values.
func TestNoValueIsVisible(t *testing.T) {
	a := realOsascript(t)
	mark := rand.Text() // so that no other process has it
	values := input(t, map[string]string{"chat": mark + "chat", "owner": mark + "owner", "text": mark + "text"})
	script := withoutApp(t, "\tmy tellStart()\n\tdelay 3\n\treturn chatID & ownerAddress & messageText")
	done := make(chan string, 1)
	go func() {
		out, _, _ := a.run(t.Context(), script, values)
		done <- out
	}()
	looks := 0
	for {
		select {
		case out := <-done:
			if strings.TrimSpace(out) != mark+"chat"+mark+"owner"+mark+"text" {
				t.Errorf("the script did not have the values: %q", out)
			}
			if looks < 3 {
				t.Errorf("only %d looks had the process", looks)
			}
			return
		case <-time.After(100 * time.Millisecond):
		}
		// -E adds the environment.
		b, err := exec.Command("/bin/ps", "-axww", "-E", "-o", "pid,command").Output()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "delay 3") && strings.Contains(string(b), Program) {
			looks++
		}
		if strings.Contains(string(b), mark) {
			t.Fatal("a value is in the list of processes")
		}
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
	for _, c := range [][3]string{{"", owner, "x"}, {chat, "", "x"}, {chat, owner, " \n"}, {chat, owner, "a\x00b"}} {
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
		if name != "killed" { // it must end by the kill, and not by the time
			a.Patience = 500 * time.Millisecond
		}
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
