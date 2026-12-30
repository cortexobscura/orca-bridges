package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"
)

func parsed(t *testing.T, line string) *ircevent.Batch {
	t.Helper()
	m, err := ircmsg.ParseLine(line)
	if err != nil {
		t.Fatal(err)
	}
	return &ircevent.Batch{Message: m}
}

func TestMissing(t *testing.T) {
	all := map[string]string{}
	for _, name := range needed {
		all[name] = ""
	}
	if got := missing(all); len(got) != 0 {
		t.Errorf("missing: %q", got)
	}
	delete(all, "account-tag")
	delete(all, "sasl")
	if got := missing(all); !slices.Equal(got, []string{"account-tag", "sasl"}) {
		t.Errorf("missing: %q", got)
	}
	if got := missing(nil); len(got) != len(needed) {
		t.Errorf("missing: %q", got)
	}
}

func TestMails(t *testing.T) {
	const tags = "account=alice;msgid=one;time=2026-01-02T03:04:05.678Z"
	at := time.Date(2026, 1, 2, 3, 4, 5, 678e6, time.UTC)
	batch := parsed(t, "@"+tags+" :nick!u@h BATCH +1 draft/multiline bot")
	for _, line := range []string{
		"@batch=1 :nick!u@h PRIVMSG bot :first",
		"@batch=1;draft/multiline-concat :nick!u@h PRIVMSG bot : goes on",
		"@batch=1 :nick!u@h PRIVMSG bot :",
		// a line inside must not change who wrote it.
		"@batch=1;account=mallory;msgid=two :nick!u@h PRIVMSG bot :last",
	} {
		batch.Items = append(batch.Items, parsed(t, line))
	}
	history := parsed(t, ":irc.example.org BATCH +2 chathistory nick")
	history.Items = []*ircevent.Batch{parsed(t, "@"+tags+" :nick!u@h PRIVMSG bot :single"), batch, parsed(t, "@"+tags+" :nick!u@h NOTICE bot :no"), parsed(t, ":nick!u@h PRIVMSG bot :bare")}
	want := []mail{
		{"alice", "nick", "bot", "single", "one", at},
		{"alice", "nick", "bot", "first goes on\n\nlast", "one", at},
		{"", "nick", "bot", "bare", "", time.Time{}},
	}
	if got := mails(history); !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
	notice := parsed(t, "@"+tags+" :nick!u@h BATCH +1 draft/multiline bot")
	notice.Items = []*ircevent.Batch{parsed(t, "@batch=1 :nick!u@h NOTICE bot :x")}
	for _, b := range []*ircevent.Batch{nil, notice, parsed(t, "PRIVMSG bot"), parsed(t, "BATCH +1")} {
		if got := mails(b); len(got) != 0 {
			t.Errorf("got %v", got)
		}
	}
}

func TestAllowed(t *testing.T) {
	good := mail{account: "Alice", nick: "x", to: "Bot", id: "1"}
	if !allowed(good, "bot", []string{"zoe", "aLICE"}) {
		t.Error("the owner is refused")
	}
	for what, change := range map[string]func(*mail){
		"no account":        func(m *mail) { m.account, m.nick = "", "alice" },
		"another account":   func(m *mail) { m.account, m.nick = "mallory", "alice" },
		"a longer name":     func(m *mail) { m.account = "alice_" },
		"a unicode K":       func(m *mail) { m.account = "\u212Aim" }, // folds to k in unicode
		"no id":             func(m *mail) { m.id = "" },
		"to a room":         func(m *mail) { m.to = "#room" },
		"to another person": func(m *mail) { m.to = "alice" },
	} {
		m := good
		change(&m)
		if allowed(m, "bot", []string{"alice", "kim"}) {
			t.Errorf("%s passes", what)
		}
	}
	if allowed(mail{to: "bot", id: "1"}, "bot", []string{""}) {
		t.Error("an empty owner lets in a client with no login")
	}
}

func TestInbox(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	at := func(id string, after time.Duration) mail { return mail{id: id, time: start.Add(after)} }
	box := inbox{floor: start}
	for i, one := range []struct {
		m   mail
		new bool
	}{
		{at("live", time.Hour), true}, // before the history was read
		{at("old", time.Second), true},
		{at("same time", time.Second), true},
		{at("old", time.Second), false},
		{at("live", time.Hour), false},
		{at("", time.Hour), false},
		{at("before all", -time.Second), false},
	} {
		if got := box.add(one.m); got != one.new {
			t.Errorf("%d, %q: %v", i, one.m.id, got)
		}
	}
	if got := box.since(); got != "timestamp=2026-01-02T03:04:00.000Z" {
		t.Errorf("since before settle: %s", got)
	}
	box.settle()
	if got := box.since(); got != "timestamp=2026-01-02T04:03:00.000Z" {
		t.Errorf("since: %s", got)
	}
	if len(box.known) != 1 || box.add(at("live", time.Hour)) || box.add(at("old", time.Second)) || !box.add(at("late", time.Hour-time.Second)) {
		t.Errorf("after settle: %v", box.known)
	}
	box.settle()
	if got := box.since(); got != "timestamp=2026-01-02T04:03:00.000Z" {
		t.Errorf("the floor went back: %s", got)
	}
	var fresh inbox
	if fresh.settle(); !fresh.add(at("first", 0)) {
		t.Error("a new inbox refuses the first message: " + fmt.Sprint(fresh))
	}
}

func TestTagged(t *testing.T) {
	for _, one := range []struct {
		line, account string
		ok            bool
	}{
		{"@account=alice :a!b@c PRIVMSG bot :x", "alice", true},
		{"@time=x :a!b@c PRIVMSG bot :account=alice", "", true},
		{"@account= :a!b@c PRIVMSG bot :x", "", false},
		{"@account :a!b@c PRIVMSG bot :x", "", false},
		{"@account=mallory :a!b@c PRIVMSG bot :x", "alice", false},
		{":a!b@c PRIVMSG bot :account=alice", "alice", false},
	} {
		if err := tagged(one.line, one.account); (err == nil) != one.ok {
			t.Errorf("%q: %v", one.line, err)
		}
	}
}

func TestTaken(t *testing.T) {
	lines := parsed(t, "@label=1;msgid=one :a!b@c BATCH +1 draft/multiline alice")
	lines.Items = []*ircevent.Batch{parsed(t, "@batch=1 :a!b@c PRIVMSG alice :x")}
	away := parsed(t, "@label=1 :s BATCH +1 labeled-response")
	away.Items = []*ircevent.Batch{parsed(t, "@msgid=one :a!b@c PRIVMSG alice :x"), parsed(t, ":s 301 bot alice :away")}
	for _, b := range []*ircevent.Batch{parsed(t, "@label=1;msgid=one :a!b@c PRIVMSG alice :x"), lines, away} {
		if err := taken(b, nil); err != nil {
			t.Error(err)
		}
	}
	bare := parsed(t, "@label=1 :a!b@c BATCH +1 draft/multiline alice")
	bare.Items = []*ircevent.Batch{parsed(t, "@batch=1;msgid=one :a!b@c PRIVMSG alice :x")}
	for _, b := range []*ircevent.Batch{nil, bare, parsed(t, "@label=1 :a!b@c PRIVMSG alice :x"), parsed(t, "@msgid= :a!b@c PRIVMSG alice :x"), parsed(t, "@msgid=one :s 401 bot alice :No such nick")} {
		if err := taken(b, nil); err == nil {
			t.Errorf("%s is taken", flat(b))
		}
	}
}
