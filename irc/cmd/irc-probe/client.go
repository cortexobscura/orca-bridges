package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"
)

const password = "throwaway"

// A client is a person, a stranger or the bot. It keeps all that it gets.
type client struct {
	*ircevent.Connection
	ctx  context.Context // of the proof
	wire *wire

	lock  sync.Mutex
	lines []string
	box   []mail
	news  chan struct{} // closed and made again at each change
}

type options struct {
	account  string // logs in with this one, and with no account when it is empty
	password string
	caps     []string // needed, when it is nil
	timeout  time.Duration
	alive    time.Duration
	filter   bool // takes account-tag away from the server
}

// client makes a client that is not connected yet.
func (l *lab) client(s *server, nick string, o options) *client {
	c := &client{ctx: l.ctx, news: make(chan struct{})}
	if o.caps == nil {
		o.caps = slices.DeleteFunc(slices.Clone(needed), func(n string) bool { return n == "sasl" })
	}
	if o.timeout == 0 {
		o.timeout, o.alive = 20*time.Second, 20*time.Second
	}
	secure := &tls.Config{RootCAs: s.pin, MinVersion: tls.VersionTLS12, ServerName: "127.0.0.1"}
	c.Connection = &ircevent.Connection{
		Server: s.address, Nick: nick, RequestCaps: o.caps, UseTLS: !o.filter, TLSConfig: secure,
		Timeout: o.timeout, KeepAlive: o.alive, ReconnectFreq: 100 * time.Millisecond, FetchUserHost: true,
		Log: log.New(io.Discard, "", 0),
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			plain, err := (&net.Dialer{}).DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			c.wire = newWire(plain)
			if !o.filter {
				return c.wire, nil
			}
			return newFilter(tls.Client(c.wire, secure)), nil
		},
	}
	if o.account != "" {
		c.SASLLogin, c.SASLPassword = o.account, password
		if o.password != "" {
			c.SASLPassword = o.password
		}
	}
	c.AddRawCallback(func(line string, _ ircmsg.Message, _ error) {
		c.change(func() { c.lines = append(c.lines, line) })
	})
	c.AddCallback("PRIVMSG", func(m ircmsg.Message) { c.got(mails(&ircevent.Batch{Message: m})) })
	c.AddBatchCallback(func(b *ircevent.Batch) bool {
		if len(b.Params) < 2 || b.Params[1] != multiline {
			return false
		}
		c.got(mails(b))
		return true
	})
	l.later(func() { c.Reconnect(); c.wire.bury() })
	return c
}

// join makes a client and connects it.
func (l *lab) join(s *server, nick string, o options) (*client, error) {
	c := l.client(s, nick, o)
	if err := c.Connect(); err != nil {
		return nil, fmt.Errorf("%s cannot connect: %w", nick, err)
	}
	return c, nil
}

// register makes an account, and gives a client that is logged in to it.
func (l *lab) register(s *server, name string) (*client, error) {
	c, err := l.join(s, name, options{})
	if err != nil {
		return nil, err
	}
	answer, err := c.ask("REGISTER", "*", "*", password)
	if err == nil && !strings.Contains(answer, "REGISTER SUCCESS") {
		err = errors.New(answer)
	}
	return c, err
}

// bot makes the account of the bot, which stays on the server also when no client
// of it is connected. It gives a client that is logged in.
func (l *lab) bot(s *server) (*client, error) {
	c, err := l.register(s, "bot")
	if err != nil {
		return nil, err
	}
	return c, c.alwaysOn()
}

func (c *client) alwaysOn() error {
	answer, err := c.ask("NS", "SET", "always-on", "true")
	if err == nil && !strings.Contains(answer, "always-on") {
		err = errors.New(answer)
	}
	return err
}

// ask gives the lines that the server answers to a command.
func (c *client) ask(command string, params ...string) (string, error) {
	b, err := c.answer(command, params...)
	return flat(b), err
}

func (c *client) answer(command string, params ...string) (*ircevent.Batch, error) {
	return c.labeled(func(got func(*ircevent.Batch)) error { return c.SendWithLabel(got, nil, command, params...) })
}

// labeled sends a command and waits for its answer. GetLabeledResponse of irc-go
// has no limit of its own: on a connection that has ended, without Loop, it waits
// for ever.
func (c *client) labeled(send func(func(*ircevent.Batch)) error) (*ircevent.Batch, error) {
	answer := make(chan *ircevent.Batch, 1)
	if err := send(func(b *ircevent.Batch) { answer <- b }); err != nil {
		return nil, err
	}
	select {
	case b := <-answer:
		if b == nil {
			return nil, ircevent.NoLabeledResponse
		}
		return b, nil
	case <-time.After(30 * time.Second):
		return nil, errors.New("no answer with this label")
	case <-c.ctx.Done():
		return nil, c.ctx.Err()
	}
}

func flat(b *ircevent.Batch) string {
	if b == nil {
		return ""
	}
	var all []string
	if b.Command != "BATCH" {
		all = append(all, b.Command+" "+strings.Join(b.Params, " "))
	}
	for _, one := range b.Items {
		all = append(all, flat(one))
	}
	return strings.Join(all, "\n")
}

// say sends one message, and gives what the server says about it. When it took the
// message, this is the message itself.
func (c *client) say(target, text string) (string, error) { return c.ask("PRIVMSG", target, text) }

// tell is say for a message that the server must take.
func (c *client) tell(target, text string) error {
	return taken(c.answer("PRIVMSG", target, text))
}

// tellLines sends one message of many lines.
func (c *client) tellLines(target string, pieces []piece) error {
	return taken(c.labeled(func(got func(*ircevent.Batch)) error {
		return c.SendBatchWithLabel(got, messagesOf(target, pieces), nil, multiline, target)
	}))
}

// taken says if the answer to a message is the message itself, with an id. Without
// an id, nobody could find it in the history.
func taken(b *ircevent.Batch, err error) error {
	all := mails(b)
	return first(err, expect(len(all) > 0 && !slices.ContainsFunc(all, func(m mail) bool { return m.id == "" }), "the server does not take the message: %s", flat(b)))
}

// history gives the messages with this nick.
func (c *client) history(which, with string, params ...string) ([]mail, error) {
	b, err := c.answer("CHATHISTORY", append([]string{which, with}, params...)...)
	if err == nil && b.Command == "FAIL" {
		err = errors.New(flat(b))
	}
	return mails(b), err
}

func (c *client) change(f func()) {
	c.lock.Lock()
	defer c.lock.Unlock()
	f()
	close(c.news)
	c.news = make(chan struct{})
}

func (c *client) got(all []mail) { c.change(func() { c.box = append(c.box, all...) }) }

func (c *client) inbox() []mail {
	c.lock.Lock()
	defer c.lock.Unlock()
	return slices.Clone(c.box)
}

// wait gives the first message whose text starts with this.
func (c *client) wait(ctx context.Context, text string) (m mail, err error) {
	err = c.until(ctx, "the message "+text, func() bool {
		i := slices.IndexFunc(c.box, func(m mail) bool { return strings.HasPrefix(m.text, text) })
		if i >= 0 {
			m = c.box[i]
		}
		return i >= 0
	})
	return m, err
}

func (c *client) line(ctx context.Context, part string) (line string, err error) {
	err = c.until(ctx, "the line "+part, func() bool {
		i := slices.IndexFunc(c.lines, func(s string) bool { return strings.Contains(s, part) })
		if i >= 0 {
			line = c.lines[i]
		}
		return i >= 0
	})
	return line, err
}

func (c *client) until(ctx context.Context, what string, ready func() bool) error {
	late := time.After(30 * time.Second)
	for {
		c.lock.Lock()
		ok, news := ready(), c.news
		c.lock.Unlock()
		if ok {
			return nil
		}
		select {
		case <-news:
		case <-late:
			return errors.New("this did not come: " + what)
		case <-ctx.Done():
			return fmt.Errorf("%w: this did not come: %s", ctx.Err(), what)
		}
	}
}

// leave ends the connection, and waits until the server knows it.
func (c *client) leave(ctx context.Context) error {
	c.Quit()
	for c.Connected() {
		if err := pause(ctx, 10*time.Millisecond); err != nil {
			return err
		}
	}
	return nil
}
