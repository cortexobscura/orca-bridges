package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"
)

const (
	otherNicks = "ACCOUNTS__NICK_RESERVATION__FORCE_NICK_EQUALS_ACCOUNT=false"
	noGuard    = "ACCOUNTS__NICK_RESERVATION__ENABLED=false"
	noLag      = "FAKELAG__ENABLED=false"
)

var onDisk = []string{"DATASTORE__SQLITE__ENABLED=true", "HISTORY__PERSISTENT__ENABLED=true"}

var proofs = []proof{
	{"identity: the tag is the account, with the standard nicks", func(ctx context.Context, l *lab) error { return tags(ctx, l) }},
	{"identity: the tag is the account, with free nicks", func(ctx context.Context, l *lab) error { return tags(ctx, l, otherNicks) }},
	{"identity: the nick of the owner, with the standard nicks", func(ctx context.Context, l *lab) error { return nicks(ctx, l, true, true, noLag) }},
	{"identity: the nick of the owner, with free nicks", func(ctx context.Context, l *lab) error { return nicks(ctx, l, true, false, noLag, otherNicks) }},
	{"identity: the nick of the owner, with no reservation", func(ctx context.Context, l *lab) error {
		return nicks(ctx, l, false, false, noLag, otherNicks, noGuard)
	}},
	{"identity: nobody can forge the tag", forge},
	{"identity: an account that is gone", unregistered},
	{"identity: an answer to a nick can reach a stranger", leak},
	{"stop: a server without account-tag", noTag},
	{"stop: no login", noLogin},
	{"stop: another certificate", otherCertificate},
	{"stop: the loop of irc-go does not", loop},
	{"missed: kept while the bot is away", away},
	{"missed: each message one time", oneTime},
	{"missed: a restart with the history in memory", inMemory},
	{"missed: a restart with sqlite", inSQLite},
	{"missed: a kill soon after the bot is always-on", soonKilled},
	{"missed: strangers push the owner out of the memory", func(ctx context.Context, l *lab) error { return flood(ctx, l, true) }},
	{"missed: strangers and sqlite", func(ctx context.Context, l *lab) error { return flood(ctx, l, false, onDisk...) }},
	{"missed: an answer to an owner who is away", ownerAway},
	{"long: the limits of a message", limitsOf},
	{"long: 4000 characters, ascii", long(4000, "ascii")},
	{"long: 12000 characters, ascii", long(12000, "ascii")},
	{"long: 4000 characters, with paragraphs", long(4000, "with paragraphs")},
	{"long: 12000 characters, with paragraphs", long(12000, "with paragraphs")},
	{"long: 4000 characters of 4 bytes, no space", long(4000, "4 bytes each")},
	{"long: 12000 characters of 4 bytes, no space", long(12000, "4 bytes each")},
	{"long: 12000 characters of 3 bytes, with spaces", long(12000, "3 bytes, a space")},
	{"long: with single lines", single},
	{"long: the ping waits behind the lines", pingWaits},
	{"dead: nobody hears of it", dead},
	{"dead: the server ends", serverEnds},
}

func expect(ok bool, format string, args ...any) error {
	if ok {
		return nil
	}
	return fmt.Errorf(format, args...)
}

// first gives the first error.
func first(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func tags(ctx context.Context, l *lab, settings ...string) error {
	s, err := l.start(ctx, settings...)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	owner, err := l.register(s, "Owner")
	if err != nil {
		return err
	}
	if err = owner.leave(ctx); err != nil {
		return err
	}
	// the name of the login has another case than the account.
	if owner, err = l.join(s, "owner", options{account: "oWNER"}); err != nil {
		return err
	}
	guest, err := l.join(s, "guest", options{})
	if err != nil {
		return err
	}
	stranger, err := l.register(s, "mallory")
	if err != nil {
		return err
	}
	if _, err = stranger.ask("NICK", "other"); err != nil {
		return err
	}
	for _, one := range []struct {
		from          *client
		text, account string
		may           bool
	}{{owner, "by the owner", "Owner", true}, {guest, "by a guest", "", false}, {stranger, "by a stranger", "mallory", false}} {
		if err = one.from.tell("bot", one.text); err != nil {
			return err
		}
		m, err := bot.wait(ctx, one.text)
		if err != nil {
			return err
		}
		l.note("%v", m)
		// no account is no tag at all, and not one with no value.
		raw, err := bot.line(ctx, ":"+one.text)
		if err != nil {
			return err
		}
		if err = tagged(raw, one.account); err != nil {
			return err
		}
		if err = expect(m.account == one.account && m.id != "" && !m.time.IsZero(), "the bot got %v", m); err != nil {
			return err
		}
		if err = expect(allowed(m, "bot", []string{"owner"}) == one.may, "the gate is wrong for %v", m); err != nil {
			return err
		}
	}
	return nil
}

// tagged checks the account tag of a line. Without an account, the tag must not be
// there, also not with an empty value.
func tagged(raw, account string) error {
	msg, err := ircmsg.ParseLine(raw)
	if err != nil {
		return err
	}
	_, got := msg.GetTag("account")
	return expect(msg.HasTag("account") == (account != "") && got == account, "on the wire: %s", raw)
}

// nicks lets strangers take the nick of the owner and others that look like it.
// guarded is for a server that keeps the nick of an account free, and fixed for one
// where a login has no other nick than its account.
func nicks(ctx context.Context, l *lab, guarded, fixed bool, settings ...string) error {
	s, err := l.start(ctx, settings...)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	guest, err := l.join(s, "guest", options{})
	if err != nil {
		return err
	}
	stranger, err := l.register(s, "mallory")
	if err != nil {
		return err
	}
	for _, online := range []bool{true, false} {
		if !online {
			if err = owner.leave(ctx); err != nil {
				return err
			}
		}
		for _, who := range []*client{guest, stranger} {
			name := map[*client]string{guest: "guest", stranger: "mallory"}[who]
			account := map[*client]string{guest: "", stranger: "mallory"}[who]
			want, why := []string{"alice_", "a1ice"}, "FAIL NICK NICKNAME_RESERVED"
			switch {
			case who == stranger && fixed:
				want, why = nil, "400 "
			case online:
				why = "433 "
			case !guarded:
				want = []string{"alice", "ALICE", "alice_", "a1ice"}
			}
			var took, refused []string
			for _, nick := range []string{"alice", "ALICE", "alice_", "a1ice", "аlice"} { // the last one has a cyrillic letter
				answer, err := who.ask("NICK", nick)
				if err != nil {
					return err
				}
				// irc-go does not see its new nick in an answer with a label.
				if !strings.HasPrefix(answer, "NICK ") {
					refused = append(refused, nick)
					if nick == "alice" {
						l.note("%s asks for the nick alice, owner online %v: %s", name, online, answer)
						if err = expect(strings.HasPrefix(answer, why), "%s is refused for another reason: %s", name, answer); err != nil {
							return err
						}
					}
					continue
				}
				took = append(took, nick)
				text := fmt.Sprintf("%s as %s, owner online %v", name, nick, online)
				if err = who.tell("bot", text); err != nil {
					return err
				}
				m, err := bot.wait(ctx, text)
				if err != nil {
					return err
				}
				if err = expect(m.nick == nick && m.account == account && !allowed(m, "bot", []string{"alice"}), "the bot got %v", m); err != nil {
					return err
				}
				if nick == "alice" {
					l.note("%v", m)
				}
			}
			l.note("%s, owner online %v: took %q, refused %q", name, online, took, refused)
			if err = expect(slices.Equal(took, want), "%s took %q and not %q", name, took, want); err != nil {
				return err
			}
			if len(took) == 0 {
				continue
			}
			answer, err := who.ask("NICK", name)
			if err = first(err, expect(strings.HasPrefix(answer, "NICK "), "%s does not get its nick back: %s", name, answer)); err != nil {
				return err
			}
		}
	}
	// an account that looks like the one of the owner.
	twin, err := l.register(s, "a1ice")
	if err != nil {
		return err
	}
	if err = twin.tell("bot", "by the twin"); err != nil {
		return err
	}
	m, err := bot.wait(ctx, "by the twin")
	l.note("%v", m)
	return first(err, expect(m.account == "a1ice" && !allowed(m, "bot", []string{"alice"}), "the bot got %v", m))
}

func forge(ctx context.Context, l *lab) error {
	s, err := l.start(ctx, append([]string{otherNicks, noLag}, onDisk...)...)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	guest, err := l.join(s, "guest", options{})
	if err != nil {
		return err
	}
	stranger, err := l.register(s, "mallory")
	if err != nil {
		return err
	}
	if err = owner.tell("bot", "right"); err != nil {
		return err
	}
	right, err := bot.wait(ctx, "right")
	if err != nil {
		return err
	}
	for _, who := range []*client{guest, stranger} {
		for _, line := range []string{
			"@account=alice PRIVMSG bot :forged tag",
			"@+account=alice PRIVMSG bot :forged client tag",
			"@account=alice;msgid=" + right.id + ";time=2020-01-01T00:00:00.000Z PRIVMSG bot :forged id and time",
			":alice!~u@example.org PRIVMSG bot :forged source",
			"@account=alice :alice!~u@example.org PRIVMSG bot :forged tag and source",
			"@account=alice;+account=alice BATCH +1 draft/multiline bot",
			"@batch=1;account=alice;msgid=x PRIVMSG bot :forged batch",
			"@batch=1;account=alice :alice!~u@example.org PRIVMSG bot :and more",
			"BATCH -1",
		} {
			if err = who.SendRaw(line); err != nil {
				return err
			}
		}
		text := "end of " + who.CurrentNick()
		if err = who.tell("bot", text); err != nil {
			return err
		}
		if _, err = bot.wait(ctx, text); err != nil {
			return err
		}
		old, err := bot.history("LATEST", who.CurrentNick(), "*", "100")
		if err != nil {
			return err
		}
		want := map[*client]string{guest: "", stranger: "mallory"}[who]
		live := slices.DeleteFunc(bot.inbox(), func(m mail) bool { return m.nick != who.CurrentNick() })
		l.note("%s: %d messages live, %d in the history", who.CurrentNick(), len(live), len(old))
		if err = expect(len(live) == 7 && len(live) == len(old), "%d live, %d old", len(live), len(old)); err != nil {
			return err
		}
		for _, m := range append(live, old...) {
			if err = expect(m.account == want && m.id != "" && m.id != "x" && m.id != right.id && time.Since(m.time).Abs() < time.Hour, "the bot got %v at %v", m, m.time); err != nil {
				return err
			}
		}
	}
	// a return inside of a line ends the connection.
	if err = guest.SendRaw("PRIVMSG bot :forged line\r@account=alice :alice!~u@example.org PRIVMSG bot :after a return"); err != nil {
		return err
	}
	for guest.Connected() {
		if err = pause(ctx, 10*time.Millisecond); err != nil {
			return err
		}
	}
	if err = owner.tell("bot", "right again"); err != nil {
		return err
	}
	if _, err = bot.wait(ctx, "right again"); err != nil {
		return err
	}
	raw, err := bot.line(ctx, "forged client tag")
	if err != nil {
		return err
	}
	msg, err := ircmsg.ParseLine(raw)
	_, plus := msg.GetTag("+account")
	l.note("a tag with a plus arrives as the client sent it: +account=%s, account there %v", plus, msg.HasTag("account"))
	if err = first(err, expect(plus == "alice" && !msg.HasTag("account"), "on the wire: %s", raw)); err != nil {
		return err
	}
	for _, m := range bot.inbox() {
		if strings.Contains(m.text, "forged line") || strings.Contains(m.text, "after a return") {
			return fmt.Errorf("the bot got %v", m)
		}
		if (m.nick == "alice" || m.account == "alice") && !strings.HasPrefix(m.text, "right") {
			return fmt.Errorf("the bot got %v", m)
		}
	}
	return err
}

func unregistered(ctx context.Context, l *lab) error {
	s, err := l.start(ctx)
	if err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	answer, err := owner.ask("NS", "UNREGISTER", "alice")
	if err != nil {
		return err
	}
	_, code, found := strings.Cut(answer, "UNREGISTER alice ")
	if !found {
		return errors.New("no code: " + answer)
	}
	words := strings.Fields(strings.ReplaceAll(code, "\x02", " "))
	if len(words) == 0 {
		return errors.New("no code: " + answer)
	}
	// the server ends the connection too.
	if err = owner.Send("NS", "UNREGISTER", "alice", words[0]); err != nil {
		return err
	}
	for owner.Connected() {
		if err = pause(ctx, 10*time.Millisecond); err != nil {
			return err
		}
	}
	err = l.client(s, "alice", options{account: "alice"}).Connect()
	l.note("the owner logs in again: %v", err)
	if err = expect(err != nil && strings.Contains(err.Error(), "904: ") && strings.Contains(err.Error(), "does not exist"), "the account is not gone: %v", err); err != nil {
		return err
	}
	guest, err := l.join(s, "guest", options{})
	if err != nil {
		return err
	}
	nick, err := guest.ask("NICK", "alice")
	if err != nil {
		return err
	}
	l.note("a guest asks for the nick: %s", nick)
	return expect(strings.HasPrefix(nick, "FAIL NICK NICKNAME_RESERVED"), "the server says %s", nick)
}

func leak(ctx context.Context, l *lab) error {
	s, err := l.start(ctx, otherNicks)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	if _, err = owner.ask("NICK", "phone"); err != nil {
		return err
	}
	if err = owner.tell("bot", "a question"); err != nil {
		return err
	}
	question, err := bot.wait(ctx, "a question")
	if err != nil {
		return err
	}
	if err = expect(question.nick == "phone" && question.account == "alice", "the bot got %v", question); err != nil {
		return err
	}
	if err = owner.leave(ctx); err != nil {
		return err
	}
	guest, err := l.join(s, "phone", options{})
	if err != nil {
		return err
	}
	if err = bot.tell(question.nick, "the secret answer"); err != nil {
		return err
	}
	m, err := guest.wait(ctx, "the secret answer")
	l.note("the owner asked as %q and left. a guest took the nick and got: %v", question.nick, m)
	if err != nil {
		return err
	}
	answer, err := bot.say(question.account, "to the account")
	l.note("a message to the name of the account: %s", answer)
	return first(err, expect(strings.HasPrefix(answer, "401"), "the server says %s", answer))
}

func noTag(ctx context.Context, l *lab) error {
	s, err := l.start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	if err = expect(len(missing(withLogin(bot))) == 0, "ergo does not have %q", missing(bot.AcknowledgedCaps())); err != nil {
		return err
	}
	if err = bot.leave(ctx); err != nil {
		return err
	}
	bot = l.client(s, "bot", options{account: "bot", filter: true})
	err = bot.Connect()
	l.note("Connect says: %v. missing: %q", err, missing(bot.AcknowledgedCaps()))
	if err = first(err, expect(slices.Equal(missing(bot.AcknowledgedCaps()), []string{"account-tag"}), "missing: %q", missing(bot.AcknowledgedCaps()))); err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	if err = owner.tell("bot", "by the owner"); err != nil {
		return err
	}
	m, err := bot.wait(ctx, "by the owner")
	l.note("without it, the bot gets %v", m)
	return first(err, expect(m.account == "" && !allowed(m, "bot", []string{"alice"}), "the bot got %v", m))
}

// withLogin adds sasl for a client that made its account in this connection.
func withLogin(c *client) map[string]string {
	all := map[string]string{"sasl": ""}
	for name, value := range c.AcknowledgedCaps() {
		all[name] = value
	}
	return all
}

func noLogin(ctx context.Context, l *lab) error {
	s, err := l.start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	if err = bot.leave(ctx); err != nil {
		return err
	}
	// the same client with the right password does connect.
	if _, err = l.join(s, "bot", options{account: "bot"}); err != nil {
		return err
	}
	without, err := l.start(ctx, "ACCOUNTS__AUTHENTICATION_ENABLED=false")
	if err != nil {
		return err
	}
	for _, one := range []struct {
		what string
		s    *server
		o    options
		want string
	}{
		{"a wrong password", s, options{account: "bot", password: "wrong"}, "904: "},
		{"no such account", s, options{account: "nobody"}, "904: "},
		{"a server without sasl", without, options{account: "bot"}, ircevent.SASLFailed.Error()},
	} {
		c := l.client(one.s, "bot", one.o)
		err := c.Connect()
		l.note("%s: %v", one.what, err)
		if err = expect(err != nil && strings.HasPrefix(err.Error(), one.want) && !c.Connected(), "%s: %v", one.what, err); err != nil {
			return err
		}
	}
	return nil
}

func otherCertificate(ctx context.Context, l *lab) error {
	s, err := l.start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	if err = bot.leave(ctx); err != nil {
		return err
	}
	// with the right certificate, this login works. so only the pin can refuse it.
	if bot, err = l.join(s, "bot", options{account: "bot"}); err != nil {
		return err
	}
	if err = bot.leave(ctx); err != nil {
		return err
	}
	other, err := l.start(ctx)
	if err != nil {
		return err
	}
	s.pin = other.pin
	c := l.client(s, "bot", options{account: "bot"})
	err = c.Connect()
	l.note("%v", err)
	_, unknown := errors.AsType[x509.UnknownAuthorityError](err)
	c.lock.Lock()
	defer c.lock.Unlock()
	return expect(unknown && !c.Connected() && len(c.lines) == 0, "the certificate is not what stops the client: %v", err)
}

func loop(ctx context.Context, l *lab) error {
	s, err := l.start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	if err = bot.leave(ctx); err != nil {
		return err
	}
	if bot, err = l.join(s, "bot", options{account: "bot"}); err != nil {
		return err
	}
	ended := make(chan bool)
	go func() { bot.Loop(); close(ended) }()
	bot.SASLPassword = "wrong"
	bot.Reconnect()
	select {
	case <-ended:
		return errors.New("the loop ends")
	case <-time.After(3 * time.Second):
	case <-ctx.Done():
		return ctx.Err()
	}
	bot.lock.Lock()
	tries := len(slices.DeleteFunc(slices.Clone(bot.lines), func(s string) bool { return !strings.Contains(s, " 904 ") }))
	bot.lock.Unlock()
	l.note("after a wrong password, Loop tried %d times in 3 seconds and did not return", tries)
	bot.Quit()
	return expect(tries > 1, "%d tries", tries)
}

func away(ctx context.Context, l *lab) error {
	s, err := l.start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.register(s, "bot")
	if err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	guest, err := l.join(s, "guest", options{})
	if err != nil {
		return err
	}
	if err = bot.leave(ctx); err != nil {
		return err
	}
	answer, err := owner.say("bot", "too early")
	l.note("the bot is away and not always-on: %s", answer)
	if err = first(err, expect(strings.HasPrefix(answer, "401"), "the server says %s", answer)); err != nil {
		return err
	}
	if bot, err = l.join(s, "bot", options{account: "bot"}); err != nil {
		return err
	}
	if err = bot.alwaysOn(); err != nil {
		return err
	}
	if err = owner.tell("bot", "live"); err != nil {
		return err
	}
	live, err := bot.wait(ctx, "live")
	if err != nil {
		return err
	}
	if err = bot.leave(ctx); err != nil {
		return err
	}
	if err = owner.tell("bot", "missed"); err != nil {
		return err
	}
	if err = owner.tellLines("bot", []piece{{"missed line one", false}, {"line two", false}, {" goes on", true}}); err != nil {
		return err
	}
	if err = guest.tell("bot", "missed, by a guest"); err != nil {
		return err
	}
	if bot, err = l.join(s, "bot", options{account: "bot"}); err != nil {
		return err
	}
	old, err := bot.history("LATEST", "alice", "*", "100")
	if err != nil {
		return err
	}
	for _, m := range old {
		l.note("history: %v at %s", m, m.time.Format(timeForm))
		if err = expect(allowed(m, "bot", []string{"alice"}) && !m.time.IsZero(), "the history has %v", m); err != nil {
			return err
		}
	}
	if err = expect(len(old) == 3 && old[0] == live && old[1].text == "missed" && old[2].text == "missed line one\nline two goes on", "the history is %v", old); err != nil {
		return err
	}
	// a line inside of the batch says nothing of its account.
	raw, err := bot.line(ctx, ":line two")
	if err = first(err, expect(!strings.Contains(raw, "account=") && !strings.Contains(raw, "msgid="), "a line of the batch: %s", raw)); err != nil {
		return err
	}
	l.note("the second line of the batch on the wire: %s", raw)
	if old, err = bot.history("LATEST", "guest", "*", "100"); err != nil {
		return err
	}
	if err = expect(len(old) == 1 && old[0].account == "", "the history is %v", old); err != nil {
		return err
	}
	who, err := bot.ask("CHATHISTORY", "TARGETS", "timestamp=2020-01-01T00:00:00.000Z", "timestamp=2100-01-01T00:00:00.000Z", "100")
	l.note("who wrote: %q", who)
	if err = first(err, expect(strings.Contains(who, "TARGETS alice ") && strings.Contains(who, "TARGETS guest "), "TARGETS says %q", who)); err != nil {
		return err
	}
	// nothing comes by itself.
	return first(err, expect(len(bot.inbox()) == 0, "without a question came %v", bot.inbox()))
}

func oneTime(ctx context.Context, l *lab) error {
	s, err := l.start(ctx, noLag)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	// one command with the bot two times makes two messages, mostly in one millisecond.
	var pair []mail
	for i := 0; ; i++ {
		text := fmt.Sprintf("pair %d.", i)
		if err = owner.tell("bot,bot", text); err != nil {
			return err
		}
		if err = bot.until(ctx, text, func() bool { return len(bot.box) == 2*i+2 }); err != nil {
			return err
		}
		pair = bot.inbox()[2*i:]
		if pair[0].time.Equal(pair[1].time) {
			break
		}
	}
	at := "timestamp=" + pair[0].time.Format(timeForm)
	after, err := bot.history("AFTER", "alice", at, "100")
	if err != nil {
		return err
	}
	l.note("two messages have the time %s. AFTER this time gives %d of them", at, len(after))
	if err = expect(len(after) == 0, "the history is %v", after); err != nil {
		return err
	}
	// they are there: one millisecond earlier gives both.
	after, err = bot.history("AFTER", "alice", "timestamp="+pair[0].time.Add(-time.Millisecond).Format(timeForm), "100")
	if err = first(err, expect(len(after) >= 2 && slices.Equal(after[len(after)-2:], pair), "the history is %v and not %v", after, pair)); err != nil {
		return err
	}

	// the owner writes all the time. the bot comes and goes, and reads in pages.
	box, count, done := &inbox{}, map[string]int{}, make(chan error, 1)
	take := func(all []mail) {
		for _, m := range all {
			if strings.HasPrefix(m.text, "number ") && box.add(m) {
				count[m.text]++
			}
		}
	}
	const number = 200
	go func() {
		done <- safely(func() error {
			for i := range number {
				if err := owner.tell("bot", fmt.Sprintf("number %d", i)); err != nil {
					return err
				}
				time.Sleep(5 * time.Millisecond)
			}
			return nil
		})
	}()
	twice, turns := 0, 0
	for turn, last := 0, false; !last; turn++ {
		select {
		case err = <-done:
			if err != nil {
				return err
			}
			last = true
		default:
		}
		if err = bot.leave(ctx); err != nil {
			return err
		}
		if bot, err = l.join(s, "bot", options{account: "bot"}); err != nil {
			return err
		}
		if err = pause(ctx, 50*time.Millisecond); err != nil {
			return err
		}
		take(bot.inbox()) // live messages, before the older ones
		for from := box.since(); ; {
			page, err := bot.history("AFTER", "alice", from, "10")
			if err != nil {
				return err
			}
			before := len(box.known)
			take(page)
			twice += len(page) - (len(box.known) - before)
			if len(page) < 10 {
				break
			}
			from = "msgid=" + page[len(page)-1].id
		}
		live := bot.inbox()
		take(live)
		box.settle()
		turns++
		l.notes = append(l.notes[:1], fmt.Sprintf("%d messages, %d connections of the bot, %d messages seen again and dropped", number, turn+1, twice))
	}
	if err = expect(turns >= 5, "the bot came back only %d times", turns); err != nil {
		return err
	}
	for i := range number {
		if n := count[fmt.Sprintf("number %d", i)]; n != 1 {
			return fmt.Errorf("message %d was handled %d times", i, n)
		}
	}
	return nil
}

// restart sends a message before and after a restart, while the bot is away.
func restart(ctx context.Context, l *lab, how syscall.Signal, settings ...string) (bot *client, live mail, err error) {
	s, err := l.start(ctx, settings...)
	if err != nil {
		return nil, mail{}, err
	}
	if bot, err = l.bot(s); err != nil {
		return nil, mail{}, err
	}
	if how == syscall.SIGKILL {
		// until ergo has saved when the bot was last here, a kill makes it forget that
		// the bot is always-on. a normal stop saves it.
		if err = s.restart(ctx, syscall.SIGTERM); err != nil {
			return nil, mail{}, err
		}
		if bot, err = l.join(s, "bot", options{account: "bot"}); err != nil {
			return nil, mail{}, err
		}
	}
	created, err := bot.line(ctx, " 003 ")
	if err != nil {
		return nil, mail{}, err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return nil, mail{}, err
	}
	if err = owner.tell("bot", "read"); err != nil {
		return nil, mail{}, err
	}
	if live, err = bot.wait(ctx, "read"); err != nil {
		return nil, mail{}, err
	}
	if err = bot.leave(ctx); err != nil {
		return nil, mail{}, err
	}
	if err = owner.tell("bot", "before the restart"); err != nil {
		return nil, mail{}, err
	}
	if err = pause(ctx, time.Second); err != nil { // the time in 003 has only seconds
		return nil, mail{}, err
	}
	if err = s.restart(ctx, how); err != nil {
		return nil, mail{}, err
	}
	if owner, err = l.join(s, "alice", options{account: "alice"}); err != nil {
		return nil, mail{}, err
	}
	answer, err := owner.say("bot", "after the restart")
	if err = first(err, expect(strings.HasPrefix(answer, "PRIVMSG"), "the server says %s", answer)); err != nil {
		return nil, mail{}, err
	}
	if bot, err = l.join(s, "bot", options{account: "bot"}); err != nil {
		return nil, mail{}, err
	}
	again, err := bot.line(ctx, " 003 ")
	if err != nil {
		return nil, mail{}, err
	}
	before, err := startOf(created)
	if err != nil {
		return nil, mail{}, err
	}
	after, err := startOf(again)
	l.note("%v: ergo started at %q, then at %q", how, before, after)
	return bot, live, first(err, expect(before != after, "the time of the start did not change"))
}

// startOf reads the time when the server started, from the line 003.
func startOf(line string) (string, error) {
	_, when, found := strings.Cut(line, " :This server was created ")
	if !found || !strings.Contains(line, " 003 ") || when == "" {
		return "", fmt.Errorf("no time of the start in %q", line)
	}
	return when, nil
}

func textsAfter(bot *client, from string) ([]string, error) {
	all, err := bot.history("AFTER", "alice", from, "100")
	texts := []string{}
	for _, m := range all {
		if m.account != "alice" || m.id == "" || m.time.IsZero() {
			return nil, fmt.Errorf("the history has %v", m)
		}
		texts = append(texts, m.text)
	}
	return texts, err
}

func inMemory(ctx context.Context, l *lab) error {
	bot, live, err := restart(ctx, l, syscall.SIGTERM)
	if err != nil {
		return err
	}
	// from before the first message, so that each one that is left shows.
	byTime, err := textsAfter(bot, "timestamp="+live.time.Add(-time.Minute).Format(timeForm))
	if err != nil {
		return err
	}
	byID, err := textsAfter(bot, "msgid="+live.id)
	l.note("from one minute before the last read message: %q", byTime)
	l.note("after its id: %q, and no error", byID)
	return first(err, expect(slices.Equal(byTime, []string{"after the restart"}) && len(byID) == 0, "%q and %q", byTime, byID))
}

func inSQLite(ctx context.Context, l *lab) error {
	for _, how := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		bot, live, err := restart(ctx, l, how, onDisk...)
		if err != nil {
			return err
		}
		for _, from := range []string{"timestamp=" + live.time.Format(timeForm), "msgid=" + live.id} {
			texts, err := textsAfter(bot, from)
			if err = first(err, expect(slices.Equal(texts, []string{"before the restart", "after the restart"}), "%v, after %s: %q", how, from, texts)); err != nil {
				return err
			}
		}
		l.note("%v: both messages are there, with account, id and time", how)
	}
	return nil
}

func soonKilled(ctx context.Context, l *lab) error {
	s, err := l.start(ctx, onDisk...)
	if err != nil {
		return err
	}
	if _, err = l.bot(s); err != nil {
		return err
	}
	if err = s.restart(ctx, syscall.SIGKILL); err != nil {
		return err
	}
	guest, err := l.join(s, "guest", options{})
	if err != nil {
		return err
	}
	answer, err := guest.say("bot", "hello")
	l.note("a message to the bot before it is back: %s", answer)
	if err = first(err, expect(strings.HasPrefix(answer, "401"), "the server says %s", answer)); err != nil {
		return err
	}
	if _, err = l.join(s, "bot", options{account: "bot"}); err != nil {
		return err
	}
	answer, err = guest.say("bot", "hello")
	return first(err, expect(strings.HasPrefix(answer, "PRIVMSG"), "the server says %s", answer))
}

// flood lets guests write more than ergo keeps for the bot in memory.
func flood(ctx context.Context, l *lab, lost bool, settings ...string) error {
	s, err := l.start(ctx, append([]string{noLag}, settings...)...)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	guest, err := l.join(s, "guest", options{})
	if err != nil {
		return err
	}
	if err = bot.leave(ctx); err != nil {
		return err
	}
	if err = owner.tell("bot", "important"); err != nil {
		return err
	}
	// 255 and the one of the owner fit. the next one is too many.
	for _, more := range []int{255, 1} {
		for i := range more {
			if err = guest.tell("bot", fmt.Sprint(i)); err != nil {
				return err
			}
		}
		if bot, err = l.join(s, "bot", options{account: "bot"}); err != nil {
			return err
		}
		old, err := bot.history("LATEST", "alice", "*", "100")
		if err != nil {
			return err
		}
		l.note("after %d more messages of a guest, the history with the owner has %d message(s)", more, len(old))
		gone := lost && more == 1
		if err = expect(gone && len(old) == 0 || !gone && len(old) == 1 && old[0].text == "important", "the history is %v", old); err != nil {
			return err
		}
		if err = bot.leave(ctx); err != nil {
			return err
		}
	}
	if !lost {
		return nil
	}
	if bot, err = l.join(s, "bot", options{account: "bot"}); err != nil {
		return err
	}
	// a bot with the mode R gets nothing from a client with no login, also when it is away.
	if _, err = bot.ask("MODE", "bot", "+R"); err != nil {
		return err
	}
	if err = bot.leave(ctx); err != nil {
		return err
	}
	answer, err := guest.say("bot", "again")
	l.note("a guest writes to a bot with mode +R: %s", answer)
	if err = first(err, expect(strings.HasPrefix(answer, "477"), "the server says %s", answer)); err != nil {
		return err
	}
	// an account still can write, so the bot is there.
	if err = owner.tell("bot", "with a login"); err != nil {
		return err
	}
	if err = s.restart(ctx, syscall.SIGTERM); err != nil {
		return err
	}
	if guest, err = l.join(s, "guest", options{}); err != nil {
		return err
	}
	answer, err = guest.say("bot", "again")
	l.note("the same after a restart: %s", answer)
	return first(err, expect(strings.HasPrefix(answer, "477"), "the server says %s", answer))
}

func ownerAway(ctx context.Context, l *lab) error {
	s, err := l.start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	if err = owner.leave(ctx); err != nil {
		return err
	}
	answer, err := bot.say("alice", "an answer")
	l.note("the owner is away and not always-on: %s", answer)
	if err = first(err, expect(strings.HasPrefix(answer, "401"), "the server says %s", answer)); err != nil {
		return err
	}
	if owner, err = l.join(s, "alice", options{account: "alice"}); err != nil {
		return err
	}
	if err = first(owner.alwaysOn(), owner.leave(ctx)); err != nil {
		return err
	}
	taking, err := bot.answer("PRIVMSG", "alice", "an answer")
	l.note("the owner is away and always-on: %s", flat(taking))
	if err = taken(taking, err); err != nil {
		return err
	}
	if owner, err = l.join(s, "alice", options{account: "alice"}); err != nil {
		return err
	}
	old, err := owner.history("LATEST", "bot", "*", "10")
	if err = first(err, expect(len(old) == 1 && old[0].text == "an answer", "the history is %v", old)); err != nil {
		return err
	}
	// the bot finds its own message too, and it is no order.
	own, err := bot.history("LATEST", "alice", "*", "10")
	l.note("the bot finds %v", own)
	return first(err, expect(len(own) == 1 && own[0].id == old[0].id && own[0].account == "bot" && !allowed(own[0], "bot", []string{"alice", "bot"}), "the history is %v", own))
}

func limitsOf(ctx context.Context, l *lab) error {
	s, err := l.start(ctx, noLag)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	l.note("the server offers %s=%s", multiline, bot.AcknowledgedCaps()[multiline])
	if err = expect(bot.AcknowledgedCaps()[multiline] == "max-bytes=4096,max-lines=100", "other limits"); err != nil {
		return err
	}
	if err = bot.tell("alice", "first"); err != nil {
		return err
	}
	raw, err := owner.line(ctx, ":first")
	if err != nil {
		return err
	}
	_, source, _ := strings.Cut(raw, " :")
	source, _, _ = strings.Cut(source, " ")
	most := room(source, "alice")
	l.note("a line has room for %d bytes, MaxMessageLength says %d", most, bot.MaxMessageLength("alice"))
	if err = expect(bot.MaxMessageLength("alice") == most, "the two are not the same"); err != nil {
		return err
	}
	many := func(n, size int) (all []piece) {
		for range n {
			all = append(all, piece{strings.Repeat("x", size), false})
		}
		return all
	}
	for _, one := range []struct {
		what, text, want string
	}{
		{"one line of the most bytes", strings.Repeat("x", most), "PRIVMSG"},
		{"one line with one byte more", strings.Repeat("x", most+1), "417"},
	} {
		answer, err := bot.say("alice", one.text)
		l.note("%s: %.70s", one.what, answer)
		if err = first(err, expect(strings.HasPrefix(answer, one.want), "%s: %s", one.what, answer)); err != nil {
			return err
		}
	}
	if err = bot.tell("alice", "after the lines"); err != nil {
		return err
	}
	if _, err = owner.wait(ctx, "after the lines"); err != nil {
		return err
	}
	got := owner.inbox()
	if err = expect(len(got) == 3 && got[1].text == strings.Repeat("x", most), "the owner has %d messages", len(got)); err != nil {
		return err
	}
	for _, one := range []struct {
		what   string
		pieces []piece
		fail   string
	}{
		// 10 lines of 400 bytes, each with its newline, and one more line.
		{"4096 bytes", append(many(10, 400), piece{strings.Repeat("x", 4096-10*401), false}), ""},
		{"4097 bytes", append(many(10, 400), piece{strings.Repeat("x", 4097-10*401), false}), "MULTILINE_MAX_BYTES"},
		{"100 lines", many(100, 1), ""},
		{"101 lines", many(101, 1), "MULTILINE_MAX_LINES"},
	} {
		var whole []string
		for _, p := range one.pieces {
			whole = append(whole, p.text)
		}
		if one.fail == "" {
			if err := bot.tellLines("alice", one.pieces); err != nil {
				return fmt.Errorf("%s: %w", one.what, err)
			}
			m, err := owner.wait(ctx, strings.Join(whole, "\n"))
			if err != nil {
				return fmt.Errorf("%s: %w", one.what, err)
			}
			if err = expect(m.text == strings.Join(whole, "\n"), "%s: %d bytes arrive", one.what, len(m.text)); err != nil {
				return err
			}
			l.note("%s: arrives as one message of %d bytes", one.what, len(m.text))
			continue
		}
		before := len(owner.inbox())
		if err = bot.SendBatch(messagesOf("alice", one.pieces), map[string]string{"label": "zz"}, multiline, "alice"); err != nil {
			return err
		}
		line, err := bot.line(ctx, one.fail)
		if err != nil {
			return err
		}
		l.note("%s: %s", one.what, line)
		end := "after " + one.what
		if err = bot.tell("alice", end); err != nil {
			return err
		}
		if _, err = owner.wait(ctx, end); err != nil {
			return err
		}
		if err = expect(len(owner.inbox()) == before+1, "%s: the owner got a part of it", one.what); err != nil {
			return err
		}
		bot.lock.Lock()
		labeled := slices.ContainsFunc(bot.lines, func(s string) bool { return strings.Contains(s, "label=zz") })
		bot.lock.Unlock()
		if err = expect(!labeled, "%s: a line has the label", one.what); err != nil {
			return err
		}
		l.note("%s: nothing arrives, and no line has the label", one.what)
	}
	// a client with no multiline, but with account-tag.
	plain, err := l.join(s, "plain", options{caps: []string{"message-tags", "account-tag"}})
	if err != nil {
		return err
	}
	if err = bot.tellLines("plain", []piece{{"one", false}, {"", false}, {"two", false}, {" and more", true}}); err != nil {
		return err
	}
	if _, err = plain.wait(ctx, " and more"); err != nil {
		return err
	}
	all := plain.inbox()
	l.note("without multiline, but with account-tag: %v", all)
	return expect(len(all) == 3 && all[0].id != "" && all[1].id == "" && all[2].id == "" &&
		!slices.ContainsFunc(all, func(m mail) bool { return m.account != "bot" }), "the client got %v", all)
}

// answers are texts as a bot writes them.
func answers(n int) map[string]string {
	fill := func(s string) string {
		all := []rune(strings.Repeat(s, n/len([]rune(s))+1))
		return string(all[:n-1]) + "."
	}
	return map[string]string{
		"ascii":            fill("Some words of an answer, and more of them. "),
		"with paragraphs":  fill("A line of text that is not long.\n\nAnother one:\n- a point\n- one more\n"),
		"4 bytes each":     fill("🙂"),
		"3 bytes, a space": fill("漢字 "),
	}
}

// long sends one text to a client with multiline and to one without.
func long(n int, what string) func(context.Context, *lab) error {
	return func(ctx context.Context, l *lab) error {
		s, err := l.start(ctx)
		if err != nil {
			return err
		}
		if _, err = l.bot(s); err != nil {
			return err
		}
		owner, err := l.register(s, "alice")
		if err != nil {
			return err
		}
		plain, err := l.join(s, "plain", options{caps: []string{"message-tags"}})
		if err != nil {
			return err
		}
		// two sessions of the bot at once: the speed limit is for each of them.
		notes, errs := make([]string, 2), make([]error, 2)
		var group sync.WaitGroup
		for i, to := range []*client{owner, plain} {
			group.Go(func() {
				errs[i] = safely(func() (err error) {
					notes[i], err = longTo(ctx, l, s, to, to == owner, answers(n)[what])
					return err
				})
			})
		}
		group.Wait()
		l.notes = notes
		return first(errs...)
	}
}

func longTo(ctx context.Context, l *lab, s *server, to *client, whole bool, text string) (note string, err error) {
	// the speed limit of ergo is for each connection, so this one has a fresh one.
	bot, err := l.join(s, "bot", options{account: "bot"})
	if err != nil {
		return "", err
	}
	if err = bot.tell(to.CurrentNick(), "start"); err != nil {
		return "", err
	}
	if _, err = to.wait(ctx, "start"); err != nil {
		return "", err
	}
	parts := split(text, limits{bot.MaxMessageLength(to.CurrentNick()), 4096, 100})
	from, lines, ids, start := len(to.inbox()), 0, 0, time.Now()
	arrive := len(parts)
	if !whole {
		arrive = 0
	}
	for _, part := range parts {
		lines += len(part.pieces)
		if err := bot.tellLines(to.CurrentNick(), part.pieces); err != nil {
			return "", err
		}
		if !whole {
			for _, p := range part.pieces {
				if p.text != "" { // ergo leaves the empty lines out
					arrive++
				}
			}
		}
	}
	accepted := time.Since(start)
	if err = bot.tell(to.CurrentNick(), "end"); err != nil {
		return "", err
	}
	if _, err = to.wait(ctx, "end"); err != nil {
		return "", err
	}
	got := to.inbox()[from:]
	got = got[:len(got)-1]
	if err = expect(len(got) == arrive, "%d messages arrive, and not %d", len(got), arrive); err != nil {
		return "", err
	}
	account, label := "bot", "with multiline"
	if !whole {
		account, label = "", "without multiline, and account-tag not asked for"
	}
	for _, m := range got {
		if m.id != "" {
			ids++
		}
		if err = expect(m.account == account, "the client got %v", m); err != nil {
			return "", err
		}
	}
	// the exact text again, from what arrived and from what split says of each cut.
	var rebuilt strings.Builder
	next := 0
	for _, part := range parts {
		rebuilt.WriteString(part.before)
		if whole {
			rebuilt.WriteString(got[next].text)
			next++
			continue
		}
		for i, p := range part.pieces {
			if i > 0 && !p.joined {
				rebuilt.WriteByte('\n')
			}
			if p.text != "" {
				rebuilt.WriteString(got[next].text)
				next++
			}
		}
	}
	if err = first(expect(rebuilt.String() == clean(text), "the text is not the same"),
		expect(ids == len(parts), "%d messages have an id", ids)); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s: %d bytes in %d batches and %d lines, arrives as %d messages, %d with an id, all taken after %.1fs",
		label, len(text), len(parts), lines, len(got), ids, accepted.Seconds()), nil
}

func single(ctx context.Context, l *lab) error {
	s, err := l.start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	if err = bot.tell("alice", "start"); err != nil {
		return err
	}
	if err = pause(ctx, 3*time.Second); err != nil { // until the speed limit is as new
		return err
	}
	// all at once, with no wait for an answer.
	text := answers(12000)["ascii"]
	parts := split(text, limits{bot.MaxMessageLength("alice"), 4096, 1})
	start := time.Now()
	for _, p := range parts {
		if err = bot.Privmsg("alice", p.pieces[0].text); err != nil {
			return err
		}
	}
	wrote := time.Since(start)
	if err = owner.until(ctx, "all lines", func() bool { return len(owner.box) == 1+len(parts) }); err != nil {
		return err
	}
	l.note("12000 characters in %d single lines: written in %.1fs, all there after %.1fs", len(parts), wrote.Seconds(), time.Since(start).Seconds())
	var rebuilt strings.Builder
	for i, m := range owner.inbox()[1:] {
		rebuilt.WriteString(parts[i].before + m.text)
	}
	if err = first(expect(rebuilt.String() == clean(text), "the text is not the same"),
		expect(time.Since(start) > 8*time.Second, "ergo does not slow the bot down")); err != nil {
		return err
	}
	// a line that is not utf-8.
	if err = bot.SendRaw("PRIVMSG alice :caf\xc3"); err != nil {
		return err
	}
	line, err := bot.line(ctx, "INVALID_UTF8")
	l.note("a line that ends inside of a character: %s", line)
	if err = first(err, bot.tell("alice", "end")); err != nil {
		return err
	}
	_, err = owner.wait(ctx, "end")
	return first(err, expect(len(owner.inbox()) == 2+len(parts), "the owner got the bad line"))
}

func pingWaits(ctx context.Context, l *lab) error {
	s, err := l.start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.bot(s)
	if err != nil {
		return err
	}
	if err = bot.leave(ctx); err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	if bot, err = l.join(s, "bot", options{account: "bot", timeout: 3 * time.Second, alive: 3 * time.Second}); err != nil {
		return err
	}
	start := time.Now()
	for i := range 40 {
		if err = bot.Privmsg("alice", fmt.Sprintf("line %d", i)); err != nil {
			return err
		}
	}
	for bot.Connected() && time.Since(start) < 25*time.Second {
		if err = pause(ctx, 20*time.Millisecond); err != nil {
			return err
		}
	}
	after, still := time.Since(start), bot.Connected()
	if err = expect(!still, "the connection holds"); err != nil {
		return err
	}
	if err = owner.until(ctx, "all 40 lines", func() bool { return len(owner.box) == 40 }); err != nil {
		return err
	}
	l.note("40 lines at once, with a ping each 3s and 3s for its answer: irc-go ended the connection after %.1fs, and the owner has %d lines", after.Seconds(), len(owner.inbox()))
	return nil
}

func dead(ctx context.Context, l *lab) error {
	s, err := l.start(ctx, "SERVER__IDLE_TIMEOUTS__PING=5s", "SERVER__IDLE_TIMEOUTS__DISCONNECT=12s")
	if err != nil {
		return err
	}
	old, err := l.bot(s)
	if err != nil {
		return err
	}
	if err = old.leave(ctx); err != nil {
		return err
	}
	owner, err := l.register(s, "alice")
	if err != nil {
		return err
	}
	if old, err = l.join(s, "bot", options{account: "bot", timeout: 2 * time.Second, alive: 4 * time.Second}); err != nil {
		return err
	}
	old.wire.kill()
	start := time.Now()
	err = old.Privmsg("alice", "an answer into nothing")
	l.note("a send into the dead connection says: %v", err)
	if err != nil {
		return fmt.Errorf("a send into the dead connection gives an error: %w", err)
	}
	if err = owner.tell("bot", "a question into nothing"); err != nil {
		return err
	}
	for old.Connected() {
		if err = pause(ctx, 20*time.Millisecond); err != nil {
			return err
		}
	}
	saw := time.Since(start)
	l.note("with Timeout 2s and KeepAlive 4s, the client saw it after %.1fs", saw.Seconds())
	if err = expect(saw < 7*time.Second, "it took %v", saw); err != nil {
		return err
	}
	bot, err := l.join(s, "bot", options{account: "bot"})
	if err != nil {
		return err
	}
	sessions := func() (string, error) {
		answer, err := bot.ask("NS", "SESSIONS")
		i := strings.Index(answer, "Nickname")
		if err = first(err, expect(i >= 0, "NS SESSIONS says %s", answer)); err != nil {
			return "", err
		}
		answer, _, _ = strings.Cut(answer[i:], "\n")
		return answer, nil
	}
	now, err := sessions()
	if err != nil {
		return err
	}
	l.note("nick after the new connection: %s. %s", bot.CurrentNick(), now)
	if err = expect(strings.Contains(now, "has 2 ") && bot.CurrentNick() == "bot", "nick %s. %s", bot.CurrentNick(), now); err != nil {
		return err
	}
	if err = owner.tell("bot", "after it"); err != nil {
		return err
	}
	if _, err = bot.wait(ctx, "after it"); err != nil {
		return err
	}
	missed, err := bot.history("LATEST", "alice", "*", "10")
	if err != nil {
		return err
	}
	l.note("the history has %v", missed)
	if err = expect(len(missed) == 2 && missed[0].text == "a question into nothing" && len(owner.inbox()) == 0, "the history is %v, the owner has %v", missed, owner.inbox()); err != nil {
		return err
	}
	for strings.Contains(now, "has 2 ") {
		if err = pause(ctx, 200*time.Millisecond); err != nil {
			return err
		}
		if now, err = sessions(); err != nil {
			return err
		}
	}
	l.note("with 12s for a silent client, the server ended the old session after %.0fs", time.Since(start).Seconds())
	return nil
}

func serverEnds(ctx context.Context, l *lab) error {
	for _, how := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		s, err := l.start(ctx)
		if err != nil {
			return err
		}
		bot, err := l.bot(s)
		if err != nil {
			return err
		}
		start := time.Now()
		s.stop(how)
		for bot.Connected() {
			if err = pause(ctx, time.Millisecond); err != nil {
				return err
			}
		}
		l.note("%v: the client saw it after %d ms", how, time.Since(start).Milliseconds())
		if err = expect(time.Since(start) < time.Second, "the client saw it late"); err != nil {
			return err
		}
		if err = expect(errors.Is(bot.Privmsg("alice", "x"), ircevent.ClientDisconnected), "a send still works"); err != nil {
			return err
		}
	}
	return nil
}
