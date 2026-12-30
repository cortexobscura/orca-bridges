package lab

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

	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
	"github.com/cortexobscura/orca-bridges/irc/internal/split"
)

const Password = "throwaway"

// A Client is a person, a stranger or the bot. It keeps all that it gets.
type Client struct {
	*ircevent.Connection
	ctx  context.Context // of the proof
	Wire *wire

	Mu    sync.Mutex
	Lines []string
	Box   []mail.Mail
	news  chan struct{} // closed and made again at each change
}

type Options struct {
	Account  string // logs in with this one, and with no account when it is empty
	Password string
	Caps     []string // needed, when it is nil
	Timeout  time.Duration
	Alive    time.Duration
	Filter   bool // takes account-tag away from the server
}

// Client makes a client that is not connected yet.
func (l *Lab) Client(s *Server, nick string, o Options) *Client {
	c := &Client{ctx: l.ctx, news: make(chan struct{})}
	if o.Caps == nil {
		o.Caps = slices.DeleteFunc(slices.Clone(mail.Needed), func(n string) bool { return n == "sasl" })
	}
	if o.Timeout == 0 {
		o.Timeout, o.Alive = 20*time.Second, 20*time.Second
	}
	secure := &tls.Config{RootCAs: s.Pin, MinVersion: tls.VersionTLS12, ServerName: "127.0.0.1"}
	c.Connection = &ircevent.Connection{
		Server: s.Address, Nick: nick, RequestCaps: o.Caps, UseTLS: !o.Filter, TLSConfig: secure,
		Timeout: o.Timeout, KeepAlive: o.Alive, ReconnectFreq: 100 * time.Millisecond, FetchUserHost: true,
		Log: log.New(io.Discard, "", 0),
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			plain, err := (&net.Dialer{}).DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			c.Wire = newWire(plain)
			if !o.Filter {
				return c.Wire, nil
			}
			return newFilter(tls.Client(c.Wire, secure)), nil
		},
	}
	if o.Account != "" {
		c.SASLLogin, c.SASLPassword = o.Account, Password
		if o.Password != "" {
			c.SASLPassword = o.Password
		}
	}
	c.AddRawCallback(func(line string, _ ircmsg.Message, _ error) {
		c.change(func() { c.Lines = append(c.Lines, line) })
	})
	c.AddCallback("PRIVMSG", func(m ircmsg.Message) { c.got(mail.All(&ircevent.Batch{Message: m})) })
	c.AddBatchCallback(func(b *ircevent.Batch) bool {
		if len(b.Params) < 2 || b.Params[1] != mail.Multiline {
			return false
		}
		c.got(mail.All(b))
		return true
	})
	l.Later(func() { c.Reconnect(); c.Wire.bury() })
	return c
}

// Join makes a client and connects it.
func (l *Lab) Join(s *Server, nick string, o Options) (*Client, error) {
	c := l.Client(s, nick, o)
	if err := c.Connect(); err != nil {
		return nil, fmt.Errorf("%s cannot connect: %w", nick, err)
	}
	return c, nil
}

// Register makes an account, and gives a client that is logged in to it.
func (l *Lab) Register(s *Server, name string) (*Client, error) {
	c, err := l.Join(s, name, Options{})
	if err != nil {
		return nil, err
	}
	answer, err := c.Ask("REGISTER", "*", "*", Password)
	if err == nil && !strings.Contains(answer, "REGISTER SUCCESS") {
		err = errors.New(answer)
	}
	return c, err
}

// Bot makes the account of the bot, which stays on the server also when no client
// of it is connected. It gives a client that is logged in.
func (l *Lab) Bot(s *Server) (*Client, error) {
	c, err := l.Register(s, "bot")
	if err != nil {
		return nil, err
	}
	return c, c.AlwaysOn()
}

func (c *Client) AlwaysOn() error {
	answer, err := c.Ask("NS", "SET", "always-on", "true")
	if err == nil && !strings.Contains(answer, "always-on") {
		err = errors.New(answer)
	}
	return err
}

// Ask gives the lines that the server answers to a command.
func (c *Client) Ask(command string, params ...string) (string, error) {
	b, err := c.Answer(command, params...)
	return Flat(b), err
}

func (c *Client) Answer(command string, params ...string) (*ircevent.Batch, error) {
	return c.labeled(func(got func(*ircevent.Batch)) error { return c.SendWithLabel(got, nil, command, params...) })
}

// labeled sends a command and waits for its answer. GetLabeledResponse of irc-go
// has no limit of its own: on a connection that has ended, without Loop, it waits
// for ever.
func (c *Client) labeled(send func(func(*ircevent.Batch)) error) (*ircevent.Batch, error) {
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

func Flat(b *ircevent.Batch) string {
	if b == nil {
		return ""
	}
	var all []string
	if b.Command != "BATCH" {
		all = append(all, b.Command+" "+strings.Join(b.Params, " "))
	}
	for _, one := range b.Items {
		all = append(all, Flat(one))
	}
	return strings.Join(all, "\n")
}

// Say sends one message, and gives what the server says about it. When it took the
// message, this is the message itself.
func (c *Client) Say(target, text string) (string, error) { return c.Ask("PRIVMSG", target, text) }

// Tell is Say for a message that the server must take.
func (c *Client) Tell(target, text string) error {
	return Taken(c.Answer("PRIVMSG", target, text))
}

// TellLines sends one message of many lines.
func (c *Client) TellLines(target string, pieces []split.Piece) error {
	return Taken(c.labeled(func(got func(*ircevent.Batch)) error {
		return c.SendBatchWithLabel(got, mail.Lines(target, pieces), nil, mail.Multiline, target)
	}))
}

// Taken says if the answer to a message is the message itself, with an id. Without
// an id, nobody could find it in the history.
func Taken(b *ircevent.Batch, err error) error {
	if err != nil {
		return err
	}
	all := mail.All(b)
	if len(all) == 0 || slices.ContainsFunc(all, func(m mail.Mail) bool { return m.ID == "" }) {
		return errors.New("the server does not take the message: " + Flat(b))
	}
	return nil
}

// History gives the messages with this nick.
func (c *Client) History(which, with string, params ...string) ([]mail.Mail, error) {
	b, err := c.Answer("CHATHISTORY", append([]string{which, with}, params...)...)
	if err == nil && b.Command == "FAIL" {
		err = errors.New(Flat(b))
	}
	return mail.All(b), err
}

func (c *Client) change(f func()) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	f()
	close(c.news)
	c.news = make(chan struct{})
}

func (c *Client) got(all []mail.Mail) { c.change(func() { c.Box = append(c.Box, all...) }) }

func (c *Client) Inbox() []mail.Mail {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	return slices.Clone(c.Box)
}

// Wait gives the first message whose text starts with this.
func (c *Client) Wait(ctx context.Context, text string) (m mail.Mail, err error) {
	err = c.Until(ctx, "the message "+text, func() bool {
		i := slices.IndexFunc(c.Box, func(m mail.Mail) bool { return strings.HasPrefix(m.Text, text) })
		if i >= 0 {
			m = c.Box[i]
		}
		return i >= 0
	})
	return m, err
}

func (c *Client) Line(ctx context.Context, part string) (line string, err error) {
	err = c.Until(ctx, "the line "+part, func() bool {
		i := slices.IndexFunc(c.Lines, func(s string) bool { return strings.Contains(s, part) })
		if i >= 0 {
			line = c.Lines[i]
		}
		return i >= 0
	})
	return line, err
}

func (c *Client) Until(ctx context.Context, what string, ready func() bool) error {
	late := time.After(30 * time.Second)
	for {
		c.Mu.Lock()
		ok, news := ready(), c.news
		c.Mu.Unlock()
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

// Leave ends the connection, and waits until the server knows it.
func (c *Client) Leave(ctx context.Context) error {
	c.Quit()
	for c.Connected() {
		if err := Pause(ctx, 10*time.Millisecond); err != nil {
			return err
		}
	}
	return nil
}

// SeesGone waits until the server has no client with this nick any more. The end of a
// connection comes to the client first, and the server can still take messages for it.
func (c *Client) SeesGone(ctx context.Context, nick string) error {
	for range 500 {
		answer, err := c.Ask("ISON", nick)
		if err != nil {
			return err
		}
		if !strings.Contains(strings.ToLower(answer), strings.ToLower(nick)) {
			return nil
		}
		if err := Pause(ctx, 20*time.Millisecond); err != nil {
			return err
		}
	}
	return errors.New(nick + " is still there")
}
