package matrix

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.mau.fi/util/retryafter"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// The reasons why nothing can be sent now.
var (
	ErrOwnerChanged = errors.New("the master key of the owner is not the paired one: pair again")
	ErrNoDevice     = errors.New("the paired owner has no signed device")
	ErrNoSync       = errors.New("the bot has not heard from the homeserver since its start")
	ErrNoneNamed    = errors.New("the homeserver has not named the devices of the owner")
	ErrRefused      = errors.New("the homeserver does not take this event, also not later")
)

// Out is what goes to the owner.
type Out struct {
	Text string
	// Note is a text of the bridge itself, and not of the bot. It has a type of its
	// own, which clients show in another way.
	Note bool
	// Reply is the event that it answers, or "".
	Reply string
	// React makes Text a reaction to Reply. It is the one thing that is not
	// encrypted: clients expect that, and the homeserver can read it.
	React bool
}

func (o Out) event() (event.Type, any) {
	if o.React {
		return event.EventReaction, &event.ReactionEventContent{RelatesTo: *new(event.RelatesTo).SetAnnotation(id.EventID(o.Reply), o.Text)}
	}
	m := &event.MessageEventContent{MsgType: event.MsgText, Body: o.Text}
	if o.Note {
		m.MsgType = event.MsgNotice
	}
	if o.Reply != "" {
		m.RelatesTo = new(event.RelatesTo).SetReplyTo(id.EventID(o.Reply))
	}
	return event.EventMessage, m
}

// Send is Put for a text of the bot that answers nothing.
func (c *Client) Send(ctx context.Context, transaction, text string) (string, error) {
	return c.Put(ctx, transaction, Out{Text: text})
}

// Put writes something into the paired room, for the signed devices of the owner
// alone, and returns the ID of the event. transaction names it: the
// bridge saves it before, and sends again with the same one after a crash. The
// homeserver then gives the same event back.
//
// It does not ask who is in the room, see Alone. Whoever that is, they get no key.
//
// The first Put after Open needs a Next with a good end before it. The owner can
// have logged out a device while the bot was off, and the key of the answer must
// not go there.
//
// After ErrNoSync, ErrNoneNamed or ErrNoDevice, only Next can make a later Put work: it
// hears of a new device and of its signature. So a caller whose answer waits
// must go on to Next, and not try the same Put again.
func (c *Client) Put(ctx context.Context, transaction string, o Out) (string, error) {
	if err := c.check(); err != nil {
		return "", err
	}
	if c.pairing == nil {
		return "", ErrNotPaired
	}
	if transaction == "" {
		return "", errors.New("a text needs a transaction id")
	}
	if same, err := c.ownerIsPaired(ctx); err != nil {
		return "", err
	} else if !same {
		return "", ErrOwnerChanged
	}
	// one of the devices that the store still has may be logged out, or all.
	if none, err := c.store.noDevice(ctx, c.owner); err != nil {
		return "", errors.Join(c.check(), err)
	} else if none {
		return "", ErrNoneNamed
	}
	if n, err := c.signedDevices(ctx, id.TrustStateCrossSignedVerified); err != nil {
		return "", err
	} else if n == 0 {
		return "", ErrNoDevice
	}
	if !c.synced {
		return "", ErrNoSync
	}
	room := id.RoomID(c.pairing.Room)
	kind, content := o.event()
	if !o.React {
		sealed, err := c.seal(ctx, room, content)
		if err != nil {
			return "", err
		}
		kind, content = event.EventEncrypted, sealed
	}
	return c.hand(ctx, room, transaction, kind, content)
}

// hand gives an event to the homeserver.
func (c *Client) hand(ctx context.Context, room id.RoomID, transaction string, kind event.Type, content any) (string, error) {
	sent, err := c.http.SendMessageEvent(ctx, room, kind, content, mautrix.ReqSendEvent{TransactionID: transaction, DontEncrypt: true})
	if errors.Is(err, errDuplicate) {
		return "", nil // the same reaction is there already
	}
	if err != nil {
		err = refusal(err)
		// 403 can end: the bot can come back into the room. what is between the bot and
		// the homeserver can also say 400, with no name for the error.
		if e, ok := errors.AsType[mautrix.HTTPError](err); ok &&
			(e.IsStatus(http.StatusBadRequest) && e.RespError != nil || e.IsStatus(http.StatusRequestEntityTooLarge)) {
			err = fmt.Errorf("%w: %w", ErrRefused, err)
		}
		return "", fmt.Errorf("send: %w", err)
	}
	if sent == nil || sent.EventID == "" {
		return "", errors.New("send: the homeserver did not name the event")
	}
	c.step("sent")
	return sent.EventID.String(), nil
}

var errDuplicate = mautrix.RespError{ErrCode: "M_DUPLICATE_ANNOTATION"}

// seal encrypts for the owner alone, whoever the homeserver says is in the room.
func (c *Client) seal(ctx context.Context, room id.RoomID, content any) (*event.EncryptedEventContent, error) {
	if err := c.mach.ShareGroupSession(ctx, room, []id.UserID{c.owner}); err != nil {
		return nil, errors.Join(c.check(), fmt.Errorf("give the key to the owner: %w", refusal(err)))
	}
	if err := c.check(); err != nil {
		return nil, err
	}
	c.step("share")
	sealed, err := c.mach.EncryptMegolmEvent(ctx, room, event.EventMessage, content)
	if err != nil {
		return nil, errors.Join(c.check(), fmt.Errorf("encrypt: %w", err))
	}
	return sealed, c.check()
}

// NeedsSync reports whether only Next can make a later Put work, see there.
func NeedsSync(err error) bool {
	return errors.Is(err, ErrNoSync) || errors.Is(err, ErrNoneNamed) || errors.Is(err, ErrNoDevice) || errors.Is(err, ErrOwnerChanged)
}

// Wait says how long the homeserver wants to be left alone after this error, or 0.
func Wait(err error) time.Duration {
	e, ok := errors.AsType[mautrix.HTTPError](err)
	if !ok || e.Response == nil || e.Response.StatusCode != http.StatusTooManyRequests {
		return 0
	}
	return min(retryafter.Parse(e.Response.Header.Get("Retry-After"), 0), MaxAlone)
}

// MaxAlone is the most that a homeserver can ask for.
const MaxAlone = 10 * time.Minute
