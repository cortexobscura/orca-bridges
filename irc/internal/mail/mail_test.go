package mail

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"

	"github.com/cortexobscura/orca-bridges/irc/internal/split"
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
	for _, name := range Needed {
		all[name] = ""
	}
	if got := Missing(all); len(got) != 0 {
		t.Errorf("missing: %q", got)
	}
	delete(all, "account-tag")
	delete(all, "sasl")
	if got := Missing(all); !slices.Equal(got, []string{"account-tag", "sasl"}) {
		t.Errorf("missing: %q", got)
	}
	if got := Missing(nil); len(got) != len(Needed) {
		t.Errorf("missing: %q", got)
	}
}

func TestMails(t *testing.T) {
	const tags = "account=alice;msgid=one;time=2026-01-02T03:04:05.678Z"
	at := time.Date(2026, 1, 2, 3, 4, 5, 678e6, time.UTC)
	batch := parsed(t, "@"+tags+";+kali-irc/ref=r1 :nick!u@h BATCH +1 draft/multiline bot")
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
	want := []Mail{
		{"alice", "nick", "bot", "single", "one", at, ""},
		{"alice", "nick", "bot", "first goes on\n\nlast", "one", at, "r1"},
		{"", "nick", "bot", "bare", "", time.Time{}, ""},
	}
	if got := All(history); !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
	notice := parsed(t, "@"+tags+" :nick!u@h BATCH +1 draft/multiline bot")
	notice.Items = []*ircevent.Batch{parsed(t, "@batch=1 :nick!u@h NOTICE bot :x")}
	for _, b := range []*ircevent.Batch{nil, notice, parsed(t, "PRIVMSG bot"), parsed(t, "BATCH +1")} {
		if got := All(b); len(got) != 0 {
			t.Errorf("got %v", got)
		}
	}
}

func TestGate(t *testing.T) {
	owners := []string{"zoe", "alice", "kim", ""}
	good := Mail{Account: "Alice", Nick: "aLICE", To: "Bot", ID: "1"}
	if owner, reason := Gate(good, "bot", owners); owner != "alice" || reason != "" {
		t.Errorf("the owner is %q, %s", owner, reason)
	}
	for what, change := range map[string]func(*Mail){
		"no account":        func(m *Mail) { m.Account = "" },
		"another account":   func(m *Mail) { m.Account = "mallory" },
		"a longer name":     func(m *Mail) { m.Account = "alice_" },
		"a unicode K":       func(m *Mail) { m.Account, m.Nick = "\u212Aim", "kim" }, // folds to k in unicode
		"no id":             func(m *Mail) { m.ID = "" },
		"to a room":         func(m *Mail) { m.To = "#room" },
		"to another person": func(m *Mail) { m.To = "alice" },
		"another nick":      func(m *Mail) { m.Nick = "phone" },
		"nobody at all":     func(m *Mail) { m.Account, m.Nick = "", "" },
	} {
		m := good
		change(&m)
		if owner, reason := Gate(m, "bot", owners); owner != "" || reason == "" {
			t.Errorf("%s passes as %q", what, owner)
		}
	}
}

func TestPlace(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	at := func(id string, after time.Duration) Mail { return Mail{ID: id, Time: start.Add(after)} }
	box := Place{Floor: start}
	for i, one := range []struct {
		m   Mail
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
		if got := box.Add(one.m); got != one.new {
			t.Errorf("%d, %q: %v", i, one.m.ID, got)
		}
	}
	if got := box.Since(); got != "timestamp=2026-01-02T03:04:00.000Z" {
		t.Errorf("since before settle: %s", got)
	}
	box.Settle(start.Add(24 * time.Hour))
	if got := box.Since(); got != "timestamp=2026-01-02T04:03:00.000Z" {
		t.Errorf("since: %s", got)
	}
	if len(box.Known) != 1 || box.Add(at("live", time.Hour)) || box.Add(at("old", time.Second)) || !box.Add(at("late", time.Hour-time.Second)) {
		t.Errorf("after settle: %v", box.Known)
	}
	box.Settle(start.Add(24 * time.Hour))
	if got := box.Since(); got != "timestamp=2026-01-02T04:03:00.000Z" {
		t.Errorf("the floor went back: %s", got)
	}
	box.Known["future"] = start.Add(1000 * time.Hour)
	if box.Settle(start.Add(2 * time.Hour)); !box.Floor.Equal(start.Add(2*time.Hour - Overlap)) {
		t.Errorf("a time from the future moves the floor to %v", box.Floor)
	}
	var fresh Place
	if fresh.Settle(start); !fresh.Add(at("first", 0)) {
		t.Error("a new inbox refuses the first message: " + fmt.Sprint(fresh))
	}
}

func TestTrim(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	ms := func(n int) time.Time { return start.Add(time.Duration(n) * time.Millisecond) }
	for _, c := range []struct{ known, handled, floor, left int }{
		{10, 99, -1000, 10}, // not too many
		{11, 99, 4, 7},      // half of it, and one millisecond
		{11, 3, 2, 9},       // no more than what was handled
		{11, 0, -1, 11},     // nothing was
	} {
		p := Place{Floor: ms(-1000), Known: map[string]time.Time{}}
		for i := range c.known {
			p.Known[fmt.Sprint(i)] = ms(i)
		}
		forgot := p.Trim(10, ms(c.handled))
		if forgot != (c.left < c.known) || len(p.Known) != c.left || !p.Floor.Equal(ms(c.floor)) {
			t.Errorf("%+v: %v, %d are left, and the floor is at %v", c, forgot, len(p.Known), p.Floor)
		}
		if p.Raise(ms(-2000)); !p.Floor.Equal(ms(c.floor)) {
			t.Errorf("the floor went back to %v", p.Floor)
		}
	}
}

func TestMessagesOf(t *testing.T) {
	got := Lines("alice", []split.Piece{{Text: "a"}, {Text: "b", Joined: true}})
	if len(got) != 2 || got[0].HasTag(concat) || !got[1].HasTag(concat) || got[1].Params[0] != "alice" || got[1].Params[1] != "b" {
		t.Errorf("got %v", got)
	}
}

func TestRoom(t *testing.T) {
	const source, target = "bot!~u@example.irc", "alice"
	n := split.Room(source, target)
	for _, one := range []struct {
		size int
		fits bool
	}{{n, true}, {n + 1, false}} {
		m := ircmsg.MakeMessage(nil, source, "PRIVMSG", target, strings.Repeat("x", one.size))
		m.ForceTrailing()
		if _, err := m.LineBytesStrict(false, 512); (err == nil) != one.fits {
			t.Errorf("%d bytes: %v", one.size, err)
		}
	}
}
