package lab

import (
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"
)

func TestOnlyListenAt(t *testing.T) {
	const standard = `server:
    name: ergo.test

    # addresses to listen on
    listeners:
        "127.0.0.1:6667":
        ":6697":
            tls:
                cert: fullchain.pem

    # sets the permissions for Unix listen sockets. on a typical Linux system,
    unix-bind-mode: 0777
`
	got, err := onlyListenAt(standard, "127.0.0.1:1234")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "6697") || strings.Contains(got, "6667") || !strings.Contains(got, `"127.0.0.1:1234":`) ||
		!strings.Contains(got, "name: ergo.test") || !strings.Contains(got, "unix-bind-mode") {
		t.Error(got)
	}
	for _, bad := range []string{"", "server:\n    listeners:\n        \":6697\":\n", standard + standard} {
		if _, err := onlyListenAt(bad, "127.0.0.1:1234"); err == nil {
			t.Errorf("no error for %q", bad)
		}
	}
}

// TestPanicStopsTheServer has a program that would run for a minute.
func TestPanicStopsTheServer(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &Server{cmd: cmd}
	l := New(t.Context(), "", "")
	err := l.Run(func() error {
		l.Later(func() { s.Stop(syscall.SIGKILL) })
		l.Later(func() { panic("in the cleanup") })
		panic("in the proof")
	})
	if err == nil || !strings.Contains(err.Error(), "in the proof") {
		t.Error(err)
	}
	if s.cmd != nil || cmd.ProcessState == nil {
		t.Error("the server still runs")
	}
}

func parse(t *testing.T, line string) *ircevent.Batch {
	t.Helper()
	m, err := ircmsg.ParseLine(line)
	if err != nil {
		t.Fatal(err)
	}
	return &ircevent.Batch{Message: m}
}

func TestTaken(t *testing.T) {
	lines := parse(t, "@label=1;msgid=one :a!b@c BATCH +1 draft/multiline alice")
	lines.Items = []*ircevent.Batch{parse(t, "@batch=1 :a!b@c PRIVMSG alice :x")}
	away := parse(t, "@label=1 :s BATCH +1 labeled-response")
	away.Items = []*ircevent.Batch{parse(t, "@msgid=one :a!b@c PRIVMSG alice :x"), parse(t, ":s 301 bot alice :away")}
	for _, b := range []*ircevent.Batch{parse(t, "@label=1;msgid=one :a!b@c PRIVMSG alice :x"), lines, away} {
		if err := Taken(b, nil); err != nil {
			t.Error(err)
		}
	}
	bare := parse(t, "@label=1 :a!b@c BATCH +1 draft/multiline alice")
	bare.Items = []*ircevent.Batch{parse(t, "@batch=1;msgid=one :a!b@c PRIVMSG alice :x")}
	for _, b := range []*ircevent.Batch{nil, bare, parse(t, "@label=1 :a!b@c PRIVMSG alice :x"), parse(t, "@msgid= :a!b@c PRIVMSG alice :x"), parse(t, "@msgid=one :s 401 bot alice :No such nick")} {
		if err := Taken(b, nil); err == nil {
			t.Errorf("%s is taken", Flat(b))
		}
	}
}
