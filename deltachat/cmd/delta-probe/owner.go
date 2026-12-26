package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/kali-delta/internal/deltachat"
)

const inviteTime = 10 * time.Minute

// owner is the one person that the bot listens to.
type owner struct {
	contact, chat uint32
	floor         uint32 // the code message. Older messages are not for the bot
	prints        [2]string
}

// reader is the part of the client that pairing and reading need.
type reader interface {
	Message(ctx context.Context, account, id uint32) (deltachat.Message, error)
	MessageIDs(ctx context.Context, account, chat uint32) ([]uint32, error)
	Chat(ctx context.Context, account, contact uint32) (uint32, error)
	Fingerprints(ctx context.Context, account, contact uint32) ([2]string, error)
}

// invite opens the bot for a pairing, hands the link and the code to show, and
// waits for the owner. No invite is open when it returns.
func (p *party) invite(ctx context.Context, show func(link, code string)) (_ owner, err error) {
	link, err := p.InviteLink(ctx, p.account)
	if err != nil {
		return owner{}, err
	}
	defer func() {
		// Also after a ctrl-c.
		if e := p.WithdrawInvites(context.WithoutCancel(ctx), p.account); e != nil {
			err = errors.Join(err, fmt.Errorf("the invite is still open: %w", e))
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, inviteTime)
	defer cancel()
	code := rand.Text()[:8] // 40 random bits, in A-Z and 2-7
	show(link, code)
	return pair(ctx, p, p.account, code, p.events)
}

// pair waits for the contact that sends the code as a message in its 1:1 chat.
// The link alone is not enough: anyone who has it can write to the bot.
func pair(ctx context.Context, c reader, account uint32, code string, events <-chan deltachat.Event) (owner, error) {
	for {
		var e deltachat.Event
		var ok bool
		select {
		case <-ctx.Done():
			return owner{}, fmt.Errorf("nobody sent the code: %w", ctx.Err())
		case e, ok = <-events:
			if !ok {
				return owner{}, errors.New("core ended during the pairing")
			}
		}
		if e.Kind != deltachat.IncomingMsg {
			continue
		}
		m, err := c.Message(ctx, account, e.MsgID)
		if _, gone := errors.AsType[*deltachat.RPCError](err); gone {
			continue // the sender deleted it
		}
		if err != nil {
			return owner{}, err
		}
		if m.IsInfo || m.FromID == deltachat.SelfID || !strings.EqualFold(strings.TrimSpace(m.Text), code) {
			continue
		}
		chat, err := c.Chat(ctx, account, m.FromID)
		if err != nil {
			return owner{}, err
		}
		if chat != m.ChatID {
			continue // a group
		}
		prints, err := c.Fingerprints(ctx, account, m.FromID)
		return owner{m.FromID, chat, e.MsgID, prints}, err
	}
}

// check fails when the saved contact is not the same person any more.
func (o owner) check(ctx context.Context, c reader, account uint32) error {
	prints, err := c.Fingerprints(ctx, account, o.contact)
	if err != nil {
		return err
	}
	chat, err := c.Chat(ctx, account, o.contact)
	if err != nil {
		return err
	}
	if prints != o.prints || chat != o.chat {
		return errors.New("the saved contact has another key or chat")
	}
	return nil
}

// inbox finds the new messages of the owner. The list of the chat is the
// source of truth, not the events.
type inbox struct {
	owner
	handled map[uint32]bool
}

type incoming struct {
	id uint32
	deltachat.Message
}

// look returns each message of the owner one time, in the order of the ids.
func (b *inbox) look(ctx context.Context, c reader, account uint32) ([]incoming, error) {
	ids, err := c.MessageIDs(ctx, account, b.chat)
	if err != nil {
		return nil, err
	}
	slices.Sort(ids)
	var found []incoming
	for _, id := range ids {
		if id <= b.floor || b.handled[id] {
			continue
		}
		m, err := c.Message(ctx, account, id)
		if _, ok := errors.AsType[*deltachat.RPCError](err); ok {
			continue // tried again at the next look, if it is still in the list
		}
		if err != nil {
			return found, err
		}
		if m.DownloadState != deltachat.DownloadDone {
			continue
		}
		b.handled[id] = true
		if m.FromID == b.contact && m.ChatID == b.chat && !m.IsInfo {
			found = append(found, incoming{id, m})
		}
	}
	return found, nil
}
