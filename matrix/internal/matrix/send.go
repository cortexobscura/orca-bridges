package matrix

import (
	"context"
	"errors"
	"fmt"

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
)

// Send writes a text into the paired room, for the signed devices of the owner
// alone, and returns the ID of the event. transaction names this text: the
// bridge saves it before, and sends again with the same one after a crash. The
// homeserver then gives the same event back.
//
// The first Send after Open needs a Next with a good end before it. The owner can
// have logged out a device while the bot was off, and the key of the answer must
// not go there.
//
// After ErrNoSync, ErrNoneNamed or ErrNoDevice, only Next can make a later Send work: it
// hears of a new device and of its signature. So a caller whose answer waits
// must go on to Next, and not try the same Send again.
func (c *Client) Send(ctx context.Context, transaction, text string) (string, error) {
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
	// the owner alone, whoever the homeserver says is in the room.
	if err := c.mach.ShareGroupSession(ctx, room, []id.UserID{c.owner}); err != nil {
		return "", errors.Join(c.check(), fmt.Errorf("give the key to the owner: %w", err))
	}
	if err := c.check(); err != nil {
		return "", err
	}
	c.step("share")
	sealed, err := c.mach.EncryptMegolmEvent(ctx, room, event.EventMessage,
		&event.MessageEventContent{MsgType: event.MsgText, Body: text})
	if err != nil {
		return "", errors.Join(c.check(), fmt.Errorf("encrypt: %w", err))
	}
	if err = c.check(); err != nil {
		return "", err
	}
	sent, err := c.http.SendMessageEvent(ctx, room, event.EventEncrypted, sealed,
		mautrix.ReqSendEvent{TransactionID: transaction, DontEncrypt: true})
	if err != nil {
		return "", fmt.Errorf("send: %w", err)
	}
	if sent == nil || sent.EventID == "" {
		return "", errors.New("send: the homeserver did not name the event")
	}
	c.step("sent")
	return sent.EventID.String(), nil
}
