package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"

	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
	"github.com/cortexobscura/orca-bridges/irc/internal/split"
)

// Send writes one message to an owner or to a channel, and returns nil when the server took it: it
// answered with the message itself, and with an id. ref is on the message, so that
// Find knows it again. The caller must not send two at once.
func (c *Client) Send(ctx context.Context, owner, ref string, pieces []split.Piece) error {
	s := c.session()
	if s == nil {
		return ErrOffline
	}
	if mail.IsChannel(owner) && !s.in(owner) {
		return ErrAway // The server would refuse it, or a channel of that name is another one now.
	}
	for _, p := range pieces {
		// the last look before the wire: with one of these, a text would be a command.
		if strings.ContainsAny(p.Text, "\r\n\x00") {
			return fmt.Errorf("%w: a line has a line end", ErrRefused)
		}
	}
	tags := map[string]string{mail.RefTag: ref}
	b, err := s.labeled(ctx, s.failed, func(got ircevent.LabelCallback) error {
		if len(pieces) == 1 {
			return s.conn.SendWithLabel(got, tags, "PRIVMSG", owner, pieces[0].Text)
		}
		return s.conn.SendBatchWithLabel(got, mail.Lines(owner, pieces), tags, mail.Multiline, owner)
	})
	if err != nil {
		return err
	}
	return taken(b, owner, ref)
}

// taken reads the answer to a message.
func taken(b *ircevent.Batch, owner, ref string) error {
	for _, m := range mail.All(b) {
		if m.ID != "" && m.Ref == ref && mail.Same(m.To, owner) {
			return nil
		}
	}
	err := ErrUnknown
	each(b, func(m ircmsg.Message) {
		switch {
		case m.Command == "401":
			err = ErrAway
		case m.Command == "FAIL" || len(m.Command) == 3 && (m.Command[0] == '4' || m.Command[0] == '5'):
			err = fmt.Errorf("%w: code %s", ErrRefused, m.Command)
		}
	})
	return err
}

// Page is a part of the history with an owner.
type Page struct {
	// Mails are the messages of the owner, and not those of others or of the bot.
	Mails []mail.Mail
	// Next is where the next page starts, or "" after the last one.
	Next string
	own  []mail.Mail
}

// After reads the history with an owner from a place on, which is from mail.Timestamp
// or from the page before.
func (c *Client) After(ctx context.Context, owner, from string) (Page, error) {
	s := c.session()
	if s == nil {
		return Page{}, ErrOffline
	}
	b, err := s.ask(ctx, "CHATHISTORY", "AFTER", owner, from, fmt.Sprint(s.page))
	if err != nil {
		return Page{}, err
	}
	list := history(b)
	if list == nil {
		return Page{}, fmt.Errorf("%w: no history", ErrRefused)
	}
	var p Page
	for _, m := range mail.All(list) {
		if mail.Same(m.Account, c.cfg.Account) {
			p.own = append(p.own, m)
		} else if by, _ := mail.Gate(m, c.cfg.Account, []string{owner}); by != "" {
			m.Account = by
			p.Mails = append(p.Mails, m)
		}
	}
	if len(list.Items) >= s.page {
		p.Next = next(list.Items)
	}
	return p, nil
}

// history finds the list in the answer.
func history(b *ircevent.Batch) *ircevent.Batch {
	if b.Command == "BATCH" && len(b.Params) > 1 && b.Params[1] == "chathistory" {
		return b
	}
	for _, one := range b.Items {
		if found := history(one); found != nil {
			return found
		}
	}
	return nil
}

// next is the place after a full page. It is a time, because a server that forgot an
// id gives an empty list and no error. The page after a time leaves out the whole
// millisecond, so it starts one before the last message. Only when all have the same
// time is it an id.
func next(items []*ircevent.Batch) string {
	at := func(b *ircevent.Batch) time.Time {
		_, text := b.GetTag("time")
		t, _ := time.Parse(mail.TimeForm, text)
		return t
	}
	first, last := at(items[0]), at(items[len(items)-1])
	if last.After(first) {
		return mail.Timestamp(last.Add(-time.Millisecond))
	}
	_, id := items[len(items)-1].GetTag("msgid")
	if id == "" {
		return ""
	}
	return "msgid=" + id
}

// Find looks in the history for a message of the bot. When the server gives the same
// pages again and again, or the search takes too long, that is an error, because nobody
// knows what the rest has.
func (c *Client) Find(ctx context.Context, owner, ref string, since time.Time) (bool, error) {
	limited, cancel := context.WithTimeout(ctx, c.search)
	defer cancel()
	asked := map[string]bool{}
	for from := mail.Timestamp(since); from != ""; {
		if asked[from] {
			return false, fmt.Errorf("%w: it gives the same pages of the history again", ErrRefused)
		}
		asked[from] = true
		p, err := c.After(limited, owner, from)
		if err != nil && limited.Err() != nil && ctx.Err() == nil {
			return false, fmt.Errorf("%w: the search in the history takes too long", ErrRefused)
		}
		if err != nil {
			return false, err
		}
		for _, m := range p.own {
			if m.Ref == ref && m.ID != "" {
				return true, nil
			}
		}
		from = p.Next
	}
	return false, nil
}
