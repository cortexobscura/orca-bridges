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
	// Order is the place of the event in its batch.
	Order int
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
	Deleted       Reason = "it was deleted"
)

// Placed reports whether an event with this reason has a sure Session and Index:
// it was decrypted. In any other, the homeserver could have made them up.
func (r Reason) Placed() bool {
	switch r {
	case NotPaired, OtherRoom, OtherSender, NotEncrypted, NoKey, NotReadable, Replayed, Deleted:
		return false
	}
	return true
}

// Refusal is an event that did not pass. Of the Message it has what is known, and
// never the text.
type Refusal struct {
	Message
	Reason Reason
	// Edits is the event that this one wants to change, for NotText.
	Edits string
	// Content says that the owner sent something that is not a text, such as a file.
	Content bool
	// Key is the one of the device, for UnknownDevice, Removed and NotSigned.
	Key string
}

// gate is the one way in. The Refusal has no Reason when the event passes. An error
// means that the look itself failed, and that nothing is decided.
func (c *Client) gate(ctx context.Context, evt *event.Event) (r Refusal, err error) {
	// the homeserver writes the time. one that JSON has no form for would end the
	// bridge at each save. the last day is left out for the time zones.
	const last = 253402300800000 - 24*60*60*1000 // the year 10000
	r.Event, r.Time = evt.ID.String(), time.UnixMilli(min(max(evt.Timestamp, 0), last))
	no := func(why Reason) (Refusal, error) {
		r.Reason, r.Text = why, ""
		return r, nil
	}
	switch {
	case c.pairing == nil:
		return no(NotPaired)
	case evt.RoomID.String() != c.pairing.Room:
		return no(OtherRoom)
	case evt.Sender != c.owner:
		return no(OtherSender)
	case evt.StateKey == nil && (evt.Unsigned.RedactedBecause != nil || len(evt.Content.Raw) == 0 && evt.Content.Parsed == nil):
		return no(Deleted) // what a homeserver leaves of a deleted event
	case evt.Type.Type == unreadable:
		return no(NotReadable)
	case evt.Type.Type != event.EventEncrypted.Type || evt.StateKey != nil:
		return no(NotEncrypted)
	}
	evt.Type.Class = event.MessageEventType
	if evt.Content.Parsed == nil && evt.Content.ParseRaw(evt.Type) != nil {
		return no(NotReadable)
	}
	sealed := evt.Content.AsEncrypted()
	index, err := crypto.ParseMegolmMessageIndex(sealed.MegolmCiphertext)
	if sealed.Algorithm != id.AlgorithmMegolmV1 || err != nil || len(sealed.SessionID) > maxID {
		return no(NotReadable)
	}
	r.Session, r.Index = sealed.SessionID.String(), index
	clear, err := c.mach.DecryptMegolmEvent(ctx, evt)
	if broken := c.check(); broken != nil {
		return r, broken
	}
	switch {
	case errors.Is(err, crypto.ErrNoSessionFound), errors.Is(err, crypto.ErrGroupSessionWithheld):
		return no(NoKey)
	case errors.Is(err, crypto.ErrDuplicateMessageIndex):
		return no(Replayed)
	case err != nil:
		return no(NotReadable)
	}
	why, err := c.origin(ctx, clear, sealed.SessionID)
	if err != nil {
		return r, err
	} else if why != "" {
		return no(why)
	}
	m, ok := clear.Content.Parsed.(*event.MessageEventContent)
	if !ok || clear.Type.Type != event.EventMessage.Type {
		r.Content = clear.Type.Type == event.EventSticker.Type
		return no(NotText)
	}
	if m.RelatesTo != nil && m.RelatesTo.Type == event.RelReplace {
		r.Edits = m.RelatesTo.EventID.String()
		return no(NotText)
	}
	if m.NewContent != nil {
		return no(NotText)
	}
	if m.MsgType != event.MsgText {
		r.Content = m.MsgType != event.MsgNotice && m.MsgType != event.MsgVerificationRequest
		return no(NotText)
	}
	r.Device, r.Text = clear.Mautrix.TrustSource.DeviceID.String(), m.Body
	return r, nil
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
