package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"
)

const (
	timeForm  = "2006-01-02T15:04:05.000Z"
	multiline = "draft/multiline"
	concat    = "draft/multiline-concat"
)

// needed are the capabilities without which a bridge must not start.
var needed = []string{
	"account-tag", "batch", "draft/chathistory", multiline, "echo-message",
	"labeled-response", "message-tags", "sasl", "server-time",
}

// missing names what the server did not agree to. irc-go goes on without it.
func missing(agreed map[string]string) (names []string) {
	for _, name := range needed {
		if _, ok := agreed[name]; !ok {
			names = append(names, name)
		}
	}
	return names
}

// A mail is one direct message, in one part also when it came in many lines.
type mail struct {
	account        string // empty when the server names none
	nick, to, text string
	id             string
	time           time.Time
}

func (m mail) String() string {
	return fmt.Sprintf("%q from nick %q, account %q, id %q", m.text, m.nick, m.account, m.id)
}

func fromMessage(msg ircmsg.Message, text string) mail {
	m := mail{nick: msg.Nick(), text: text}
	if len(msg.Params) > 0 {
		m.to = msg.Params[0]
	}
	_, m.account = msg.GetTag("account")
	_, m.id = msg.GetTag("msgid")
	_, at := msg.GetTag("time")
	m.time, _ = time.Parse(timeForm, at)
	return m
}

// mails reads a message, a multiline batch or an answer to CHATHISTORY. In a
// multiline batch only the first line, BATCH, has the account, the id and the time.
func mails(b *ircevent.Batch) (all []mail) {
	switch {
	case b == nil:
	case b.Command == "PRIVMSG" && len(b.Params) > 1:
		all = []mail{fromMessage(b.Message, b.Params[1])}
	case b.Command == "BATCH" && len(b.Params) > 2 && b.Params[1] == multiline:
		var text strings.Builder
		for i, line := range b.Items {
			if line.Command != "PRIVMSG" || len(line.Params) < 2 {
				return nil // a notice
			}
			if joined, _ := line.GetTag(concat); i > 0 && !joined {
				text.WriteByte('\n')
			}
			text.WriteString(line.Params[1])
		}
		m := fromMessage(b.Message, text.String())
		m.to = b.Params[2]
		all = []mail{m}
	default:
		for _, one := range b.Items {
			all = append(all, mails(one)...)
		}
	}
	return all
}

// allowed says if this message may give an order to the bot. Ergo reads account
// names without a difference of ASCII case, and so does this.
func allowed(m mail, bot string, owners []string) bool {
	return m.account != "" && m.id != "" && same(m.to, bot) && slices.ContainsFunc(owners, func(o string) bool { return same(o, m.account) })
}

func same(a, b string) bool { return lower(a) == lower(b) }

func lower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// An inbox handles each message one time. After a new connection, live messages can
// come before the old ones of the history. So floor stays where it is until settle.
type inbox struct {
	floor, newest time.Time
	known         map[string]time.Time
}

// overlap is asked for again each time, because two messages can have the same time.
const overlap = time.Minute

func (i *inbox) since() string { return "timestamp=" + i.floor.UTC().Format(timeForm) }

// add says if the message is new.
func (i *inbox) add(m mail) bool {
	if _, old := i.known[m.id]; old || m.id == "" || m.time.Before(i.floor) {
		return false
	}
	if i.known == nil {
		i.known = map[string]time.Time{}
	}
	i.known[m.id] = m.time
	if m.time.After(i.newest) {
		i.newest = m.time
	}
	return true
}

// settle is for the moment when the whole history was read: what is older than the
// overlap cannot come again.
func (i *inbox) settle() {
	if floor := i.newest.Add(-overlap); floor.After(i.floor) {
		i.floor = floor
	}
	for id, at := range i.known {
		if at.Before(i.floor) {
			delete(i.known, id)
		}
	}
}
