// Package chat is the connection of a bridge to an ergo server. It logs in, keeps the
// connection, and says which direct messages an owner wrote.
package chat

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
	"github.com/cortexobscura/orca-bridges/irc/internal/split"
)

// Config is what the connection needs.
type Config struct {
	Server string
	// Roots are the only certificates to trust, or nil for those of the system.
	Roots             *x509.CertPool
	Account, Password string
	// Owners are the only accounts whose messages count.
	Owners []string
	// Channels are the channels to be in. With none, the bot joins nothing.
	Channels []string
	// For says if a text in a channel speaks to the bot. All other text of a channel
	// stays in this package: no event has it, and no line of the log.
	For func(text string) bool
}

// These errors need the operator, and a new try cannot repair them.
var (
	ErrLogin   = errors.New("the server refused the login")
	ErrMissing = errors.New("the server does not have what the bridge needs")
)

// What can become of a message or of a question to the server.
var (
	// ErrOffline is before the server got anything.
	ErrOffline = errors.New("not connected")
	// ErrUnknown means that the server can have it.
	ErrUnknown = errors.New("the server gave no answer")
	// ErrAway means that nobody has the nick, and that nothing was kept.
	ErrAway = errors.New("the owner is away")
	// ErrRefused is a clear no.
	ErrRefused = errors.New("the server refused it")
)

// Info is what the server says about itself and about the bot.
type Info struct {
	// Start is the time when the server started, as it writes it.
	Start string `json:"start,omitempty"`
	// History is how it keeps direct messages: OnDisk, InMemory, NoHistory, or "" when
	// it does not say.
	History  string `json:"history,omitempty"`
	AlwaysOn bool   `json:"always_on"`
	// Closed is true when only clients with a login can write to the bot.
	Closed bool `json:"closed"`
}

// The words of ergo for its history of direct messages.
const (
	OnDisk    = "persistent"
	InMemory  = "ephemeral"
	NoHistory = "disabled"
)

// Event is one thing that happened. Exactly one of its fields is set.
type Event struct {
	// Mail is a new message, and its Account is the owner who wrote it.
	Mail *mail.Mail
	// Online starts a connection, and Offline ends it.
	Online  *Info
	Offline error
	// Asked is a message of an owner in a channel that speaks to the bot. Its Account is
	// the owner, and its To is the channel as the configuration names it.
	Asked *mail.Mail
	// Back is an owner who is there now, or a channel that the bot is in now.
	Back string
	// Lost means that a line could not be read, so the history must be read again.
	Lost bool
}

// Client is the connection. Only Run opens one.
type Client struct {
	cfg Config
	log *slog.Logger

	// Times, which tests make short.
	patience, alive     time.Duration
	retryMin, retryMax  time.Duration
	steady, tick, slept time.Duration
	search              time.Duration
	joinMin, joinMax    time.Duration
	calm                time.Duration
	page                int

	mu     sync.Mutex
	now    *session // with a login and all checks, or nil
	events []Event
	news   chan struct{}
	skew   time.Duration
	quiet  quiet
	// doors has what the last tries to be in a channel gave, by its name in lower case.
	// It outlives a connection, so that a new one does not try sooner.
	doors map[string]*door
}

const (
	// The largest message needs about 6 seconds, and the ping waits behind it. A dead
	// connection is seen after alive and patience together, at most.
	patience = 30 * time.Second
	alive    = time.Minute

	retryMin = time.Second
	retryMax = 2 * time.Minute
	// steady is how long a connection holds before the wait starts at its least again.
	steady = time.Minute
	// slept is the time that a sleep of the computer must have to end the connection.
	slept = 30 * time.Second
	// search is the most time to look for one message in the history.
	search = 2 * time.Minute

	// Ergo takes no more by default. A server that allows more gets no more, so that
	// the ping can count on this.
	maxBytes = 4096
	maxLines = 100
	maxPage  = 50

	// joinMin is the wait after the first join that failed, and after a kick. Each
	// failure after it makes the wait two times as long, up to joinMax.
	joinMin = time.Minute
	joinMax = time.Hour
	// calm is how long the bot must be in a channel before a kick counts as the first.
	calm = 10 * time.Minute
)

// New prepares a connection.
func New(c Config, log *slog.Logger) *Client {
	return &Client{cfg: c, log: log, news: make(chan struct{}, 1), doors: map[string]*door{},
		joinMin: joinMin, joinMax: joinMax, calm: calm,
		patience: patience, alive: alive, retryMin: retryMin, retryMax: retryMax, steady: steady, tick: 5 * time.Second, slept: slept, search: search, page: maxPage}
}

// News gets a value when Take has something.
func (c *Client) News() <-chan struct{} { return c.news }

// Take returns the events since the last call, in order.
func (c *Client) Take() []Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	all := c.events
	c.events = nil
	return all
}

func (c *Client) tell(all ...Event) {
	if len(all) == 0 {
		return
	}
	c.mu.Lock()
	c.events = append(c.events, all...)
	c.mu.Unlock()
	select {
	case c.news <- struct{}{}:
	default:
	}
}

// Now is the present time by the clock of the server, as far as it is known.
func (c *Client) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Round(0).Add(c.skew)
}

// session is the present connection, or nil. After its end nothing may go out on it.
func (c *Client) session() *session {
	c.mu.Lock()
	s := c.now
	c.mu.Unlock()
	if s == nil || s.why() != nil {
		return nil // Run hears of the end a moment later.
	}
	return s
}

func (c *Client) use(s *session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = s
}

// Run keeps a connection until ctx ends, or until an error that needs the operator.
// The loop of irc-go goes on after a failed login, so this has its own.
func (c *Client) Run(ctx context.Context) error {
	for fails := 0; ; fails++ {
		s, err := c.connect(ctx)
		if err == nil {
			began := time.Now()
			var rooms sync.WaitGroup
			rooms.Go(func() { c.attend(ctx, s) })
			err = c.hold(ctx, s)
			rooms.Wait()
			c.use(nil)
			if time.Since(began) >= c.steady || errors.Is(err, errSlept) {
				fails = 0
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, ErrLogin) || errors.Is(err, ErrMissing) {
			return err
		}
		wait := c.backoff(fails)
		c.log.Warn("not connected", "error", err, "retry_in", wait.Round(time.Millisecond))
		c.tell(Event{Offline: err})
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// backoff grows up to a limit. Half of it is by chance, so that not all clients of a
// server come back at the same moment.
func (c *Client) backoff(fails int) time.Duration {
	d := min(c.retryMin<<min(fails, 16), c.retryMax)
	return d/2 + rand.N(d/2+1) // #nosec G404 -- a wait is no secret
}

var errSlept = errors.New("the computer slept")

// hold waits for the end of a connection. After a sleep the server can have ended it
// long ago, and only a ping would show that. The monotonic clock of a Mac stops in a
// sleep, and the other one does not.
func (c *Client) hold(ctx context.Context, s *session) error {
	tick := time.NewTicker(c.tick)
	defer tick.Stop()
	for last := time.Now(); ; {
		select {
		case <-ctx.Done():
			s.leave()
			return ctx.Err()
		case <-s.gone:
			return s.why()
		case <-tick.C:
			now := time.Now()
			if jumped(now.Round(0).Sub(last.Round(0)), now.Sub(last), c.slept) {
				s.end(errSlept)
			}
			last = now
		}
	}
}

// jumped compares the time on the wall with the time in which the computer ran.
func jumped(wall, running, most time.Duration) bool { return wall-running > most }

// quiet keeps strangers from filling the log.
type quiet struct {
	since time.Time
	lines int
}

const quietLines = 10 // each minute

// say reports whether there is room for a line, and if it is the last one.
func (q *quiet) say(now time.Time) (ok, last bool) {
	if now.Sub(q.since) >= time.Minute {
		*q = quiet{since: now}
	}
	q.lines++
	return q.lines <= quietLines, q.lines == quietLines
}

// refuse writes one line about a message that does not count. It has no text and no
// name, because a stranger can choose both.
func (c *Client) refuse(reason string) {
	c.mu.Lock()
	ok, last := c.quiet.say(time.Now())
	c.mu.Unlock()
	if ok {
		c.log.Info("a message is dropped", "from", reason, "more_are_not_logged_for_a_minute", last)
	}
}

// words makes a text of the server safe for the log.
func (c *Client) words(text string) string {
	if c.cfg.Password != "" {
		text = strings.ReplaceAll(text, c.cfg.Password, secret.Removed)
	}
	text = strings.ToValidUTF8(strings.ReplaceAll(secret.Clean(text), "\n", " "), "")
	if len(text) > 200 {
		text = strings.ToValidUTF8(text[:200], "") + "..."
	}
	return text
}

// Limits are what one message to an owner or to a channel can have.
func (c *Client) Limits(owner string) (split.Limits, error) {
	s := c.session()
	if s == nil {
		return split.Limits{}, ErrOffline
	}
	l := s.limits
	l.Line = s.conn.MaxMessageLength(owner)
	return l, nil
}

func missing(names []string) error {
	return fmt.Errorf("%w: %s", ErrMissing, strings.Join(names, ", "))
}
