// Package delta is the encrypted group of the four in Delta Chat, as the engine needs it.
package delta

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
	"github.com/cortexobscura/orca-bridges/peer/internal/hint"
)

// Core is the part of the client that the group uses.
type Core interface {
	Config(ctx context.Context, account uint32, key string) (string, error)
	MessageIDs(ctx context.Context, account, chat uint32) ([]uint32, error)
	Message(ctx context.Context, account, id uint32) (deltachat.Message, error)
	Members(ctx context.Context, account, chat uint32) ([]uint32, error)
	PastMembers(ctx context.Context, account, chat uint32) ([]uint32, error)
	Fingerprints(ctx context.Context, account, contact uint32) ([2]string, error)
	Send(ctx context.Context, account, chat uint32, text string, quoted uint32) (uint32, error)
	Resend(ctx context.Context, account uint32, ids ...uint32) error
}

const (
	// tries is how often in a row one message must fail before it is unreadable. A busy
	// disk gives the same error for a moment.
	tries     = 3
	tryPause  = 500 * time.Millisecond
	errorCall = -1 // the code of an error in a call that was understood
)

// These do not go away with a new connection.
var (
	ErrNoBot   = hint.Error("the account is not set as a bot, so core can cut long texts. run %s", "setup")
	ErrNoGroup = hint.Error("the group is not in the database of core any more. run %s", "pair -new")
	ErrNotSelf = errors.New("the account has another key than the paired one. the accounts folder is from another bot")
)

// Group is an engine.Transport.
type Group struct {
	core          Core
	account, chat uint32
	self          string
	// may is asked right before each message goes out.
	may func() error
}

// Open returns the group. self is the key of the account.
func Open(ctx context.Context, c Core, account, chat uint32, self string, may func() error) (*Group, error) {
	bot, err := c.Config(ctx, account, "bot")
	if err != nil {
		return nil, err
	}
	if bot != "1" {
		return nil, ErrNoBot
	}
	return &Group{core: c, account: account, chat: chat, self: self, may: may}, nil
}

// Key returns the key of a contact, or "" when it has none.
func (g *Group) Key(ctx context.Context, contact uint32) (string, error) {
	if contact == deltachat.SelfID {
		return g.self, nil
	}
	both, err := g.core.Fingerprints(ctx, g.account, contact)
	switch {
	case errors.Is(err, deltachat.ErrAnswer):
		return "", nil
	case err != nil:
		return "", err
	case both[0] == g.self:
		return both[1], nil
	case both[1] == g.self:
		return both[0], nil
	}
	return "", ErrNotSelf
}

func (g *Group) keys(ctx context.Context, contacts []uint32, err error) ([]string, error) {
	var keys []string
	for _, contact := range contacts {
		key, err := g.Key(ctx, contact)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, err
}

// Members has nobody in it when core does not know the chat.
func (g *Group) Members(ctx context.Context) ([]string, error) {
	contacts, err := g.core.Members(ctx, g.account, g.chat)
	return g.keys(ctx, contacts, err)
}

// Past has those who were removed in the last 60 days.
func (g *Group) Past(ctx context.Context) ([]string, error) {
	contacts, err := g.core.PastMembers(ctx, g.account, g.chat)
	return g.keys(ctx, contacts, err)
}

// ids lists all messages. Core gives an empty list and no error for a chat that it does
// not know, and such a chat is not a quiet one.
func (g *Group) ids(ctx context.Context) ([]uint32, error) {
	ids, err := g.core.MessageIDs(ctx, g.account, g.chat)
	if err != nil || len(ids) > 0 {
		return ids, err
	}
	members, err := g.core.Members(ctx, g.account, g.chat)
	if err == nil && len(members) == 0 {
		err = ErrNoGroup
	}
	return nil, err
}

// Messages lists the messages over after.
func (g *Group) Messages(ctx context.Context, after uint64) ([]uint64, error) {
	ids, err := g.ids(ctx)
	var later []uint64
	for _, id := range ids {
		if uint64(id) > after {
			later = append(later, uint64(id))
		}
	}
	return later, err
}

// Message loads one message. Core has no code for what is wrong with one, and a broken
// database uses the same words. So each error is compared with a new list of the
// messages. When that fails too, or core does not answer, the connection is broken.
func (g *Group) Message(ctx context.Context, id uint64) (engine.Message, error) {
	if id > math.MaxUint32 {
		return engine.Message{}, engine.ErrGone
	}
	for try := 1; ; try++ {
		m, err := g.load(ctx, uint32(id))
		if err == nil || !AboutOne(err) {
			return m, err
		}
		ids, broken := g.ids(ctx)
		if broken != nil {
			return m, broken
		}
		if g.saysGone(err, id) && !slices.Contains(ids, uint32(id)) {
			return m, engine.ErrGone
		}
		// An answer that cannot be used is the same each time.
		if try == tries || errors.Is(err, deltachat.ErrAnswer) {
			return m, fmt.Errorf("%w: %w", engine.ErrUnreadable, err)
		}
		select {
		case <-ctx.Done():
			return m, ctx.Err()
		case <-time.After(tryPause):
		}
	}
}

// AboutOne tells if an error can be about one message alone.
func AboutOne(err error) bool {
	if e, ok := errors.AsType[*deltachat.RPCError](err); ok {
		return e.Code == errorCall
	}
	return errors.Is(err, deltachat.ErrAnswer)
}

func (g *Group) saysGone(err error, id uint64) bool {
	e, ok := errors.AsType[*deltachat.RPCError](err)
	return ok && strings.Contains(e.Message, fmt.Sprintf("Message Msg#%d does not exist for account %d", id, g.account))
}

func (g *Group) load(ctx context.Context, id uint32) (engine.Message, error) {
	in, err := g.core.Message(ctx, g.account, id)
	if err != nil {
		return engine.Message{}, err
	}
	key := ""
	// A note of core itself has no key. Both must be true, and neither comes from the sender.
	if in.FromID != deltachat.InfoID || !in.IsInfo {
		if key, err = g.Key(ctx, in.FromID); err != nil {
			return engine.Message{}, err
		}
	}
	own := in.FromID == deltachat.SelfID
	m := engine.Message{Key: key, Text: in.Text, Change: in.IsInfo, Altered: in.IsEdited || in.IsForwarded,
		Ready: own || in.DownloadState == deltachat.DownloadDone}
	switch {
	case !own:
	case in.State == deltachat.StateFailed:
		m.Out = engine.Failed
	case in.State >= deltachat.StateDelivered:
		m.Out = engine.Delivered
	}
	return m, nil
}

// Send gives a text to core. An error of it is always a broken connection for the
// engine: core can still have the message.
func (g *Group) Send(ctx context.Context, text string) (uint64, error) {
	if err := g.may(); err != nil {
		return 0, err
	}
	id, err := g.core.Send(ctx, g.account, g.chat, text, 0)
	return uint64(id), err
}

// Resend makes core send an own message again.
func (g *Group) Resend(ctx context.Context, id uint64) error {
	if err := g.may(); err != nil {
		return err
	}
	return g.core.Resend(ctx, g.account, uint32(id)) // #nosec G115 -- it is from Send
}
