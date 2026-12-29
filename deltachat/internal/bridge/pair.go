package bridge

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
)

const inviteTime = 10 * time.Minute

// Owner is the one person that the bot listens to. Name and address are not in
// it, because they prove nothing.
type Owner struct {
	Contact uint32 `json:"contact"`
	Chat    uint32 `json:"chat"`
	// Floor is the code message. It and all before it are not for the bot.
	Floor uint32 `json:"floor"`
	// Fingerprints are the keys of the bot and of the owner. The contact id is
	// only a number in the database of core, and means nothing in another one.
	Fingerprints [2]string `json:"fingerprints"`
}

func (o Owner) complete() bool {
	return o.Contact != 0 && o.Chat != 0 && o.Floor != 0 && o.Fingerprints[0] != "" && o.Fingerprints[1] != ""
}

// Core is the part of the client that the bridge uses.
type Core interface {
	AccountIDs(ctx context.Context) ([]uint32, error)
	AddAccount(ctx context.Context) (uint32, error)
	IsConfigured(ctx context.Context, account uint32) (bool, error)
	SetConfig(ctx context.Context, account uint32, key, value string) error
	UnsetConfig(ctx context.Context, account uint32, key string) error
	Config(ctx context.Context, account uint32, key string) (string, error)
	AddTransport(ctx context.Context, account uint32, link string) error
	StartIO(ctx context.Context, account uint32) error
	Events(ctx context.Context, account uint32) ([]deltachat.Event, error)
	Message(ctx context.Context, account, id uint32) (deltachat.Message, error)
	Expiry(ctx context.Context, account, id uint32) (int64, error)
	Notice(ctx context.Context, account, chat uint32) error
	Chat(ctx context.Context, account, contact uint32) (uint32, error)
	Fingerprints(ctx context.Context, account, contact uint32) ([2]string, error)
	InviteLink(ctx context.Context, account uint32) (string, error)
	WithdrawInvites(ctx context.Context, account uint32) error
	MessageIDs(ctx context.Context, account, chat uint32) ([]uint32, error)
	Send(ctx context.Context, account, chat uint32, text string, quoted uint32) (uint32, error)
	Resend(ctx context.Context, account uint32, ids ...uint32) error
	React(ctx context.Context, account, id uint32, emoji string) error
	MaybeNetwork(ctx context.Context) error
	Done() <-chan struct{}
	Kill()
	Stop()
}

// Listen passes the events of an account on, until core or ctx ends. After the end
// of core, it keeps what fits in the channel and waits for no reader, because the
// reader can be gone.
func Listen(ctx context.Context, c Core, account uint32) <-chan deltachat.Event {
	events := make(chan deltachat.Event, 1000)
	go func() {
		defer close(events)
		for {
			batch, err := c.Events(ctx, account)
			if err != nil {
				return
			}
			for _, e := range batch {
				select {
				case events <- e:
					continue // also when core has ended
				default:
				}
				select {
				case events <- e:
				case <-c.Done():
					return
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return events
}

// Invite opens the account for a pairing, hands the link and the code to show,
// and waits for the owner. No invite is open when it returns with no error.
// The link and the code are secrets, and are in no error. note gets short texts
// about what happens.
func Invite(ctx context.Context, c Core, account uint32, events <-chan deltachat.Event,
	show func(link, code string, until time.Time) error, note func(string)) (_ Owner, err error) {
	link, err := c.InviteLink(ctx, account)
	if err != nil {
		return Owner{}, err
	}
	code := rand.Text()[:8] // 40 random bits, in A-Z and 2-7
	defer func() {
		// Also after a ctrl-c. A wrong owner is worse than no owner, so an invite
		// that stays open makes the pairing fail.
		if e := c.WithdrawInvites(context.WithoutCancel(ctx), account); e != nil {
			err = errors.Join(err, fmt.Errorf("the invite is open until the next start of kali-delta: %w", e))
		}
		err = deltachat.Hide(err, link, code)
	}()
	// The wall clock, because the other one can stand still while a machine sleeps.
	until := time.Now().Round(0).Add(inviteTime)
	if err := show(link, code, until); err != nil {
		return Owner{}, err
	}
	return pair(ctx, c, account, code, until, events, note)
}

// ended says why no more events come. A ctrl-c ends them too.
func ended(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("the pairing was stopped: %w", err)
	}
	return errors.New("core ended during the pairing")
}

// pair waits for the contact that sends the code as a message in its 1:1 chat.
// The link alone is not enough: anyone who has it can write to the bot.
func pair(ctx context.Context, c Core, account uint32, code string, until time.Time,
	events <-chan deltachat.Event, note func(string)) (Owner, error) {
	late := errors.New("nobody sent the code in time")
	end := time.NewTicker(time.Second)
	defer end.Stop()
	for {
		var e deltachat.Event
		var ok bool
		select {
		case <-ctx.Done():
			return Owner{}, ended(ctx)
		case <-end.C:
			if !time.Now().Round(0).Before(until) {
				return Owner{}, late
			}
			continue
		case e, ok = <-events:
			if !ok {
				return Owner{}, ended(ctx)
			}
		}
		if e.Kind != deltachat.IncomingMsg {
			continue
		}
		if !time.Now().Round(0).Before(until) {
			return Owner{}, late
		}
		m, err := c.Message(ctx, account, e.MsgID)
		if unreadable(err) {
			continue // the sender deleted it, or it is far too long
		}
		if err != nil {
			return Owner{}, err
		}
		if m.IsInfo || m.FromID == deltachat.SelfID {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(m.Text), code) {
			note("a message came that is not the code")
			continue
		}
		chat, err := c.Chat(ctx, account, m.FromID)
		if err != nil {
			return Owner{}, err
		}
		if chat != m.ChatID {
			note("the code came in a group. send it in the chat with the bot")
			continue
		}
		prints, err := c.Fingerprints(ctx, account, m.FromID)
		if err != nil {
			return Owner{}, err
		}
		return Owner{m.FromID, chat, e.MsgID, prints}, nil
	}
}

var (
	errOtherOwner = errors.New("the saved owner has another key now, or the database of core is another one")
	errNoKey      = errors.New("core cannot read the key of the owner. the disk or its database has a fault, or the database is another one. run kali-delta pair only when it is another one")
)

// Check fails when the saved contact is not the same person any more. Only keys
// that were read prove that.
func (o Owner) Check(ctx context.Context, c Core, account uint32) error {
	prints, err := c.Fingerprints(ctx, account, o.Contact)
	if _, ok := errors.AsType[*deltachat.RPCError](err); ok {
		// A new database does not have the contact, and core gives the same error
		// for a fault of the disk.
		return unclear{errNoKey}
	}
	if err != nil {
		return err
	}
	if prints != o.Fingerprints {
		return errOtherOwner
	}
	chat, err := c.Chat(ctx, account, o.Contact)
	if err != nil {
		return err
	}
	if chat != o.Chat {
		return errOtherOwner
	}
	return nil
}
