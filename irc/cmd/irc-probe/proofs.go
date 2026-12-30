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

	"github.com/cortexobscura/orca-bridges/irc/internal/lab"
	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
	"github.com/cortexobscura/orca-bridges/irc/internal/split"
)

const (
	otherNicks = "ACCOUNTS__NICK_RESERVATION__FORCE_NICK_EQUALS_ACCOUNT=false"
	noGuard    = "ACCOUNTS__NICK_RESERVATION__ENABLED=false"
	noLag      = "FAKELAG__ENABLED=false"
)

var onDisk = []string{"DATASTORE__SQLITE__ENABLED=true", "HISTORY__PERSISTENT__ENABLED=true"}

var proofs = []proof{
	{"identity: the tag is the account, with the standard nicks", func(ctx context.Context, l *lab.Lab) error { return tags(ctx, l) }},
	{"identity: the tag is the account, with free nicks", func(ctx context.Context, l *lab.Lab) error { return tags(ctx, l, otherNicks) }},
	{"identity: the nick of the owner, with the standard nicks", func(ctx context.Context, l *lab.Lab) error { return nicks(ctx, l, true, true, noLag) }},
	{"identity: the nick of the owner, with free nicks", func(ctx context.Context, l *lab.Lab) error { return nicks(ctx, l, true, false, noLag, otherNicks) }},
	{"identity: the nick of the owner, with no reservation", func(ctx context.Context, l *lab.Lab) error {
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
	{"missed: strangers push the owner out of the memory", func(ctx context.Context, l *lab.Lab) error { return flood(ctx, l, true) }},
	{"missed: strangers and sqlite", func(ctx context.Context, l *lab.Lab) error { return flood(ctx, l, false, onDisk...) }},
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

// allowed is the gate of the bridge.
func allowed(m mail.Mail, bot string, owners []string) bool {
	owner, _ := mail.Gate(m, bot, owners)
	return owner != ""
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

func tags(ctx context.Context, l *lab.Lab, settings ...string) error {
	s, err := l.Start(ctx, settings...)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	owner, err := l.Register(s, "Owner")
	if err != nil {
		return err
	}
	if err = owner.Leave(ctx); err != nil {
		return err
	}
	// the name of the login has another case than the account.
	if owner, err = l.Join(s, "owner", lab.Options{Account: "oWNER"}); err != nil {
		return err
	}
	guest, err := l.Join(s, "guest", lab.Options{})
	if err != nil {
		return err
	}
	stranger, err := l.Register(s, "mallory")
	if err != nil {
		return err
	}
	if _, err = stranger.Ask("NICK", "other"); err != nil {
		return err
	}
	for _, one := range []struct {
		from          *lab.Client
		text, account string
		may           bool
	}{{owner, "by the owner", "Owner", true}, {guest, "by a guest", "", false}, {stranger, "by a stranger", "mallory", false}} {
		if err = one.from.Tell("bot", one.text); err != nil {
			return err
		}
		m, err := bot.Wait(ctx, one.text)
		if err != nil {
			return err
		}
		l.Note("%v", m)
		// no account is no tag at all, and not one with no value.
		raw, err := bot.Line(ctx, ":"+one.text)
		if err != nil {
			return err
		}
		if err = tagged(raw, one.account); err != nil {
			return err
		}
		if err = expect(m.Account == one.account && m.ID != "" && !m.Time.IsZero(), "the bot got %v", m); err != nil {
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
func nicks(ctx context.Context, l *lab.Lab, guarded, fixed bool, settings ...string) error {
	s, err := l.Start(ctx, settings...)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	guest, err := l.Join(s, "guest", lab.Options{})
	if err != nil {
		return err
	}
	stranger, err := l.Register(s, "mallory")
	if err != nil {
		return err
	}
	for _, online := range []bool{true, false} {
		if !online {
			if err = owner.Leave(ctx); err != nil {
				return err
			}
		}
		for _, who := range []*lab.Client{guest, stranger} {
			name := map[*lab.Client]string{guest: "guest", stranger: "mallory"}[who]
			account := map[*lab.Client]string{guest: "", stranger: "mallory"}[who]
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
				answer, err := who.Ask("NICK", nick)
				if err != nil {
					return err
				}
				// irc-go does not see its new nick in an answer with a label.
				if !strings.HasPrefix(answer, "NICK ") {
					refused = append(refused, nick)
					if nick == "alice" {
						l.Note("%s asks for the nick alice, owner online %v: %s", name, online, answer)
						if err = expect(strings.HasPrefix(answer, why), "%s is refused for another reason: %s", name, answer); err != nil {
							return err
						}
					}
					continue
				}
				took = append(took, nick)
				text := fmt.Sprintf("%s as %s, owner online %v", name, nick, online)
				if err = who.Tell("bot", text); err != nil {
					return err
				}
				m, err := bot.Wait(ctx, text)
				if err != nil {
					return err
				}
				if err = expect(m.Nick == nick && m.Account == account && !allowed(m, "bot", []string{"alice"}), "the bot got %v", m); err != nil {
					return err
				}
				if nick == "alice" {
					l.Note("%v", m)
				}
			}
			l.Note("%s, owner online %v: took %q, refused %q", name, online, took, refused)
			if err = expect(slices.Equal(took, want), "%s took %q and not %q", name, took, want); err != nil {
				return err
			}
			if len(took) == 0 {
				continue
			}
			answer, err := who.Ask("NICK", name)
			if err = first(err, expect(strings.HasPrefix(answer, "NICK "), "%s does not get its nick back: %s", name, answer)); err != nil {
				return err
			}
		}
	}
	// an account that looks like the one of the owner.
	twin, err := l.Register(s, "a1ice")
	if err != nil {
		return err
	}
	if err = twin.Tell("bot", "by the twin"); err != nil {
		return err
	}
	m, err := bot.Wait(ctx, "by the twin")
	l.Note("%v", m)
	return first(err, expect(m.Account == "a1ice" && !allowed(m, "bot", []string{"alice"}), "the bot got %v", m))
}

func forge(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx, append([]string{otherNicks, noLag}, onDisk...)...)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	guest, err := l.Join(s, "guest", lab.Options{})
	if err != nil {
		return err
	}
	stranger, err := l.Register(s, "mallory")
	if err != nil {
		return err
	}
	if err = owner.Tell("bot", "right"); err != nil {
		return err
	}
	right, err := bot.Wait(ctx, "right")
	if err != nil {
		return err
	}
	for _, who := range []*lab.Client{guest, stranger} {
		for _, line := range []string{
			"@account=alice PRIVMSG bot :forged tag",
			"@+account=alice PRIVMSG bot :forged client tag",
			"@account=alice;msgid=" + right.ID + ";time=2020-01-01T00:00:00.000Z PRIVMSG bot :forged id and time",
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
		if err = who.Tell("bot", text); err != nil {
			return err
		}
		if _, err = bot.Wait(ctx, text); err != nil {
			return err
		}
		old, err := bot.History("LATEST", who.CurrentNick(), "*", "100")
		if err != nil {
			return err
		}
		want := map[*lab.Client]string{guest: "", stranger: "mallory"}[who]
		live := slices.DeleteFunc(bot.Inbox(), func(m mail.Mail) bool { return m.Nick != who.CurrentNick() })
		l.Note("%s: %d messages live, %d in the history", who.CurrentNick(), len(live), len(old))
		if err = expect(len(live) == 7 && len(live) == len(old), "%d live, %d old", len(live), len(old)); err != nil {
			return err
		}
		for _, m := range append(live, old...) {
			if err = expect(m.Account == want && m.ID != "" && m.ID != "x" && m.ID != right.ID && time.Since(m.Time).Abs() < time.Hour, "the bot got %v at %v", m, m.Time); err != nil {
				return err
			}
		}
	}
	// a return inside of a line ends the connection.
	if err = guest.SendRaw("PRIVMSG bot :forged line\r@account=alice :alice!~u@example.org PRIVMSG bot :after a return"); err != nil {
		return err
	}
	for guest.Connected() {
		if err = lab.Pause(ctx, 10*time.Millisecond); err != nil {
			return err
		}
	}
	if err = owner.Tell("bot", "right again"); err != nil {
		return err
	}
	if _, err = bot.Wait(ctx, "right again"); err != nil {
		return err
	}
	raw, err := bot.Line(ctx, "forged client tag")
	if err != nil {
		return err
	}
	msg, err := ircmsg.ParseLine(raw)
	_, plus := msg.GetTag("+account")
	l.Note("a tag with a plus arrives as the client sent it: +account=%s, account there %v", plus, msg.HasTag("account"))
	if err = first(err, expect(plus == "alice" && !msg.HasTag("account"), "on the wire: %s", raw)); err != nil {
		return err
	}
	for _, m := range bot.Inbox() {
		if strings.Contains(m.Text, "forged line") || strings.Contains(m.Text, "after a return") {
			return fmt.Errorf("the bot got %v", m)
		}
		if (m.Nick == "alice" || m.Account == "alice") && !strings.HasPrefix(m.Text, "right") {
			return fmt.Errorf("the bot got %v", m)
		}
	}
	return err
}

func unregistered(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx)
	if err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	answer, err := owner.Ask("NS", "UNREGISTER", "alice")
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
		if err = lab.Pause(ctx, 10*time.Millisecond); err != nil {
			return err
		}
	}
	err = l.Client(s, "alice", lab.Options{Account: "alice"}).Connect()
	l.Note("the owner logs in again: %v", err)
	if err = expect(err != nil && strings.Contains(err.Error(), "904: ") && strings.Contains(err.Error(), "does not exist"), "the account is not gone: %v", err); err != nil {
		return err
	}
	guest, err := l.Join(s, "guest", lab.Options{})
	if err != nil {
		return err
	}
	nick, err := guest.Ask("NICK", "alice")
	if err != nil {
		return err
	}
	l.Note("a guest asks for the nick: %s", nick)
	return expect(strings.HasPrefix(nick, "FAIL NICK NICKNAME_RESERVED"), "the server says %s", nick)
}

func leak(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx, otherNicks)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	if _, err = owner.Ask("NICK", "phone"); err != nil {
		return err
	}
	if err = owner.Tell("bot", "a question"); err != nil {
		return err
	}
	question, err := bot.Wait(ctx, "a question")
	if err != nil {
		return err
	}
	if err = expect(question.Nick == "phone" && question.Account == "alice", "the bot got %v", question); err != nil {
		return err
	}
	if err = owner.Leave(ctx); err != nil {
		return err
	}
	guest, err := l.Join(s, "phone", lab.Options{})
	if err != nil {
		return err
	}
	if err = bot.Tell(question.Nick, "the secret answer"); err != nil {
		return err
	}
	m, err := guest.Wait(ctx, "the secret answer")
	l.Note("the owner asked as %q and left. a guest took the nick and got: %v", question.Nick, m)
	if err != nil {
		return err
	}
	answer, err := bot.Say(question.Account, "to the account")
	l.Note("a message to the name of the account: %s", answer)
	return first(err, expect(strings.HasPrefix(answer, "401"), "the server says %s", answer))
}

func noTag(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	if err = expect(len(mail.Missing(withLogin(bot))) == 0, "ergo does not have %q", mail.Missing(bot.AcknowledgedCaps())); err != nil {
		return err
	}
	if err = bot.Leave(ctx); err != nil {
		return err
	}
	bot = l.Client(s, "bot", lab.Options{Account: "bot", Filter: true})
	err = bot.Connect()
	l.Note("Connect says: %v. missing: %q", err, mail.Missing(bot.AcknowledgedCaps()))
	if err = first(err, expect(slices.Equal(mail.Missing(bot.AcknowledgedCaps()), []string{"account-tag"}), "missing: %q", mail.Missing(bot.AcknowledgedCaps()))); err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	if err = owner.Tell("bot", "by the owner"); err != nil {
		return err
	}
	m, err := bot.Wait(ctx, "by the owner")
	l.Note("without it, the bot gets %v", m)
	return first(err, expect(m.Account == "" && !allowed(m, "bot", []string{"alice"}), "the bot got %v", m))
}

// withLogin adds sasl for a client that made its account in this connection.
func withLogin(c *lab.Client) map[string]string {
	all := map[string]string{"sasl": ""}
	for name, value := range c.AcknowledgedCaps() {
		all[name] = value
	}
	return all
}

func noLogin(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	if err = bot.Leave(ctx); err != nil {
		return err
	}
	// the same client with the right password does connect.
	if _, err = l.Join(s, "bot", lab.Options{Account: "bot"}); err != nil {
		return err
	}
	without, err := l.Start(ctx, "ACCOUNTS__AUTHENTICATION_ENABLED=false")
	if err != nil {
		return err
	}
	for _, one := range []struct {
		what string
		s    *lab.Server
		o    lab.Options
		want string
	}{
		{"a wrong password", s, lab.Options{Account: "bot", Password: "wrong"}, "904: "},
		{"no such account", s, lab.Options{Account: "nobody"}, "904: "},
		{"a server without sasl", without, lab.Options{Account: "bot"}, ircevent.SASLFailed.Error()},
	} {
		c := l.Client(one.s, "bot", one.o)
		err := c.Connect()
		l.Note("%s: %v", one.what, err)
		if err = expect(err != nil && strings.HasPrefix(err.Error(), one.want) && !c.Connected(), "%s: %v", one.what, err); err != nil {
			return err
		}
	}
	return nil
}

func otherCertificate(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	if err = bot.Leave(ctx); err != nil {
		return err
	}
	// with the right certificate, this login works. so only the pin can refuse it.
	if bot, err = l.Join(s, "bot", lab.Options{Account: "bot"}); err != nil {
		return err
	}
	if err = bot.Leave(ctx); err != nil {
		return err
	}
	other, err := l.Start(ctx)
	if err != nil {
		return err
	}
	s.Pin = other.Pin
	c := l.Client(s, "bot", lab.Options{Account: "bot"})
	err = c.Connect()
	l.Note("%v", err)
	_, unknown := errors.AsType[x509.UnknownAuthorityError](err)
	c.Mu.Lock()
	defer c.Mu.Unlock()
	return expect(unknown && !c.Connected() && len(c.Lines) == 0, "the certificate is not what stops the client: %v", err)
}

func loop(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	if err = bot.Leave(ctx); err != nil {
		return err
	}
	if bot, err = l.Join(s, "bot", lab.Options{Account: "bot"}); err != nil {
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
	bot.Mu.Lock()
	tries := len(slices.DeleteFunc(slices.Clone(bot.Lines), func(s string) bool { return !strings.Contains(s, " 904 ") }))
	bot.Mu.Unlock()
	l.Note("after a wrong password, Loop tried %d times in 3 seconds and did not return", tries)
	bot.Quit()
	return expect(tries > 1, "%d tries", tries)
}

func away(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.Register(s, "bot")
	if err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	guest, err := l.Join(s, "guest", lab.Options{})
	if err != nil {
		return err
	}
	if err = bot.Leave(ctx); err != nil {
		return err
	}
	answer, err := owner.Say("bot", "too early")
	l.Note("the bot is away and not always-on: %s", answer)
	if err = first(err, expect(strings.HasPrefix(answer, "401"), "the server says %s", answer)); err != nil {
		return err
	}
	if bot, err = l.Join(s, "bot", lab.Options{Account: "bot"}); err != nil {
		return err
	}
	if err = bot.AlwaysOn(); err != nil {
		return err
	}
	if err = owner.Tell("bot", "live"); err != nil {
		return err
	}
	live, err := bot.Wait(ctx, "live")
	if err != nil {
		return err
	}
	if err = bot.Leave(ctx); err != nil {
		return err
	}
	if err = owner.Tell("bot", "missed"); err != nil {
		return err
	}
	if err = owner.TellLines("bot", []split.Piece{{Text: "missed line one"}, {Text: "line two"}, {Text: " goes on", Joined: true}}); err != nil {
		return err
	}
	if err = guest.Tell("bot", "missed, by a guest"); err != nil {
		return err
	}
	if bot, err = l.Join(s, "bot", lab.Options{Account: "bot"}); err != nil {
		return err
	}
	old, err := bot.History("LATEST", "alice", "*", "100")
	if err != nil {
		return err
	}
	for _, m := range old {
		l.Note("history: %v at %s", m, m.Time.Format(mail.TimeForm))
		if err = expect(allowed(m, "bot", []string{"alice"}) && !m.Time.IsZero(), "the history has %v", m); err != nil {
			return err
		}
	}
	if err = expect(len(old) == 3 && old[0] == live && old[1].Text == "missed" && old[2].Text == "missed line one\nline two goes on", "the history is %v", old); err != nil {
		return err
	}
	// a line inside of the batch says nothing of its account.
	raw, err := bot.Line(ctx, ":line two")
	if err = first(err, expect(!strings.Contains(raw, "account=") && !strings.Contains(raw, "msgid="), "a line of the batch: %s", raw)); err != nil {
		return err
	}
	l.Note("the second line of the batch on the wire: %s", raw)
	if old, err = bot.History("LATEST", "guest", "*", "100"); err != nil {
		return err
	}
	if err = expect(len(old) == 1 && old[0].Account == "", "the history is %v", old); err != nil {
		return err
	}
	who, err := bot.Ask("CHATHISTORY", "TARGETS", "timestamp=2020-01-01T00:00:00.000Z", "timestamp=2100-01-01T00:00:00.000Z", "100")
	l.Note("who wrote: %q", who)
	if err = first(err, expect(strings.Contains(who, "TARGETS alice ") && strings.Contains(who, "TARGETS guest "), "TARGETS says %q", who)); err != nil {
		return err
	}
	// nothing comes by itself.
	return first(err, expect(len(bot.Inbox()) == 0, "without a question came %v", bot.Inbox()))
}

func oneTime(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx, noLag)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	// one command with the bot two times makes two messages, mostly in one millisecond.
	var pair []mail.Mail
	for i := 0; ; i++ {
		text := fmt.Sprintf("pair %d.", i)
		if err = owner.Tell("bot,bot", text); err != nil {
			return err
		}
		if err = bot.Until(ctx, text, func() bool { return len(bot.Box) == 2*i+2 }); err != nil {
			return err
		}
		pair = bot.Inbox()[2*i:]
		if pair[0].Time.Equal(pair[1].Time) {
			break
		}
	}
	at := "timestamp=" + pair[0].Time.Format(mail.TimeForm)
	after, err := bot.History("AFTER", "alice", at, "100")
	if err != nil {
		return err
	}
	l.Note("two messages have the time %s. AFTER this time gives %d of them", at, len(after))
	if err = expect(len(after) == 0, "the history is %v", after); err != nil {
		return err
	}
	// they are there: one millisecond earlier gives both.
	after, err = bot.History("AFTER", "alice", "timestamp="+pair[0].Time.Add(-time.Millisecond).Format(mail.TimeForm), "100")
	if err = first(err, expect(len(after) >= 2 && slices.Equal(after[len(after)-2:], pair), "the history is %v and not %v", after, pair)); err != nil {
		return err
	}

	// the owner writes all the time. the bot comes and goes, and reads in pages.
	box, count, done := &mail.Place{}, map[string]int{}, make(chan error, 1)
	take := func(all []mail.Mail) {
		for _, m := range all {
			if strings.HasPrefix(m.Text, "number ") && box.Add(m) {
				count[m.Text]++
			}
		}
	}
	const number = 200
	go func() {
		done <- lab.Safely(func() error {
			for i := range number {
				if err := owner.Tell("bot", fmt.Sprintf("number %d", i)); err != nil {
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
		if err = bot.Leave(ctx); err != nil {
			return err
		}
		if bot, err = l.Join(s, "bot", lab.Options{Account: "bot"}); err != nil {
			return err
		}
		if err = lab.Pause(ctx, 50*time.Millisecond); err != nil {
			return err
		}
		take(bot.Inbox()) // live messages, before the older ones
		for from := box.Since(); ; {
			page, err := bot.History("AFTER", "alice", from, "10")
			if err != nil {
				return err
			}
			before := len(box.Known)
			take(page)
			twice += len(page) - (len(box.Known) - before)
			if len(page) < 10 {
				break
			}
			from = "msgid=" + page[len(page)-1].ID
		}
		live := bot.Inbox()
		take(live)
		box.Settle(time.Now())
		turns++
		l.Notes = append(l.Notes[:1], fmt.Sprintf("%d messages, %d connections of the bot, %d messages seen again and dropped", number, turn+1, twice))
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
func restart(ctx context.Context, l *lab.Lab, how syscall.Signal, settings ...string) (bot *lab.Client, live mail.Mail, err error) {
	s, err := l.Start(ctx, settings...)
	if err != nil {
		return nil, mail.Mail{}, err
	}
	if bot, err = l.Bot(s); err != nil {
		return nil, mail.Mail{}, err
	}
	if how == syscall.SIGKILL {
		// until ergo has saved when the bot was last here, a kill makes it forget that
		// the bot is always-on. a normal stop saves it.
		if err = s.Restart(ctx, syscall.SIGTERM); err != nil {
			return nil, mail.Mail{}, err
		}
		if bot, err = l.Join(s, "bot", lab.Options{Account: "bot"}); err != nil {
			return nil, mail.Mail{}, err
		}
	}
	created, err := bot.Line(ctx, " 003 ")
	if err != nil {
		return nil, mail.Mail{}, err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return nil, mail.Mail{}, err
	}
	if err = owner.Tell("bot", "read"); err != nil {
		return nil, mail.Mail{}, err
	}
	if live, err = bot.Wait(ctx, "read"); err != nil {
		return nil, mail.Mail{}, err
	}
	if err = bot.Leave(ctx); err != nil {
		return nil, mail.Mail{}, err
	}
	if err = owner.Tell("bot", "before the restart"); err != nil {
		return nil, mail.Mail{}, err
	}
	if err = lab.Pause(ctx, time.Second); err != nil { // the time in 003 has only seconds
		return nil, mail.Mail{}, err
	}
	if err = s.Restart(ctx, how); err != nil {
		return nil, mail.Mail{}, err
	}
	if owner, err = l.Join(s, "alice", lab.Options{Account: "alice"}); err != nil {
		return nil, mail.Mail{}, err
	}
	answer, err := owner.Say("bot", "after the restart")
	if err = first(err, expect(strings.HasPrefix(answer, "PRIVMSG"), "the server says %s", answer)); err != nil {
		return nil, mail.Mail{}, err
	}
	if bot, err = l.Join(s, "bot", lab.Options{Account: "bot"}); err != nil {
		return nil, mail.Mail{}, err
	}
	again, err := bot.Line(ctx, " 003 ")
	if err != nil {
		return nil, mail.Mail{}, err
	}
	before, err := startOf(created)
	if err != nil {
		return nil, mail.Mail{}, err
	}
	after, err := startOf(again)
	l.Note("%v: ergo started at %q, then at %q", how, before, after)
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

func textsAfter(bot *lab.Client, from string) ([]string, error) {
	all, err := bot.History("AFTER", "alice", from, "100")
	texts := []string{}
	for _, m := range all {
		if m.Account != "alice" || m.ID == "" || m.Time.IsZero() {
			return nil, fmt.Errorf("the history has %v", m)
		}
		texts = append(texts, m.Text)
	}
	return texts, err
}

func inMemory(ctx context.Context, l *lab.Lab) error {
	bot, live, err := restart(ctx, l, syscall.SIGTERM)
	if err != nil {
		return err
	}
	// from before the first message, so that each one that is left shows.
	byTime, err := textsAfter(bot, "timestamp="+live.Time.Add(-time.Minute).Format(mail.TimeForm))
	if err != nil {
		return err
	}
	byID, err := textsAfter(bot, "msgid="+live.ID)
	l.Note("from one minute before the last read message: %q", byTime)
	l.Note("after its id: %q, and no error", byID)
	return first(err, expect(slices.Equal(byTime, []string{"after the restart"}) && len(byID) == 0, "%q and %q", byTime, byID))
}

func inSQLite(ctx context.Context, l *lab.Lab) error {
	for _, how := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		bot, live, err := restart(ctx, l, how, onDisk...)
		if err != nil {
			return err
		}
		for _, from := range []string{"timestamp=" + live.Time.Format(mail.TimeForm), "msgid=" + live.ID} {
			texts, err := textsAfter(bot, from)
			if err = first(err, expect(slices.Equal(texts, []string{"before the restart", "after the restart"}), "%v, after %s: %q", how, from, texts)); err != nil {
				return err
			}
		}
		l.Note("%v: both messages are there, with account, id and time", how)
	}
	return nil
}

func soonKilled(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx, onDisk...)
	if err != nil {
		return err
	}
	if _, err = l.Bot(s); err != nil {
		return err
	}
	if err = s.Restart(ctx, syscall.SIGKILL); err != nil {
		return err
	}
	guest, err := l.Join(s, "guest", lab.Options{})
	if err != nil {
		return err
	}
	answer, err := guest.Say("bot", "hello")
	l.Note("a message to the bot before it is back: %s", answer)
	if err = first(err, expect(strings.HasPrefix(answer, "401"), "the server says %s", answer)); err != nil {
		return err
	}
	if _, err = l.Join(s, "bot", lab.Options{Account: "bot"}); err != nil {
		return err
	}
	answer, err = guest.Say("bot", "hello")
	return first(err, expect(strings.HasPrefix(answer, "PRIVMSG"), "the server says %s", answer))
}

// flood lets guests write more than ergo keeps for the bot in memory.
func flood(ctx context.Context, l *lab.Lab, lost bool, settings ...string) error {
	s, err := l.Start(ctx, append([]string{noLag}, settings...)...)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	guest, err := l.Join(s, "guest", lab.Options{})
	if err != nil {
		return err
	}
	if err = bot.Leave(ctx); err != nil {
		return err
	}
	if err = owner.Tell("bot", "important"); err != nil {
		return err
	}
	// 255 and the one of the owner fit. the next one is too many.
	for _, more := range []int{255, 1} {
		for i := range more {
			if err = guest.Tell("bot", fmt.Sprint(i)); err != nil {
				return err
			}
		}
		if bot, err = l.Join(s, "bot", lab.Options{Account: "bot"}); err != nil {
			return err
		}
		old, err := bot.History("LATEST", "alice", "*", "100")
		if err != nil {
			return err
		}
		l.Note("after %d more messages of a guest, the history with the owner has %d message(s)", more, len(old))
		gone := lost && more == 1
		if err = expect(gone && len(old) == 0 || !gone && len(old) == 1 && old[0].Text == "important", "the history is %v", old); err != nil {
			return err
		}
		if err = bot.Leave(ctx); err != nil {
			return err
		}
	}
	if !lost {
		return nil
	}
	if bot, err = l.Join(s, "bot", lab.Options{Account: "bot"}); err != nil {
		return err
	}
	// a bot with the mode R gets nothing from a client with no login, also when it is away.
	if _, err = bot.Ask("MODE", "bot", "+R"); err != nil {
		return err
	}
	if err = bot.Leave(ctx); err != nil {
		return err
	}
	answer, err := guest.Say("bot", "again")
	l.Note("a guest writes to a bot with mode +R: %s", answer)
	if err = first(err, expect(strings.HasPrefix(answer, "477"), "the server says %s", answer)); err != nil {
		return err
	}
	// an account still can write, so the bot is there.
	if err = owner.Tell("bot", "with a login"); err != nil {
		return err
	}
	if err = s.Restart(ctx, syscall.SIGTERM); err != nil {
		return err
	}
	if guest, err = l.Join(s, "guest", lab.Options{}); err != nil {
		return err
	}
	answer, err = guest.Say("bot", "again")
	l.Note("the same after a restart: %s", answer)
	return first(err, expect(strings.HasPrefix(answer, "477"), "the server says %s", answer))
}

func ownerAway(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	if err = first(owner.Leave(ctx), bot.SeesGone(ctx, "alice")); err != nil {
		return err
	}
	answer, err := bot.Say("alice", "an answer")
	l.Note("the owner is away and not always-on: %s", answer)
	if err = first(err, expect(strings.HasPrefix(answer, "401"), "the server says %s", answer)); err != nil {
		return err
	}
	if owner, err = l.Join(s, "alice", lab.Options{Account: "alice"}); err != nil {
		return err
	}
	if err = first(owner.AlwaysOn(), owner.Leave(ctx)); err != nil {
		return err
	}
	taking, err := bot.Answer("PRIVMSG", "alice", "an answer")
	l.Note("the owner is away and always-on: %s", lab.Flat(taking))
	if err = lab.Taken(taking, err); err != nil {
		return err
	}
	if owner, err = l.Join(s, "alice", lab.Options{Account: "alice"}); err != nil {
		return err
	}
	old, err := owner.History("LATEST", "bot", "*", "10")
	if err = first(err, expect(len(old) == 1 && old[0].Text == "an answer", "the history is %v", old)); err != nil {
		return err
	}
	// the bot finds its own message too, and it is no order.
	own, err := bot.History("LATEST", "alice", "*", "10")
	l.Note("the bot finds %v", own)
	return first(err, expect(len(own) == 1 && own[0].ID == old[0].ID && own[0].Account == "bot" && !allowed(own[0], "bot", []string{"alice", "bot"}), "the history is %v", own))
}

func limitsOf(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx, noLag)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	l.Note("the server offers %s=%s", mail.Multiline, bot.AcknowledgedCaps()[mail.Multiline])
	if err = expect(bot.AcknowledgedCaps()[mail.Multiline] == "max-bytes=4096,max-lines=100", "other limits"); err != nil {
		return err
	}
	if err = bot.Tell("alice", "first"); err != nil {
		return err
	}
	raw, err := owner.Line(ctx, ":first")
	if err != nil {
		return err
	}
	_, source, _ := strings.Cut(raw, " :")
	source, _, _ = strings.Cut(source, " ")
	most := split.Room(source, "alice")
	l.Note("a line has room for %d bytes, MaxMessageLength says %d", most, bot.MaxMessageLength("alice"))
	if err = expect(bot.MaxMessageLength("alice") == most, "the two are not the same"); err != nil {
		return err
	}
	many := func(n, size int) (all []split.Piece) {
		for range n {
			all = append(all, split.Piece{Text: strings.Repeat("x", size)})
		}
		return all
	}
	for _, one := range []struct {
		what, text, want string
	}{
		{"one line of the most bytes", strings.Repeat("x", most), "PRIVMSG"},
		{"one line with one byte more", strings.Repeat("x", most+1), "417"},
	} {
		answer, err := bot.Say("alice", one.text)
		l.Note("%s: %.70s", one.what, answer)
		if err = first(err, expect(strings.HasPrefix(answer, one.want), "%s: %s", one.what, answer)); err != nil {
			return err
		}
	}
	if err = bot.Tell("alice", "after the lines"); err != nil {
		return err
	}
	if _, err = owner.Wait(ctx, "after the lines"); err != nil {
		return err
	}
	got := owner.Inbox()
	if err = expect(len(got) == 3 && got[1].Text == strings.Repeat("x", most), "the owner has %d messages", len(got)); err != nil {
		return err
	}
	for _, one := range []struct {
		what   string
		pieces []split.Piece
		fail   string
	}{
		// 10 lines of 400 bytes, each with its newline, and one more line.
		{"4096 bytes", append(many(10, 400), split.Piece{Text: strings.Repeat("x", 4096-10*401)}), ""},
		{"4097 bytes", append(many(10, 400), split.Piece{Text: strings.Repeat("x", 4097-10*401)}), "MULTILINE_MAX_BYTES"},
		{"100 lines", many(100, 1), ""},
		{"101 lines", many(101, 1), "MULTILINE_MAX_LINES"},
	} {
		var whole []string
		for _, p := range one.pieces {
			whole = append(whole, p.Text)
		}
		if one.fail == "" {
			if err := bot.TellLines("alice", one.pieces); err != nil {
				return fmt.Errorf("%s: %w", one.what, err)
			}
			m, err := owner.Wait(ctx, strings.Join(whole, "\n"))
			if err != nil {
				return fmt.Errorf("%s: %w", one.what, err)
			}
			if err = expect(m.Text == strings.Join(whole, "\n"), "%s: %d bytes arrive", one.what, len(m.Text)); err != nil {
				return err
			}
			l.Note("%s: arrives as one message of %d bytes", one.what, len(m.Text))
			continue
		}
		before := len(owner.Inbox())
		if err = bot.SendBatch(mail.Lines("alice", one.pieces), map[string]string{"label": "zz"}, mail.Multiline, "alice"); err != nil {
			return err
		}
		line, err := bot.Line(ctx, one.fail)
		if err != nil {
			return err
		}
		l.Note("%s: %s", one.what, line)
		end := "after " + one.what
		if err = bot.Tell("alice", end); err != nil {
			return err
		}
		if _, err = owner.Wait(ctx, end); err != nil {
			return err
		}
		if err = expect(len(owner.Inbox()) == before+1, "%s: the owner got a part of it", one.what); err != nil {
			return err
		}
		bot.Mu.Lock()
		labeled := slices.ContainsFunc(bot.Lines, func(s string) bool { return strings.Contains(s, "label=zz") })
		bot.Mu.Unlock()
		if err = expect(!labeled, "%s: a line has the label", one.what); err != nil {
			return err
		}
		l.Note("%s: nothing arrives, and no line has the label", one.what)
	}
	// a client with no multiline, but with account-tag.
	plain, err := l.Join(s, "plain", lab.Options{Caps: []string{"message-tags", "account-tag"}})
	if err != nil {
		return err
	}
	if err = bot.TellLines("plain", []split.Piece{{Text: "one"}, {Text: ""}, {Text: "two"}, {Text: " and more", Joined: true}}); err != nil {
		return err
	}
	if _, err = plain.Wait(ctx, " and more"); err != nil {
		return err
	}
	all := plain.Inbox()
	l.Note("without multiline, but with account-tag: %v", all)
	return expect(len(all) == 3 && all[0].ID != "" && all[1].ID == "" && all[2].ID == "" &&
		!slices.ContainsFunc(all, func(m mail.Mail) bool { return m.Account != "bot" }), "the client got %v", all)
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
func long(n int, what string) func(context.Context, *lab.Lab) error {
	return func(ctx context.Context, l *lab.Lab) error {
		s, err := l.Start(ctx)
		if err != nil {
			return err
		}
		if _, err = l.Bot(s); err != nil {
			return err
		}
		owner, err := l.Register(s, "alice")
		if err != nil {
			return err
		}
		plain, err := l.Join(s, "plain", lab.Options{Caps: []string{"message-tags"}})
		if err != nil {
			return err
		}
		// two sessions of the bot at once: the speed limit is for each of them.
		notes, errs := make([]string, 2), make([]error, 2)
		var group sync.WaitGroup
		for i, to := range []*lab.Client{owner, plain} {
			group.Go(func() {
				errs[i] = lab.Safely(func() (err error) {
					notes[i], err = longTo(ctx, l, s, to, to == owner, answers(n)[what])
					return err
				})
			})
		}
		group.Wait()
		l.Notes = notes
		return first(errs...)
	}
}

func longTo(ctx context.Context, l *lab.Lab, s *lab.Server, to *lab.Client, whole bool, text string) (note string, err error) {
	// the speed limit of ergo is for each connection, so this one has a fresh one.
	bot, err := l.Join(s, "bot", lab.Options{Account: "bot"})
	if err != nil {
		return "", err
	}
	if err = bot.Tell(to.CurrentNick(), "start"); err != nil {
		return "", err
	}
	if _, err = to.Wait(ctx, "start"); err != nil {
		return "", err
	}
	parts := split.Text(text, split.Limits{Line: bot.MaxMessageLength(to.CurrentNick()), Bytes: 4096, Lines: 100})
	from, lines, ids, start := len(to.Inbox()), 0, 0, time.Now()
	arrive := len(parts)
	if !whole {
		arrive = 0
	}
	for _, part := range parts {
		lines += len(part.Pieces)
		if err := bot.TellLines(to.CurrentNick(), part.Pieces); err != nil {
			return "", err
		}
		if !whole {
			for _, p := range part.Pieces {
				if p.Text != "" { // ergo leaves the empty lines out
					arrive++
				}
			}
		}
	}
	accepted := time.Since(start)
	if err = bot.Tell(to.CurrentNick(), "end"); err != nil {
		return "", err
	}
	if _, err = to.Wait(ctx, "end"); err != nil {
		return "", err
	}
	got := to.Inbox()[from:]
	got = got[:len(got)-1]
	if err = expect(len(got) == arrive, "%d messages arrive, and not %d", len(got), arrive); err != nil {
		return "", err
	}
	account, label := "bot", "with multiline"
	if !whole {
		account, label = "", "without multiline, and account-tag not asked for"
	}
	for _, m := range got {
		if m.ID != "" {
			ids++
		}
		if err = expect(m.Account == account, "the client got %v", m); err != nil {
			return "", err
		}
	}
	// the exact text again, from what arrived and from what split says of each cut.
	var rebuilt strings.Builder
	next := 0
	for _, part := range parts {
		rebuilt.WriteString(part.Before)
		if whole {
			rebuilt.WriteString(got[next].Text)
			next++
			continue
		}
		for i, p := range part.Pieces {
			if i > 0 && !p.Joined {
				rebuilt.WriteByte('\n')
			}
			if p.Text != "" {
				rebuilt.WriteString(got[next].Text)
				next++
			}
		}
	}
	if err = first(expect(rebuilt.String() == split.Clean(text), "the text is not the same"),
		expect(ids == len(parts), "%d messages have an id", ids)); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s: %d bytes in %d batches and %d lines, arrives as %d messages, %d with an id, all taken after %.1fs",
		label, len(text), len(parts), lines, len(got), ids, accepted.Seconds()), nil
}

func single(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	if err = bot.Tell("alice", "start"); err != nil {
		return err
	}
	if err = lab.Pause(ctx, 3*time.Second); err != nil { // until the speed limit is as new
		return err
	}
	// all at once, with no wait for an answer.
	text := answers(12000)["ascii"]
	parts := split.Text(text, split.Limits{Line: bot.MaxMessageLength("alice"), Bytes: 4096, Lines: 1})
	start := time.Now()
	for _, p := range parts {
		if err = bot.Privmsg("alice", p.Pieces[0].Text); err != nil {
			return err
		}
	}
	wrote := time.Since(start)
	if err = owner.Until(ctx, "all lines", func() bool { return len(owner.Box) == 1+len(parts) }); err != nil {
		return err
	}
	l.Note("12000 characters in %d single lines: written in %.1fs, all there after %.1fs", len(parts), wrote.Seconds(), time.Since(start).Seconds())
	var rebuilt strings.Builder
	for i, m := range owner.Inbox()[1:] {
		rebuilt.WriteString(parts[i].Before + m.Text)
	}
	if err = first(expect(rebuilt.String() == split.Clean(text), "the text is not the same"),
		expect(time.Since(start) > 8*time.Second, "ergo does not slow the bot down")); err != nil {
		return err
	}
	// a line that is not utf-8.
	if err = bot.SendRaw("PRIVMSG alice :caf\xc3"); err != nil {
		return err
	}
	line, err := bot.Line(ctx, "INVALID_UTF8")
	l.Note("a line that ends inside of a character: %s", line)
	if err = first(err, bot.Tell("alice", "end")); err != nil {
		return err
	}
	_, err = owner.Wait(ctx, "end")
	return first(err, expect(len(owner.Inbox()) == 2+len(parts), "the owner got the bad line"))
}

func pingWaits(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx)
	if err != nil {
		return err
	}
	bot, err := l.Bot(s)
	if err != nil {
		return err
	}
	if err = bot.Leave(ctx); err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	if bot, err = l.Join(s, "bot", lab.Options{Account: "bot", Timeout: 3 * time.Second, Alive: 3 * time.Second}); err != nil {
		return err
	}
	start := time.Now()
	for i := range 40 {
		if err = bot.Privmsg("alice", fmt.Sprintf("line %d", i)); err != nil {
			return err
		}
	}
	for bot.Connected() && time.Since(start) < 25*time.Second {
		if err = lab.Pause(ctx, 20*time.Millisecond); err != nil {
			return err
		}
	}
	after, still := time.Since(start), bot.Connected()
	if err = expect(!still, "the connection holds"); err != nil {
		return err
	}
	if err = owner.Until(ctx, "all 40 lines", func() bool { return len(owner.Box) == 40 }); err != nil {
		return err
	}
	l.Note("40 lines at once, with a ping each 3s and 3s for its answer: irc-go ended the connection after %.1fs, and the owner has %d lines", after.Seconds(), len(owner.Inbox()))
	return nil
}

func dead(ctx context.Context, l *lab.Lab) error {
	s, err := l.Start(ctx, "SERVER__IDLE_TIMEOUTS__PING=5s", "SERVER__IDLE_TIMEOUTS__DISCONNECT=12s")
	if err != nil {
		return err
	}
	old, err := l.Bot(s)
	if err != nil {
		return err
	}
	if err = old.Leave(ctx); err != nil {
		return err
	}
	owner, err := l.Register(s, "alice")
	if err != nil {
		return err
	}
	if old, err = l.Join(s, "bot", lab.Options{Account: "bot", Timeout: 2 * time.Second, Alive: 4 * time.Second}); err != nil {
		return err
	}
	old.Wire.Kill()
	start := time.Now()
	err = old.Privmsg("alice", "an answer into nothing")
	l.Note("a send into the dead connection says: %v", err)
	if err != nil {
		return fmt.Errorf("a send into the dead connection gives an error: %w", err)
	}
	if err = owner.Tell("bot", "a question into nothing"); err != nil {
		return err
	}
	for old.Connected() {
		if err = lab.Pause(ctx, 20*time.Millisecond); err != nil {
			return err
		}
	}
	saw := time.Since(start)
	l.Note("with Timeout 2s and KeepAlive 4s, the client saw it after %.1fs", saw.Seconds())
	if err = expect(saw < 7*time.Second, "it took %v", saw); err != nil {
		return err
	}
	bot, err := l.Join(s, "bot", lab.Options{Account: "bot"})
	if err != nil {
		return err
	}
	sessions := func() (string, error) {
		answer, err := bot.Ask("NS", "SESSIONS")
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
	l.Note("nick after the new connection: %s. %s", bot.CurrentNick(), now)
	if err = expect(strings.Contains(now, "has 2 ") && bot.CurrentNick() == "bot", "nick %s. %s", bot.CurrentNick(), now); err != nil {
		return err
	}
	if err = owner.Tell("bot", "after it"); err != nil {
		return err
	}
	if _, err = bot.Wait(ctx, "after it"); err != nil {
		return err
	}
	missed, err := bot.History("LATEST", "alice", "*", "10")
	if err != nil {
		return err
	}
	l.Note("the history has %v", missed)
	if err = expect(len(missed) == 2 && missed[0].Text == "a question into nothing" && len(owner.Inbox()) == 0, "the history is %v, the owner has %v", missed, owner.Inbox()); err != nil {
		return err
	}
	for strings.Contains(now, "has 2 ") {
		if err = lab.Pause(ctx, 200*time.Millisecond); err != nil {
			return err
		}
		if now, err = sessions(); err != nil {
			return err
		}
	}
	l.Note("with 12s for a silent client, the server ended the old session after %.0fs", time.Since(start).Seconds())
	return nil
}

func serverEnds(ctx context.Context, l *lab.Lab) error {
	for _, how := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		s, err := l.Start(ctx)
		if err != nil {
			return err
		}
		bot, err := l.Bot(s)
		if err != nil {
			return err
		}
		start := time.Now()
		s.Stop(how)
		for bot.Connected() {
			if err = lab.Pause(ctx, time.Millisecond); err != nil {
				return err
			}
		}
		l.Note("%v: the client saw it after %d ms", how, time.Since(start).Milliseconds())
		if err = expect(time.Since(start) < time.Second, "the client saw it late"); err != nil {
			return err
		}
		if err = expect(errors.Is(bot.Privmsg("alice", "x"), ircevent.ClientDisconnected), "a send still works"); err != nil {
			return err
		}
	}
	return nil
}
