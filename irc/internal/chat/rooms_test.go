package chat

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ergochat/irc-go/ircmsg"
)

const lab = "#lab"

// rooms makes a client for the channel, which takes a text that starts with the name.
func rooms(c *Client) {
	c.cfg.Channels = []string{lab}
	c.cfg.For = func(text string) bool { return strings.HasPrefix(text, "kali: ") }
}

func (u *user) inside(name string) {
	u.t.Helper()
	u.next("the bot in "+name, func(e Event) bool { return e.Back == name })
}

// quiet fails when the server gets a line with this start within a short time.
func (f *fake) quiet(t *testing.T, prefix string, n int) {
	t.Helper()
	time.Sleep(150 * time.Millisecond)
	if got := f.sent(prefix); len(got) != n {
		t.Errorf("the server got %q, and not %d of them", got, n)
	}
}

func TestNoChannelNoJoin(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	u := f.client(t)
	u.online()
	f.quiet(t, "JOIN", 0)
	is(t, u.Send(context.Background(), lab, "ref1", pieces("x")), ErrAway)
}

func TestJoinsAtEachConnection(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	u := f.client(t, rooms)
	u.online()
	u.inside(lab)
	is(t, u.Send(context.Background(), lab, "ref1", pieces("x")), nil)
	f.drop()
	u.online()
	u.inside(lab)
	if got := f.sent("JOIN"); len(got) != 2 || got[0] != "JOIN #lab" {
		t.Errorf("%q", got)
	}
}

// An always-on bot is still in its channels. It joins none of them again, and leaves
// one that the configuration does not have.
func TestStillInside(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.on = func(p *peer, m ircmsg.Message) bool {
		if m.Command == "MODE" && len(m.Params) == 1 {
			p.say(joined("#LAB", time.Now()), joined("#old", time.Now()))
		}
		return false
	}
	u := f.client(t, rooms)
	u.online()
	u.inside(lab)
	u.until("a goodbye", func() bool { return len(f.sent("PART #old")) == 1 })
	f.quiet(t, "JOIN", 0)
	// what is said in the channel that it left is nothing
	p := f.last()
	p.say(in("#old", "alice", "alice", "1", time.Now(), "kali: old-chatter"), in(lab, "alice", "alice", "2", time.Now(), "kali: here"))
	if m := u.asked("kali: here"); m.To != lab {
		t.Errorf("%+v", m)
	}
	if strings.Contains(u.log.String(), "old") {
		t.Errorf("the log names a channel of no configuration:\n%s", u.log)
	}
}

func (u *user) until(what string, ok func() bool) {
	u.t.Helper()
	for end := time.Now().Add(wait); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			u.t.Fatalf("this did not happen: %s\n%s", what, u.log)
		}
	}
}

func (u *user) asked(text string) (m struct{ Account, To, ID string }) {
	u.t.Helper()
	e := u.next("the question "+text, func(e Event) bool { return e.Asked != nil || e.Mail != nil })
	if e.Asked == nil || e.Asked.Text != text {
		u.t.Fatalf("the event is %+v, and not the question %q", e, text)
	}
	m.Account, m.To, m.ID = e.Asked.Account, e.Asked.To, e.Asked.ID
	return m
}

// A join that the server refuses is no reason to stop, and no reason to hurry.
func TestARefusedJoin(t *testing.T) {
	for code, why := range map[string]string{"474": "banned", "473": "invited", "471": "full", "475": "key", "403": "no such channel", "499": "refused it", "": "did not say"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.on = func(p *peer, m ircmsg.Message) bool {
				if m.Command != "JOIN" {
					return false
				}
				if code == "" {
					p.answer(m)
				} else {
					p.answer(m, ":irc.test "+code+" kali #lab :stranger-words")
				}
				return true
			}
			u := f.client(t, rooms, func(c *Client) { c.joinMin = time.Hour })
			u.online()
			u.until("a line in the log", func() bool { return strings.Contains(u.log.String(), "a channel was not joined") })
			if text := u.log.String(); !strings.Contains(text, why) || !strings.Contains(text, "channel=#lab") || strings.Contains(text, "stranger-words") {
				t.Errorf("the log is\n%s", text)
			}
			// direct messages go on
			f.last().say(from("alice", "alice", "1", time.Now(), "direct"))
			u.mail("direct")
			is(t, u.send("x"), nil)
			is(t, u.Send(context.Background(), lab, "ref1", pieces("x")), ErrAway)
			f.last().say(in(lab, "alice", "alice", "2", time.Now(), "kali: not inside"), from("alice", "alice", "3", time.Now(), "direct 2"))
			u.mail("direct 2")
			// and a new connection does not ask sooner
			f.drop()
			u.online()
			f.quiet(t, "JOIN", 1)
		})
	}
}

func TestARefusedJoinIsTriedAgainLater(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	var began time.Time
	f.on = func(p *peer, m ircmsg.Message) bool {
		if m.Command != "JOIN" || len(p.sent("JOIN")) > 3 {
			return false
		}
		if began.IsZero() {
			began = time.Now()
		}
		p.answer(m, ":irc.test 474 kali #lab :no")
		return true
	}
	u := f.client(t, rooms, func(c *Client) { c.joinMin, c.joinMax = 20*time.Millisecond, time.Second })
	u.online()
	u.inside(lab)
	// the waits were 20, 40 and 80 milliseconds
	if d := time.Since(began); d < 140*time.Millisecond {
		t.Errorf("4 joins in %v", d)
	}
}

func TestNoAnswerToAJoin(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.on = func(_ *peer, m ircmsg.Message) bool { return m.Command == "JOIN" }
	u := f.client(t, rooms, func(c *Client) { c.joinMin, c.patience = time.Hour, 50*time.Millisecond })
	u.online()
	u.until("a line in the log", func() bool { return strings.Contains(u.log.String(), "the server gave no answer") })
	f.last().say(from("alice", "alice", "1", time.Now(), "direct"))
	u.mail("direct")
}

// A kick is in the log, and the bot does not come back at once. A second kick soon
// after makes the wait longer.
func TestAKick(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	u := f.client(t, rooms, func(c *Client) { c.joinMin, c.joinMax = 300*time.Millisecond, time.Hour })
	u.online()
	u.inside(lab)
	p := f.last()
	// a kick of another one is nothing
	p.say(":op!u@h KICK #lab alice :bye", ":alice!u@h PART #lab", in(lab, "alice", "alice", "1", time.Now(), "kali: still here"))
	u.asked("kali: still here")
	began := time.Now()
	p.say(":op-stranger!u@h KICK #lab kali :stranger-words")
	u.until("a line in the log", func() bool { return strings.Contains(u.log.String(), "the bot was kicked out of a channel") })
	if text := u.log.String(); strings.Contains(text, "stranger") || !strings.Contains(text, "channel=#lab") {
		t.Errorf("the log is\n%s", text)
	}
	is(t, u.Send(context.Background(), lab, "ref1", pieces("x")), ErrAway)
	p.say(in(lab, "alice", "alice", "2", time.Now(), "kali: outside"), from("alice", "alice", "3", time.Now(), "direct"))
	u.mail("direct")
	f.quiet(t, "JOIN", 1)
	u.inside(lab)
	if d := time.Since(began); d < 300*time.Millisecond {
		t.Errorf("it came back after %v", d)
	}
	began = time.Now()
	p.say(":irc.test KICK #lab kali")
	u.inside(lab)
	if d := time.Since(began); d < 600*time.Millisecond {
		t.Errorf("it came back the second time after %v", d)
	}
	// it is taken out with no kick
	p.say(":kali!b@h PART #lab")
	u.until("a line in the log", func() bool { return strings.Contains(u.log.String(), "the bot was taken out of a channel") })
}

// Only what an owner writes to the bot by its name leaves the connection. Nothing
// else of a channel is in an event or in the log.
func TestWhoCountsInAChannel(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	// the server plays old messages again at the join
	before := time.Now().Add(-time.Minute)
	f.on = func(p *peer, m ircmsg.Message) bool {
		if m.Command != "JOIN" {
			return false
		}
		p.answer(m, joined(lab, time.Now()),
			":irc.test BATCH +old chathistory #lab", tag(in(lab, "alice", "alice", "r1", before, "kali: channel-chatter replayed"), "batch=old"), ":irc.test BATCH -old",
			in(lab, "alice", "alice", "r2", before, "kali: channel-chatter replayed with no batch"))
		return true
	}
	u := f.client(t, rooms)
	u.online()
	u.inside(lab)
	p, now := f.last(), time.Now().Add(time.Second)
	chatter := func(nick, account, id, text string) string { return in(lab, nick, account, id, now, text) }
	p.say(
		// not for the bot
		chatter("alice", "alice", "1", "channel-chatter of an owner"),
		chatter("alice", "alice", "2", "tell kali: channel-chatter"),
		chatter("mallory", "mallory", "3", "channel-chatter of another"),
		// for the bot, of nobody who counts
		chatter("mallory", "mallory", "4", "kali: channel-chatter"),
		chatter("alice", "mallory", "5", "kali: channel-chatter with the nick of an owner"),
		chatter("alice_", "alice", "6", "kali: channel-chatter with another nick"),
		"@msgid=7;time="+stamp(now)+" :alice!u@h PRIVMSG #lab :kali: channel-chatter with no account",
		"@account;msgid=8;time="+stamp(now)+" :alice!u@h PRIVMSG #lab :kali: channel-chatter with an empty account",
		"@account=alice;time="+stamp(now)+" :alice!u@h PRIVMSG #lab :kali: channel-chatter with no id",
		"@account=alice;msgid=9 :alice!u@h PRIVMSG #lab :kali: channel-chatter with no time",
		strings.Replace(chatter("alice", "alice", "10", "kali: channel-chatter"), "PRIVMSG", "NOTICE", 1),
		// the bot itself, by the account and by the nick
		chatter("kali", "kali", "11", "kali: channel-chatter of the bot"),
		chatter("kali", "alice", "12", "kali: channel-chatter of the bot"),
		// old ones, and old ones in a batch
		in(lab, "alice", "alice", "13", before, "kali: channel-chatter from before"),
		":irc.test BATCH +h chathistory #lab", tag(chatter("alice", "alice", "14", "kali: channel-chatter in a history"), "batch=h"), ":irc.test BATCH -h",
		// the account is on the batch. on a line in it, it counts for nothing.
		"@msgid=15;time="+stamp(now)+" :alice!u@h BATCH +q draft/multiline #lab", tag(chatter("alice", "alice", "16", "kali: channel-chatter"), "batch=q"), ":irc.test BATCH -q",
		// another channel
		in("#other", "alice", "alice", "17", now, "kali: channel-chatter"),
		"@account=Alice;msgid=18;time="+stamp(now)+" :ALICE!u@h BATCH +w draft/multiline #LAB", "@batch=w :ALICE!u@h PRIVMSG #LAB :kali: one", "@batch=w :ALICE!u@h PRIVMSG #LAB :two", ":irc.test BATCH -w",
		chatter("bob", "bob", "19", "kali: last"))
	if m := u.asked("kali: one\ntwo"); m.Account != owner || m.To != lab || m.ID != "18" {
		t.Errorf("%+v", m)
	}
	if m := u.asked("kali: last"); m.Account != "bob" || m.To != lab {
		t.Errorf("%+v", m)
	}
	// 4 to 8, the one with no id and 15 are for the bot, of nobody who counts. 17 goes the
	// way of a direct message, and is not to the bot.
	if text := u.log.String(); strings.Contains(text, "chatter") || strings.Contains(text, "mallory") || strings.Count(text, "a message is dropped") != 8 {
		t.Errorf("the log is\n%s", text)
	}
}
