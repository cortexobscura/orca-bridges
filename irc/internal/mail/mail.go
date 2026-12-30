// Package mail reads the direct messages of an IRC server, and says who wrote them.
package mail

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"

	"github.com/cortexobscura/orca-bridges/irc/internal/split"
)

const (
	TimeForm  = "2006-01-02T15:04:05.000Z"
	Multiline = "draft/multiline"
	concat    = "draft/multiline-concat"
)

// Needed are the capabilities without which a bridge must not start.
var Needed = []string{
	"account-tag", "batch", "draft/chathistory", Multiline, "echo-message",
	"labeled-response", "message-tags", "sasl", "server-time",
}

// Missing names what the server did not agree to. irc-go goes on without it.
func Missing(agreed map[string]string) (names []string) {
	for _, name := range Needed {
		if _, ok := agreed[name]; !ok {
			names = append(names, name)
		}
	}
	return names
}

// A Mail is one direct message, in one part also when it came in many lines.
type Mail struct {
	Account        string // empty when the server names none
	Nick, To, Text string
	ID             string
	Time           time.Time
	// Ref is what the bridge put on its own message, to find it again.
	Ref string
}

// RefTag is a tag of a client, so ergo gives it out as it came: in the echo, to the
// other side and in the history.
const RefTag = "+kali-irc/ref"

func (m Mail) String() string {
	return fmt.Sprintf("%q from nick %q, account %q, id %q", m.Text, m.Nick, m.Account, m.ID)
}

func from(msg ircmsg.Message, text string) Mail {
	m := Mail{Nick: msg.Nick(), Text: text}
	if len(msg.Params) > 0 {
		m.To = msg.Params[0]
	}
	_, m.Account = msg.GetTag("account")
	_, m.ID = msg.GetTag("msgid")
	_, m.Ref = msg.GetTag(RefTag)
	_, at := msg.GetTag("time")
	m.Time, _ = time.Parse(TimeForm, at)
	return m
}

// All reads a message, a multiline batch or an answer to CHATHISTORY. In a
// multiline batch only the first line, BATCH, has the account, the id and the time.
func All(b *ircevent.Batch) (all []Mail) {
	switch {
	case b == nil:
	case b.Command == "PRIVMSG" && len(b.Params) > 1:
		all = []Mail{from(b.Message, b.Params[1])}
	case b.Command == "BATCH" && len(b.Params) > 2 && b.Params[1] == Multiline:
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
		m := from(b.Message, text.String())
		m.To = b.Params[2]
		all = []Mail{m}
	default:
		for _, one := range b.Items {
			all = append(all, All(one)...)
		}
	}
	return all
}

// Gate returns the owner who wrote a message to the bot, or why it does not count.
// Only the account that the server names says who wrote it. The nick must be the same,
// because an answer goes to the nick with the name of the account.
func Gate(m Mail, bot string, owners []string) (owner, reason string) {
	if !Same(m.To, bot) {
		return "", "not to the bot"
	}
	return Sender(m, owners)
}

// Sender is Gate for a message that did not go to the bot itself, so one in a channel.
// The rule for the nick is the same there: the answer names the account, and the people
// in the channel see the nick.
func Sender(m Mail, owners []string) (owner, reason string) {
	i := slices.IndexFunc(owners, func(o string) bool { return o != "" && Same(o, m.Account) })
	switch {
	case m.Account == "":
		return "", "no account"
	case i < 0:
		return "", "an account that is no owner"
	case m.ID == "":
		return "", "an owner, with no id"
	case !Same(m.Nick, m.Account):
		return "", "an owner whose nick is not the account"
	}
	return owners[i], ""
}

// IsChannel reports whether a target is a channel and not a person. No account and no
// nick can start with this character.
func IsChannel(target string) bool { return strings.HasPrefix(target, "#") }

// Same compares two names as ergo does, with no difference of ASCII case.
func Same(a, b string) bool { return Lower(a) == Lower(b) }

func Lower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// Overlap is asked for again each time, because two messages can have the same time.
const Overlap = time.Minute

// A Place is how far the history with one person was read, so that each message is
// handled one time. After a new connection, live messages can come before the old ones
// of the history. So Floor stays where it is until Settle.
type Place struct {
	Floor time.Time `json:"floor"`
	// Known has the messages since then that were handled, by their id.
	Known map[string]time.Time `json:"known,omitempty"`
}

// Since is where the history must be asked for again.
func (p *Place) Since() string { return Timestamp(p.Floor) }

// Timestamp names a time in a question for the history.
func Timestamp(t time.Time) string { return "timestamp=" + t.UTC().Format(TimeForm) }

// Add says if the message is new.
func (p *Place) Add(m Mail) bool {
	if _, old := p.Known[m.ID]; old || m.ID == "" || m.Time.Before(p.Floor) {
		return false
	}
	if p.Known == nil {
		p.Known = map[string]time.Time{}
	}
	p.Known[m.ID] = m.Time
	return true
}

// Settle is for the moment when the whole history was read: what is older than the
// overlap cannot come again. now is the time of the server. A message from its future
// must not move the floor there.
func (p *Place) Settle(now time.Time) {
	newest := time.Time{}
	for _, at := range p.Known {
		if at.After(newest) {
			newest = at
		}
	}
	if newest.After(now) {
		newest = now
	}
	p.Raise(newest.Add(-Overlap))
}

// Raise moves the floor up to a time, and forgets what is older. It never goes back.
func (p *Place) Raise(floor time.Time) {
	if floor.After(p.Floor) {
		p.Floor = floor
	}
	for id, at := range p.Known {
		if at.Before(p.Floor) {
			delete(p.Known, id)
		}
	}
}

// Trim forgets the oldest half when more than most are known, so that a place cannot
// grow for ever. It says if it forgot any. The floor goes over them, because a message
// that nobody remembers would count as new. All messages from before handled were
// handled, and the floor never goes over one that was not. It stays a millisecond
// lower, because the next read asks for what comes after the floor.
func (p *Place) Trim(most int, handled time.Time) bool {
	if len(p.Known) <= most {
		return false
	}
	n := len(p.Known)
	times := slices.SortedFunc(maps.Values(p.Known), time.Time.Compare)
	floor := times[n-most/2-1]
	if handled.Before(floor) {
		floor = handled
	}
	p.Raise(floor.Add(-time.Millisecond))
	return len(p.Known) < n
}

// Lines makes the lines of one message.
func Lines(target string, pieces []split.Piece) (lines []ircmsg.Message) {
	for _, p := range pieces {
		m := ircmsg.MakeMessage(nil, "", "PRIVMSG", target, p.Text)
		if p.Joined {
			m.SetTag(concat, "")
		}
		lines = append(lines, m)
	}
	return lines
}
