package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/bridge"
	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const (
	// sendPause keeps an account below the limits that we assume for the relay.
	sendPause = 2 * time.Second
	lookPause = 30 * time.Second
)

// settings are the choices of the operator. dir is a folder for the test accounts.
type settings struct{ binary, dir, relay string }

// in is the same with the folder of one account.
func (s settings) in(name string) settings {
	s.dir = filepath.Join(s.dir, name)
	return s
}

// party is one test account and the core that runs it.
type party struct {
	settings
	name string // the display name
	bot  bool

	*deltachat.Client
	account  uint32
	events   <-chan deltachat.Event // closed when the core ends
	lastSend time.Time
	sent     int
}

// open starts the core, but does not go online.
func (p *party) open(ctx context.Context) error {
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return err
	}
	c, err := deltachat.Start(p.binary, p.dir)
	if err != nil {
		return err
	}
	p.Client = c
	ids, err := c.AccountIDs(ctx)
	if err != nil {
		return err
	}
	if len(ids) > 1 {
		return fmt.Errorf("%s has %d accounts", p.dir, len(ids))
	}
	if len(ids) == 0 {
		return p.create(ctx)
	}
	p.account = ids[0]
	if ok, err := c.IsConfigured(ctx, p.account); err != nil || !ok {
		return errors.Join(err, fmt.Errorf("the account in %s is not complete", p.dir))
	}
	return nil
}

func (p *party) create(ctx context.Context) (err error) {
	if p.account, err = p.AddAccount(ctx); err != nil {
		return err
	}
	// Core adds two chats of its own when "bot" comes after the transport.
	if p.bot {
		if err := p.SetConfig(ctx, p.account, "bot", "1"); err != nil {
			return err
		}
	}
	if err := p.SetConfig(ctx, p.account, "displayname", p.name); err != nil {
		return err
	}
	return p.AddTransport(ctx, p.account, "dcaccount:"+p.relay)
}

// start opens the account and goes online.
func (p *party) start(ctx context.Context) error {
	if err := p.open(ctx); err != nil {
		return err
	}
	return p.online(ctx)
}

// online returns when the account has read its inbox. A new account that shows an
// invite link before that can lose the handshake.
func (p *party) online(ctx context.Context) error {
	p.events = bridge.Listen(ctx, p.Client, p.account)
	if err := p.StartIO(ctx, p.account); err != nil {
		return err
	}
	return p.event(ctx, "the first look at the inbox", func(e deltachat.Event) bool {
		return e.Kind == deltachat.ImapInboxIdle
	})
}

func (p *party) stop() {
	if p.Client != nil {
		p.Stop()
	}
}

// pause waits until the account may send again. A reaction is a message too.
func (p *party) pause(ctx context.Context) error {
	select {
	case <-time.After(time.Until(p.lastSend.Add(sendPause))):
	case <-ctx.Done():
		return ctx.Err()
	}
	p.lastSend = time.Now()
	p.sent++
	return nil
}

func (p *party) say(ctx context.Context, chat uint32, text string, quoted uint32) (uint32, error) {
	if err := p.pause(ctx); err != nil {
		return 0, err
	}
	return p.Send(ctx, p.account, chat, text, quoted)
}

func (p *party) react(ctx context.Context, message uint32, emoji string) error {
	if err := p.pause(ctx); err != nil {
		return err
	}
	return p.React(ctx, p.account, message, emoji)
}
