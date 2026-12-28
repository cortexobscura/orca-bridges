package bridge

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
	"github.com/cortexobscura/orca-bridges/peer/internal/delta"
	"github.com/cortexobscura/orca-bridges/peer/internal/hint"
)

const inviteTime = 10 * time.Minute

var hostName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]*[a-z0-9]$`)

// Setup downloads core, makes the account of the bot, and then lets the owner write to it,
// so that the bot knows the key of the owner. What is there already stays.
func (f *Folder) Setup(ctx context.Context, t Terminal, relay, name string) (err error) {
	defer func() {
		if err != nil && ctx.Err() != nil {
			// Before there is an account, setup needs these again.
			var words []string
			if relay != "" {
				words = append(words, "-relay", relay)
			}
			if name != "" {
				words = append(words, "-name", name)
			}
			err = fmt.Errorf("setup was stopped. to go on, run %s : %w", hint.Command("setup", words...), err)
		}
	}()
	unlock, err := f.lock()
	if err != nil {
		return err
	}
	defer unlock()
	p, err := f.load()
	if err != nil {
		return err
	}
	if err := f.noRound(); err != nil {
		return err
	}
	for _, dir := range []string{f.in("accounts"), f.coreDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	path, err := deltachat.Path(f.coreDir())
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		f.say("downloading the core of delta chat, %s", deltachat.Version())
	}
	if _, err := f.fetch(ctx, f.coreDir()); err != nil {
		return err
	}
	l, err := f.open(ctx, f.blocked().ID)
	if err != nil {
		return err
	}
	defer l.end()
	ready := false
	if l.account != 0 {
		if ready, err = l.IsConfigured(ctx, l.account); err != nil {
			return err
		}
	}
	if ready {
		f.say("the account of the bot is there already.")
	} else if err := f.account(ctx, l, relay, name); err != nil {
		return err
	}
	if p.Owner != "" {
		f.say("the bot knows you already. next: %s", hint.Command("pair"))
		return nil
	}
	f.say("connecting to the relay")
	if err := l.online(ctx, func() { f.say("there is no connection to the relay yet") }); err != nil {
		return err
	}
	if p.Contact, p.Self, p.Owner, err = f.owner(ctx, l, t); err != nil {
		return err
	}
	if err := f.save(p); err != nil {
		return err
	}
	f.log.Info("the bot knows its owner")
	f.say("the bot knows you now. the link and the code do not work any more.\nnext: %s", hint.Command("pair"))
	return nil
}

// hostIn returns the host name in a link or an address.
func hostIn(relay string) string {
	host := strings.TrimSpace(relay)
	if _, rest, ok := strings.Cut(host, "://"); ok {
		host = rest
	}
	if end := strings.IndexAny(host, "/?#"); end >= 0 {
		host = host[:end]
	}
	host = host[strings.LastIndex(host, "@")+1:]
	host, _, _ = strings.Cut(host, ":")
	return strings.ToLower(host)
}

func (f *Folder) account(ctx context.Context, l *link, relay, name string) (err error) {
	if host := hostIn(relay); host != relay && hostName.MatchString(host) {
		return fmt.Errorf("-relay takes only the host name, and not a link or an address. write -relay %s", host)
	}
	if len(relay) > 253 || !hostName.MatchString(relay) {
		return errors.New("name the relay for the new account, such as -relay relay.example.org")
	}
	if n := utf8.RuneCountInString(name); n == 0 || n > 64 || strings.TrimSpace(name) != name ||
		strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return errors.New(`name the bot, such as -name "my bot", in one line with at most 64 characters`)
	}
	if l.account == 0 {
		if l.account, err = l.AddAccount(ctx); err != nil {
			return err
		}
	}
	// Core adds two chats of its own when "bot" comes after the transport.
	for _, kv := range [][2]string{{"bot", "1"}, {"displayname", name}} {
		if err := l.SetConfig(ctx, l.account, kv[0], kv[1]); err != nil {
			return err
		}
	}
	if err := l.AddTransport(ctx, l.account, "dcaccount:"+relay); err != nil {
		return fmt.Errorf("the relay %s made no account. setup can run again: %w", relay, err)
	}
	f.log.Info("the bot has an account")
	f.say("the bot has an account on %s.", relay)
	return nil
}

// owner shows an invite link and a code, and waits for the contact that sends the code.
// The link alone is not enough: anyone who has it can write to the bot.
func (f *Folder) owner(ctx context.Context, l *link, t Terminal) (contact uint32, self, key string, err error) {
	invite, err := l.InviteLink(ctx, l.account)
	if err != nil {
		return 0, "", "", err
	}
	word := rand.Text()[:8] // 40 random bits, in A-Z and 2-7
	defer func() {
		// Also after a ctrl-c.
		if e := l.WithdrawInvites(context.WithoutCancel(ctx), l.account); e != nil {
			err = errors.Join(err, fmt.Errorf("the invite is open until the next start of orca-peer: %w", e))
		}
		err = deltachat.Hide(err, invite, word)
	}()
	// The key of the bot is in its own link.
	if self, err = linkKey(invite); err != nil {
		return 0, "", "", err
	}
	// The wall clock, because the other one can stand still while a computer sleeps.
	until := time.Now().Round(0).Add(inviteTime)
	if err := t.Show(fmt.Sprintf("\ninvite link of your bot:\n%s\n\ncode: %s\n\n"+
		"open the link in your delta chat app. a phone can scan it as a qr code, see the readme.\nthen send the code as the first message before %s.\n"+
		"whoever has both can become the owner of this bot, so show them to nobody.\n", invite, word, until.Format("15:04"))); err != nil {
		return 0, "", "", err
	}
	for time.Now().Round(0).Before(until) {
		e, err := l.next(ctx, time.Second)
		if err != nil {
			return 0, "", "", err
		}
		if e.Kind != deltachat.IncomingMsg {
			continue
		}
		m, err := l.Message(ctx, l.account, e.MsgID)
		if err != nil && delta.AboutOne(err) {
			continue // the sender deleted it, or it is far too long
		}
		if err != nil {
			return 0, "", "", err
		}
		if m.IsInfo || m.FromID == deltachat.SelfID {
			continue
		}
		direct, err := l.Chat(ctx, l.account, m.FromID)
		if err != nil {
			return 0, "", "", err
		}
		if direct != m.ChatID || !strings.EqualFold(strings.TrimSpace(m.Text), word) {
			f.say("a message came that is not the code")
			continue
		}
		both, err := l.Fingerprints(ctx, l.account, m.FromID)
		if err != nil {
			return 0, "", "", err
		}
		switch self {
		case both[0]:
			return m.FromID, self, both[1], nil
		case both[1]:
			return m.FromID, self, both[0], nil
		}
		return 0, "", "", errors.New("core names another key of the bot than its link")
	}
	return 0, "", "", hint.Error("nobody sent the code in time. run %s again", "setup")
}

var keyInLink = regexp.MustCompile(`^(?:https://i\.delta\.chat/#|OPENPGP4FPR:)([0-9A-Fa-f]{40}|[0-9A-Fa-f]{64})[&#]`)

// linkKey returns the key fingerprint in an invite link. Core compares it with the key of
// the one who answers.
func linkKey(text string) (string, error) {
	m := keyInLink.FindStringSubmatch(text)
	if m == nil {
		return "", errors.New("this is not an invite link of delta chat")
	}
	return strings.ToUpper(m[1]), nil
}
