package chat

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/ergochat/irc-go/ircmsg"

	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
)

// The channels. The bot is in those of the configuration and in no other. Nothing
// here can end the connection: when a channel does not let the bot in, the direct
// messages go on.

// door is what the tries to be in one channel gave.
type door struct {
	// fails counts the joins that failed and the kicks, since the bot last stayed.
	fails int
	// after is when the next join can go out. since is when the bot came in, or zero
	// when it is not in.
	after, since time.Time
}

// refusals says in words why a join failed. The text of the server is not used, because
// people can write parts of it.
var refusals = map[string]string{
	"403": "the server has no such channel",
	"405": "the bot is in too many channels",
	"471": "the channel is full",
	"473": "the channel is only for invited people",
	"474": "the bot is banned from the channel",
	"475": "the channel needs a key",
	"476": "the server does not take the name of the channel",
	"477": "the channel is only for some accounts",
	"479": "the server does not take the name of the channel",
}

// channel gives the name that the configuration has for a channel, or "".
func (c *Client) channel(name string) string {
	if !mail.IsChannel(name) {
		return ""
	}
	i := slices.IndexFunc(c.cfg.Channels, func(one string) bool { return mail.Same(one, name) })
	if i < 0 {
		return ""
	}
	return c.cfg.Channels[i]
}

// in reports whether the bot is in a channel on this connection.
func (s *session) in(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.inside[mail.Lower(name)]
	return ok
}

// entered takes a line that says who came into a channel.
func (s *session) entered(m ircmsg.Message) {
	c := s.client
	if len(m.Params) == 0 || !mail.Same(m.Nick(), c.cfg.Account) {
		return
	}
	at := c.Now()
	if _, text := m.GetTag("time"); text != "" {
		if t, err := time.Parse(mail.TimeForm, text); err == nil {
			at = t
		}
	}
	s.mu.Lock()
	_, old := s.inside[mail.Lower(m.Params[0])]
	if !old {
		s.inside[mail.Lower(m.Params[0])] = at
	}
	s.mu.Unlock()
	name := c.channel(m.Params[0])
	if old || name == "" {
		return // attend leaves a channel that the configuration does not have.
	}
	c.mu.Lock()
	c.door(name).since = time.Now()
	c.mu.Unlock()
	c.log.Info("the bot is in a channel", "channel", name)
	s.got(Event{Back: name})
}

// thrown is for a kick, or for another end that the bot did not ask for. The next join
// waits, and longer each time, so that a kick is never answered at once.
func (s *session) thrown(channel, what string) {
	c := s.client
	s.mu.Lock()
	_, was := s.inside[mail.Lower(channel)]
	delete(s.inside, mail.Lower(channel))
	s.mu.Unlock()
	name := c.channel(channel)
	if !was || name == "" {
		return
	}
	c.mu.Lock()
	wait := c.shut(c.door(name))
	c.mu.Unlock()
	c.log.Error(what+". answers for it wait", "channel", name, "next_join_in", wait.Round(time.Millisecond))
}

// door is called with the lock of the client.
func (c *Client) door(name string) *door {
	d := c.doors[mail.Lower(name)]
	if d == nil {
		d = &door{}
		c.doors[mail.Lower(name)] = d
	}
	return d
}

// shut counts one failure, and returns the wait before the next join. After a long
// stay in the channel it is the first one again. It is called with the lock of the
// client.
func (c *Client) shut(d *door) time.Duration {
	if !d.since.IsZero() && time.Since(d.since) >= c.calm {
		d.fails = 0
	}
	d.since = time.Time{}
	wait := min(c.joinMin<<min(d.fails, 16), c.joinMax)
	d.fails++
	d.after = time.Now().Add(wait)
	return wait
}

// attend keeps the bot in its channels for as long as a connection lives. It leaves
// those that the configuration does not have: an always-on bot stays in a channel on
// the server, also when its name was taken out of the configuration.
func (c *Client) attend(ctx context.Context, s *session) {
	tick := time.NewTicker(c.tick)
	defer tick.Stop()
	for {
		s.mu.Lock()
		var extra []string
		for name := range s.inside {
			if c.channel(name) == "" {
				extra = append(extra, name)
			}
		}
		s.mu.Unlock()
		for _, name := range extra {
			if _, err := s.ask(ctx, "PART", name); err == nil {
				c.log.Info("the bot left a channel that the configuration does not have")
			}
			s.mu.Lock()
			delete(s.inside, name)
			s.mu.Unlock()
		}
		for _, name := range c.cfg.Channels {
			c.mu.Lock()
			due := !time.Now().Before(c.door(name).after)
			c.mu.Unlock()
			if due && !s.in(name) {
				c.join(ctx, s, name)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.gone:
			return
		case <-tick.C:
		}
	}
}

// join asks for one channel, and reads the answer. An answer with a label does not
// reach the normal handlers, so the lines are read here.
func (c *Client) join(ctx context.Context, s *session, name string) {
	b, err := s.ask(ctx, "JOIN", name)
	if errors.Is(err, ErrOffline) || ctx.Err() != nil || s.why() != nil {
		return // The next connection tries.
	}
	code := ""
	each(b, func(m ircmsg.Message) {
		switch {
		case m.Command == "JOIN":
			s.entered(m)
		case m.Command == "FAIL" || len(m.Command) == 3 && (m.Command[0] == '4' || m.Command[0] == '5'):
			code = m.Command
		}
	})
	if s.in(name) {
		c.mu.Lock()
		c.door(name).after = time.Time{}
		c.mu.Unlock()
		return
	}
	why := "the server gave no answer"
	if err == nil && code == "" {
		why = "the server did not say that the bot is in"
	} else if err == nil {
		why = "the server refused it"
		if known := refusals[code]; known != "" {
			why = known
		}
	}
	c.mu.Lock()
	wait := c.shut(c.door(name))
	c.mu.Unlock()
	c.log.Error("a channel was not joined. direct messages go on", "channel", name, "why", why, "code", code, "next_join_in", wait.Round(time.Millisecond))
}

// heard takes a message in a channel of the configuration. What does not speak to the
// bot ends here with no trace. So does what is older than the join: a server can play
// its history again, and that is no question.
func (s *session) heard(m mail.Mail, name string) {
	c := s.client
	s.mu.Lock()
	since, in := s.inside[mail.Lower(name)]
	s.mu.Unlock()
	if !in || m.Time.Before(since) || mail.Same(m.Nick, c.cfg.Account) || c.cfg.For == nil || !c.cfg.For(m.Text) {
		return
	}
	owner, reason := mail.Sender(m, c.cfg.Owners)
	if owner == "" {
		c.refuse("a channel, " + reason)
		return
	}
	m.Account, m.To = owner, name
	s.got(Event{Asked: &m})
}
