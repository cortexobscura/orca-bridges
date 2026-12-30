package chat

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"

	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
	"github.com/cortexobscura/orca-bridges/irc/internal/split"
)

// session is one connection. The functions that irc-go calls run one after the other,
// and must not wait.
type session struct {
	client *Client
	conn   *ircevent.Connection
	limits split.Limits
	page   int
	// failed gets a FAIL that has no label, which is about the message on its way.
	failed chan string
	gone   chan struct{}

	mu    sync.Mutex
	raw   net.Conn
	cause error
	ended bool
	// early has the messages that came before all checks were done.
	early   []Event
	checked bool
	start   string
	naks    []string
	// inside has the channels that the bot is in, by their name in lower case, with the
	// time of the server when it came in. What is older there is no question.
	inside map[string]time.Time
}

// end closes the connection, and keeps the first reason.
func (s *session) end(why error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ended, s.cause = true, why
	if s.raw != nil {
		_ = s.raw.Close()
	}
	close(s.gone)
}

func (s *session) why() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cause
}

// leave says goodbye. The server then ends the connection.
func (s *session) leave() {
	s.conn.Quit()
	select {
	case <-s.gone:
	case <-time.After(2 * time.Second):
	}
	s.end(context.Canceled)
}

// dial opens the connection below TLS.
func (s *session) dial(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	if tcp, ok := c.(*net.TCPConn); ok {
		// After Close, the system must not go on with what the server did not get yet.
		// The bridge looks if it arrived, and an answer that comes after that look would
		// come two times.
		_ = tcp.SetLinger(0)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		_ = c.Close()
		return nil, s.cause
	}
	s.raw = c
	return c, nil
}

// connect gives a session that can be used: with the login, all that the bridge needs,
// and the settings of the bot.
func (c *Client) connect(ctx context.Context) (*session, error) {
	s := &session{client: c, failed: make(chan string, 1), gone: make(chan struct{}), inside: map[string]time.Time{}}
	stop := context.AfterFunc(ctx, func() { s.end(ctx.Err()) })
	defer stop()
	s.conn = &ircevent.Connection{
		Server: c.cfg.Server, Nick: c.cfg.Account, User: "bridge", RealName: "kali-irc",
		SASLLogin: c.cfg.Account, SASLPassword: c.cfg.Password,
		RequestCaps: slices.Clone(mail.Needed),
		UseTLS:      true, TLSConfig: &tls.Config{RootCAs: c.cfg.Roots, MinVersion: tls.VersionTLS12},
		DialContext: s.dial, Timeout: c.patience, KeepAlive: c.alive, FetchUserHost: true,
		QuitMessage: "bye", AllowPanic: true, // a lost message must not hide behind it
		Log: log.New(io.Discard, "", 0), // it has texts of messages
	}
	s.listen()
	err := s.conn.Connect()
	if err == nil {
		err = s.check(ctx)
	} else {
		err = s.failure(err)
	}
	if err != nil {
		s.end(err)
		return nil, err
	}
	return s, nil
}

// failure finds the reason of a failed Connect. No text of the server is in it,
// because that could repeat what the bridge sent.
func (s *session) failure(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.naks) > 0 {
		return missing(s.naks)
	}
	if s.cause != nil {
		return s.cause
	}
	if errors.Is(err, ircevent.SASLFailed) {
		return missing([]string{"sasl"})
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return fmt.Errorf("the certificate of the server is not trusted, and no password was sent: %w", err)
	}
	return err
}

func (s *session) listen() {
	c := s.client
	// ergo also ends a login with one of the last three, and irc-go would wait then.
	for code, why := range map[string]string{
		"902": "the account is locked", "904": "the account or the password is wrong",
		"905": "the password is too long", "906": "the server stopped it", "908": "the server does not take a password",
	} {
		s.conn.AddCallback(code, func(ircmsg.Message) {
			s.end(fmt.Errorf("%w of the account %s: %s (code %s)", ErrLogin, c.cfg.Account, why, code))
		})
	}
	// without the login the bot is nobody. the next login decides if there is one.
	s.conn.AddCallback("901", func(ircmsg.Message) { s.end(errors.New("the server logged the bot out")) })
	s.conn.AddCallback("CAP", s.capability)
	s.conn.AddCallback("003", func(m ircmsg.Message) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(m.Params) > 1 {
			s.start = c.words(m.Params[len(m.Params)-1])
		}
		if _, at := m.GetTag("time"); at != "" {
			if t, err := time.Parse(mail.TimeForm, at); err == nil {
				c.mu.Lock()
				c.skew = time.Until(t)
				c.mu.Unlock()
			}
		}
	})
	s.conn.AddCallback("730", func(m ircmsg.Message) { s.got(c.back(m)...) })
	s.conn.AddCallback("FAIL", func(m ircmsg.Message) {
		if len(m.Params) > 1 && (m.Params[0] == "BATCH" || m.Params[0] == "PRIVMSG") {
			select {
			case s.failed <- c.words(m.Params[1]):
			default:
			}
		}
	})
	s.conn.AddCallback("NICK", func(m ircmsg.Message) {
		if mail.Same(m.Nick(), c.cfg.Account) && len(m.Params) > 0 && !mail.Same(m.Params[0], c.cfg.Account) {
			s.end(errors.New("the server took the nick of the bot away"))
		}
	})
	s.conn.AddCallback("ERROR", func(m ircmsg.Message) {
		s.end(errors.New("the server ended the connection: " + c.words(strings.Join(m.Params, " "))))
	})
	// an always-on bot is still in its channels, and the server says so at each login.
	s.conn.AddCallback("JOIN", func(m ircmsg.Message) { s.entered(m) })
	s.conn.AddCallback("PART", func(m ircmsg.Message) {
		if len(m.Params) > 0 && mail.Same(m.Nick(), c.cfg.Account) {
			s.thrown(m.Params[0], "the bot was taken out of a channel")
		}
	})
	s.conn.AddCallback("KICK", func(m ircmsg.Message) {
		if len(m.Params) > 1 && mail.Same(m.Params[1], c.cfg.Account) {
			s.thrown(m.Params[0], "the bot was kicked out of a channel")
		}
	})
	s.conn.AddCallback("PRIVMSG", func(m ircmsg.Message) { s.live(&ircevent.Batch{Message: m}) })
	s.conn.AddBatchCallback(func(b *ircevent.Batch) bool {
		if len(b.Params) > 1 && b.Params[1] == mail.Multiline {
			s.live(b)
		}
		return true // each line alone would be a line of nobody
	})
	s.conn.AddRawCallback(func(_ string, _ ircmsg.Message, err error) {
		if err != nil {
			c.log.Warn("a line of the server cannot be read")
			s.got(Event{Lost: true})
		}
	})
	s.conn.AddDisconnectCallback(func(ircmsg.Message) { s.end(errors.New("the connection ended")) })
}

// capability notes what the server refuses, or takes away later.
func (s *session) capability(m ircmsg.Message) {
	if len(m.Params) < 3 || m.Params[1] != "NAK" && m.Params[1] != "DEL" {
		return
	}
	for _, name := range strings.Fields(m.Params[2]) {
		name, _, _ = strings.Cut(name, "=")
		if !slices.Contains(mail.Needed, name) {
			continue
		}
		if m.Params[1] == "DEL" {
			s.end(fmt.Errorf("the server took %s away", name))
			return
		}
		s.mu.Lock()
		s.naks = append(s.naks, name)
		s.mu.Unlock()
	}
}

// live takes a message that came by itself.
func (s *session) live(b *ircevent.Batch) {
	for _, m := range mail.All(b) {
		if mail.Same(m.Account, s.client.cfg.Account) {
			continue // a copy from another session of the bot
		}
		if name := s.client.channel(m.To); name != "" {
			s.heard(m, name)
			continue
		}
		owner, reason := mail.Gate(m, s.client.cfg.Account, s.client.cfg.Owners)
		if owner == "" {
			s.client.refuse(reason)
			continue
		}
		m.Account = owner
		s.got(Event{Mail: &m})
	}
}

// got passes an event on. Before the checks nobody knows if the server can be
// believed, so until then it waits. After the end nothing passes, because the next
// connection reads it from the history, and it must not come after that.
func (s *session) got(all ...Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	if !s.checked {
		s.early = append(s.early, all...)
		return
	}
	s.client.tell(all...)
}

// back finds owners in the line that says who is online.
func (c *Client) back(m ircmsg.Message) (all []Event) {
	if m.Command != "730" || len(m.Params) < 2 {
		return nil
	}
	for _, who := range strings.Split(m.Params[1], ",") {
		nick, _, _ := strings.Cut(who, "!")
		for _, o := range c.cfg.Owners {
			if mail.Same(o, nick) {
				all = append(all, Event{Back: o})
			}
		}
	}
	return all
}

// check looks if the server has all, sets what the bot needs, and only then lets the
// messages through.
func (s *session) check(ctx context.Context) error {
	c := s.client
	caps := s.conn.AcknowledgedCaps()
	if names := mail.Missing(caps); len(names) > 0 {
		return missing(names)
	}
	var err error
	if s.limits, err = limitsOf(caps[mail.Multiline]); err != nil {
		return err
	}
	s.page = c.page
	if n, err := strconv.Atoi(cmp.Or(s.conn.ISupport()["CHATHISTORY"], s.conn.ISupport()["draft/CHATHISTORY"])); err == nil && n > 0 {
		s.page = min(s.page, n)
	}
	if nick := s.conn.CurrentNick(); !mail.Same(nick, c.cfg.Account) {
		return errors.New("the bot did not get the nick of its account. somebody else can have it, or the server gives other nicks")
	}
	info, err := s.settings(ctx)
	if err != nil {
		return err
	}
	online, err := s.ask(ctx, "MONITOR", "+", strings.Join(c.cfg.Owners, ","))
	if err != nil {
		return err
	}
	events := []Event{{Online: &info}}
	each(online, func(m ircmsg.Message) { events = append(events, c.back(m)...) })
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return s.cause
	}
	c.use(s)
	c.log.Info("connected", "always_on", info.AlwaysOn, "only_with_login", info.Closed, "history", cmp.Or(info.History, "unknown"))
	c.tell(append(events, s.early...)...)
	s.early, s.checked = nil, true
	return nil
}

// settings makes the bot stay on the server while the bridge is away, and closes it for
// clients with no login. Then it asks the server if that is so.
func (s *session) settings(ctx context.Context) (Info, error) {
	account := s.client.cfg.Account
	info := Info{Start: s.start}
	for _, one := range [][]string{{"PERSISTENCE", "SET", "ON"}, {"MODE", account, "+R"}} {
		if _, err := s.ask(ctx, one[0], one[1:]...); err != nil {
			return info, err
		}
	}
	for _, one := range []struct {
		words []string
		read  func(ircmsg.Message)
	}{
		{[]string{"PERSISTENCE", "GET"}, func(m ircmsg.Message) {
			if n := len(m.Params); m.Command == "PERSISTENCE" && n > 2 && m.Params[0] == "STATUS" {
				info.AlwaysOn = m.Params[n-1] == "ON" // the setting that counts, after the wish
			}
		}},
		{[]string{"MODE", account}, func(m ircmsg.Message) {
			if m.Command == "221" && len(m.Params) > 1 {
				info.Closed = strings.HasPrefix(m.Params[1], "+") && strings.Contains(m.Params[1], "R")
			}
		}},
		{[]string{"NS", "GET", "dm-history"}, func(m ircmsg.Message) {
			if m.Command != "NOTICE" || len(m.Params) < 2 {
				return
			}
			// the last line has the setting that counts. ergo translates the text before
			// this word, and not the word.
			_, word, _ := strings.Cut(m.Params[1], ": ")
			if slices.Contains([]string{OnDisk, InMemory, NoHistory}, word) {
				info.History = word
			}
		}},
	} {
		b, err := s.ask(ctx, one.words[0], one.words[1:]...)
		if err != nil {
			return info, err
		}
		each(b, one.read)
	}
	return info, nil
}

// limitsOf reads the value of the capability for messages with many lines.
func limitsOf(value string) (split.Limits, error) {
	l := split.Limits{Lines: maxLines}
	for _, one := range strings.Split(value, ",") {
		name, text, _ := strings.Cut(one, "=")
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 {
			continue
		}
		switch name {
		case "max-bytes":
			l.Bytes = min(n, maxBytes)
		case "max-lines":
			l.Lines = min(n, maxLines)
		}
	}
	if l.Bytes == 0 {
		return l, missing([]string{mail.Multiline + " with max-bytes"})
	}
	return l, nil
}

// each calls f for a line and all lines in it.
func each(b *ircevent.Batch, f func(ircmsg.Message)) {
	if b == nil {
		return
	}
	f(b.Message)
	for _, one := range b.Items {
		each(one, f)
	}
}

// ask sends a command and waits for its answer.
func (s *session) ask(ctx context.Context, command string, params ...string) (*ircevent.Batch, error) {
	return s.labeled(ctx, nil, func(got ircevent.LabelCallback) error {
		return s.conn.SendWithLabel(got, nil, command, params...)
	})
}

// labeled waits for the answer with the label of what send sends, or for a no with no
// label. ErrOffline is only for what surely did not go out.
func (s *session) labeled(ctx context.Context, failed <-chan string, send func(ircevent.LabelCallback) error) (*ircevent.Batch, error) {
	answer := make(chan *ircevent.Batch, 1)
	if err := send(func(b *ircevent.Batch) { answer <- b }); errors.Is(err, ircevent.ClientDisconnected) {
		return nil, ErrOffline
	} else if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRefused, err)
	}
	late := time.NewTimer(s.client.patience)
	defer late.Stop()
	select {
	case b := <-answer:
		if b == nil {
			return nil, ErrUnknown
		}
		return b, nil
	case code := <-failed:
		// more of them can follow, for the other lines. they must not count for the next
		// message, so that one gets a new connection.
		err := fmt.Errorf("%w: %s", ErrRefused, code)
		s.end(err)
		return nil, err
	case <-s.gone:
		return nil, ErrUnknown
	case <-late.C:
		return nil, ErrUnknown
	case <-ctx.Done():
		return nil, ErrUnknown
	}
}
