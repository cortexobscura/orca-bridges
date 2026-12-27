package matrix

import (
	"context"
	"errors"
	"time"

	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// Message is a text that the paired owner wrote on a signed device.
type Message struct {
	Event, Device, Text string
	// Time is the time of the homeserver, which can be wrong.
	Time time.Time
	// Session and Index are the place of the message in the encryption. The
	// homeserver cannot change them.
	Session string
	Index   uint
}

// Reason says why an event did not pass.
type Reason string

// The reasons. They have no name and no text, so they can go to a log.
const (
	NotPaired     Reason = "the bot is not paired"
	OtherRoom     Reason = "it is not in the paired room"
	OtherSender   Reason = "it is not from the owner"
	NotEncrypted  Reason = "it is not encrypted"
	NoKey         Reason = "there is no key for it yet"
	NotReadable   Reason = "it cannot be decrypted"
	Replayed      Reason = "its place in the encryption belongs to another event"
	NotDirect     Reason = "its key did not come from the device that wrote it"
	OwnerChanged  Reason = "the master key of the owner is not the paired one"
	UnknownDevice Reason = "it is from a device that the owner does not have"
	Removed       Reason = "it is from a device that was removed. to use the device again, log it out and in anew"
	NotSigned     Reason = "it is from a device that the paired owner did not sign"
	NotText       Reason = "it is not a new text message"
)

// Refusal is an event that did not pass.
type Refusal struct {
	Event  string
	Reason Reason
}

// gate is the one way in. An error means that the look itself failed, and that
// nothing is decided.
func (c *Client) gate(ctx context.Context, evt *event.Event) (m Message, no Reason, err error) {
	switch {
	case c.pairing == nil:
		return m, NotPaired, nil
	case evt.RoomID.String() != c.pairing.Room:
		return m, OtherRoom, nil
	case evt.Sender != c.owner:
		return m, OtherSender, nil
	case evt.Type.Type != event.EventEncrypted.Type || evt.StateKey != nil:
		return m, NotEncrypted, nil
	}
	evt.Type.Class = event.MessageEventType
	if evt.Content.Parsed == nil && evt.Content.ParseRaw(evt.Type) != nil {
		return m, NotReadable, nil
	}
	clear, err := c.mach.DecryptMegolmEvent(ctx, evt)
	if broken := c.check(); broken != nil {
		return m, "", broken
	}
	switch {
	case errors.Is(err, crypto.ErrNoSessionFound), errors.Is(err, crypto.ErrGroupSessionWithheld):
		return m, NoKey, nil
	case errors.Is(err, crypto.ErrDuplicateMessageIndex):
		return m, Replayed, nil
	case err != nil:
		return m, NotReadable, nil
	}
	sealed := evt.Content.AsEncrypted()
	if no, err = c.origin(ctx, clear, sealed.SessionID); no != "" || err != nil {
		return m, no, err
	}
	text, ok := clear.Content.Parsed.(*event.MessageEventContent)
	if !ok || clear.Type.Type != event.EventMessage.Type || text.MsgType != event.MsgText ||
		text.NewContent != nil || (text.RelatesTo != nil && text.RelatesTo.Type == event.RelReplace) {
		return m, NotText, nil
	}
	index, err := crypto.ParseMegolmMessageIndex(sealed.MegolmCiphertext)
	if err != nil {
		return m, NotReadable, nil
	}
	return Message{
		Event: evt.ID.String(), Device: clear.Mautrix.TrustSource.DeviceID.String(), Text: text.Body,
		Time: time.UnixMilli(evt.Timestamp), Session: sealed.SessionID.String(), Index: index,
	}, "", nil
}

// origin checks who wrote a decrypted event: a device whose key came from
// itself, signed by the identity that signed at the pairing.
func (c *Client) origin(ctx context.Context, clear *event.Event, session id.SessionID) (Reason, error) {
	how, err := c.store.GetGroupSession(ctx, clear.RoomID, session)
	if err != nil {
		return "", errors.Join(c.check(), err)
	}
	info := clear.Mautrix
	if how == nil || !info.WasEncrypted || info.ForwardedKeys ||
		how.KeySource != id.KeySourceDirect || len(how.ForwardingChains) > 0 {
		return NotDirect, nil
	}
	if same, err := c.ownerIsPaired(ctx); err != nil {
		return "", err
	} else if !same {
		return OwnerChanged, nil
	}
	if gone, err := c.store.removed(ctx, c.owner, how.SigningKey); err != nil {
		return "", errors.Join(c.check(), err)
	} else if gone {
		return Removed, nil
	}
	// the library also finds a device with the mark that it is gone.
	if info.TrustSource == nil || info.TrustSource.UserID != c.owner || info.TrustSource.Deleted {
		return UnknownDevice, nil
	}
	// exactly this one. a device that is marked by hand is "verified", which is
	// more to the library, but the signatures were not looked at.
	if info.TrustState != id.TrustStateCrossSignedVerified {
		return NotSigned, nil
	}
	return "", nil
}

// ownerIsPaired reports whether the master key of the owner is still the one of
// the pairing.
func (c *Client) ownerIsPaired(ctx context.Context) (bool, error) {
	keys, err := c.store.GetCrossSigningKeys(ctx, c.owner)
	if err != nil {
		return false, errors.Join(c.check(), err)
	}
	return keys[id.XSUsageMaster].Key.String() == c.pairing.MasterKey, nil
}
