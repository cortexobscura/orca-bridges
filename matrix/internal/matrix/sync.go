package matrix

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// An event of a device that the owner did not sign can mean that the homeserver
// has not told of a new signature. So the bot asks for the devices of the owner,
// and one answer that came after a batch decides about all of the batch. No
// token is saved before that.
//
// A device that nobody signed must not start a question for each event:
const (
	// askAgain is how long a device stays refused after an answer. In this time
	// only the homeserver can say that it was signed.
	askAgain = 30 * time.Second
	// askGap is the time between two questions about different devices. The batch
	// waits for it, so a flood of new devices slows the bot down, and no more.
	askGap = 2 * time.Second
)

// Batch is what one answer of the homeserver has for the bridge.
type Batch struct {
	Messages []Message // passed the gate, in the order of the room
	Refused  []Refusal // did not
	Invites  []Invite
	// Gap says that the homeserver left out older events of the paired room.
	Gap bool
}

// Invite asks the bot into a room. The homeserver could have made it up.
type Invite struct{ Room, From string }

// Next waits for the next batch, and calls take with it. The order of the saves
// makes sure that nothing is lost when the process ends at any moment:
//
//  1. the keys that came, all of the batch in one transaction
//  2. what take saves
//  3. the token, after which the homeserver forgets the keys of the batch
//
// So the same batch can come again, and take must know a message that it has
// seen. After an error, no token is saved. After ErrStore, the Client is done.
//
// The first one after Open does not wait, because Send needs it.
func (c *Client) Next(ctx context.Context, wait time.Duration, take func(Batch) error) error {
	if err := c.check(); err != nil {
		return err
	}
	if c.mach.GetAccount() == nil || !c.mach.GetAccount().Shared {
		return errors.New("the bot has no keys yet: run setup")
	}
	if !c.synced {
		wait = 0
	}
	resp, err := c.http.SyncRequest(ctx, int(wait.Milliseconds()), c.store.SyncToken, "", false, "")
	if err != nil {
		return fmt.Errorf("sync: %w", refusal(err))
	}
	if resp == nil || resp.NextBatch == "" {
		return errors.New("sync: the homeserver sent no token")
	}
	dropEmpty(resp)
	fresh := false // the devices of the owner are newer than the batch
	none, err := c.store.noDevice(ctx, c.owner)
	if err != nil {
		return errors.Join(c.check(), err)
	}
	if none || slices.Contains(resp.DeviceLists.Changed, c.owner) {
		// one of the devices can be a lost phone. so from here on nothing is sent,
		// also after a kill, until there is a good answer.
		if err = c.store.setNoDevice(ctx, c.owner, true); err != nil {
			return errors.Join(c.check(), err)
		}
		c.step("doubt")
		if err = c.fetchOwner(ctx); err != nil {
			return err
		}
		fresh = true
	}
	if err = c.saveKeys(ctx, resp); err != nil {
		return err
	}
	c.step("commit")
	c.mendWedged(ctx)
	if err = c.refill(ctx, resp.DeviceOTKCount.SignedCurve25519); err != nil {
		return err
	}
	c.step("refill")

	batch, err := c.read(ctx, resp, fresh)
	if err != nil {
		return err
	}
	if err = take(batch); err != nil {
		return err
	}
	if err = c.store.PutNextBatch(ctx, resp.NextBatch); err != nil {
		return errors.Join(c.check(), err)
	}
	c.step("token")
	c.mach.MarkOlmHashSavePoint(ctx)
	if err = c.check(); err == nil {
		c.synced = true
	}
	return err
}

// dropEmpty takes out the rooms that are null.
func dropEmpty(resp *mautrix.RespSync) {
	maps.DeleteFunc(resp.Rooms.Join, func(_ id.RoomID, r *mautrix.SyncJoinedRoom) bool { return r == nil })
	maps.DeleteFunc(resp.Rooms.Invite, func(_ id.RoomID, r *mautrix.SyncInvitedRoom) bool { return r == nil })
}

// fetchOwner asks for the devices and the cross-signing keys of the owner. The
// library does this too, but it only logs when it fails.
func (c *Client) fetchOwner(ctx context.Context) error {
	got, err := c.mach.FetchKeys(ctx, []id.UserID{c.owner}, true)
	if err != nil {
		return fmt.Errorf("ask for the keys of the owner: %w", err)
	}
	if err = c.check(); err != nil {
		return err
	}
	c.step("asked")
	// the store saved no devices then, see PutDevices.
	none := len(got[c.owner]) == 0
	if err = c.store.setNoDevice(ctx, c.owner, none); err != nil {
		return errors.Join(c.check(), err)
	}
	if none {
		return fmt.Errorf("ask for the keys of the owner: %w", ErrNoneNamed)
	}
	return nil
}

// saveKeys lets the library work on the messages to this device, in one
// transaction: it saves that it knows a message before it saves the key in it.
//
// It makes no request here, see guard. Only encrypted messages get in, so no
// request for a key or a secret is answered, and the goroutine for that is
// never started.
func (c *Client) saveKeys(ctx context.Context, resp *mautrix.RespSync) error {
	err := c.db.DoTxn(ctx, nil, func(ctx context.Context) error {
		c.saving.Store(true)
		defer c.saving.Store(false)
		for _, room := range resp.Rooms.Join {
			if room.StateAfter != nil {
				return errors.New("sync: state_after was not asked for")
			}
		}
		for roomID, room := range resp.Rooms.Join {
			for _, list := range [][]*event.Event{room.State.Events, room.Timeline.Events} {
				for _, evt := range list {
					if evt == nil || evt.StateKey == nil {
						continue
					}
					evt.RoomID, evt.Type.Class = roomID, event.StateEventType
					if evt.Content.ParseRaw(evt.Type) == nil {
						mautrix.UpdateStateStore(ctx, c.state, evt)
					}
				}
			}
		}
		for _, evt := range resp.ToDevice.Events {
			if evt == nil || evt.Type.Type != event.ToDeviceEncrypted.Type {
				continue
			}
			evt.Type.Class = event.ToDeviceEventType
			if evt.Content.ParseRaw(evt.Type) == nil {
				c.mach.HandleToDeviceEvent(ctx, evt)
			}
		}
		return c.store.failure()
	})
	if err != nil {
		c.store.note(err)
	}
	return c.check()
}

type wedged struct {
	user id.UserID
	key  id.SenderKey
}

// noteWedged is called inside of the transaction.
func (c *Client) noteWedged(_ context.Context, user id.UserID, key id.SenderKey) {
	c.wedgedLock.Lock()
	defer c.wedgedLock.Unlock()
	if user == c.owner && len(c.wedged) < 20 {
		c.wedged = append(c.wedged, wedged{user, key})
	}
}

// mendWedged starts a new olm session with a device of the owner whose messages
// cannot be read. It makes a request, so it runs after the transaction.
func (c *Client) mendWedged(ctx context.Context) {
	c.wedgedLock.Lock()
	list := c.wedged
	c.wedged = nil
	c.wedgedLock.Unlock()
	for _, w := range list {
		// for a key that it does not know, the library would ask the homeserver.
		device, err := c.store.FindDeviceByKey(ctx, w.user, w.key)
		if err != nil || device == nil || device.Deleted {
			continue
		}
		if gone, err := c.store.removed(ctx, w.user, device.SigningKey); err != nil || gone {
			continue
		}
		c.mach.UnwedgeDevice(ctx, w.user, w.key)
	}
}

// refill gives the homeserver new one-time keys. It is outside of the
// transaction: to forget a key that the homeserver has would be worse.
func (c *Client) refill(ctx context.Context, left int) error {
	if left >= 50 {
		return nil
	}
	if err := c.mach.ShareKeys(ctx, left); err != nil {
		return errors.Join(c.check(), fmt.Errorf("upload one-time keys: %w", err))
	}
	return c.check()
}

// judge is the gate, and the question that it can start, see askAgain. fresh
// says that the devices of the owner are newer than the event.
func (c *Client) judge(ctx context.Context, evt *event.Event, fresh *bool) (Message, Reason, error) {
	m, reason, err := c.gate(ctx, evt)
	if err == nil && (reason == UnknownDevice || reason == NotSigned) {
		session, err := c.store.GetGroupSession(ctx, evt.RoomID, evt.Content.AsEncrypted().SessionID)
		if err != nil || session == nil {
			return m, "", errors.Join(c.check(), err, errors.New("the key of an event is gone"))
		}
		writer := session.SenderKey
		maps.DeleteFunc(c.denied, func(_ id.SenderKey, at time.Time) bool { return time.Since(at) > askAgain })
		if _, known := c.denied[writer]; !known && !*fresh {
			select {
			case <-time.After(askGap - time.Since(c.asked)):
			case <-ctx.Done():
				return m, "", ctx.Err()
			}
			if err = c.fetchOwner(ctx); err != nil {
				return m, "", err
			}
			c.asked, *fresh = time.Now(), true
			m, reason, err = c.gate(ctx, evt)
		}
		if err == nil && reason != "" && *fresh {
			c.denied[writer] = time.Now()
		}
		return m, reason, errors.Join(err, ctx.Err())
	}
	// when ctx has ended, the library can take that for a fault of the event.
	return m, reason, errors.Join(err, ctx.Err())
}

func (c *Client) read(ctx context.Context, resp *mautrix.RespSync, fresh bool) (b Batch, err error) {
	for roomID, room := range resp.Rooms.Invite {
		for _, evt := range room.State.Events {
			if evt != nil && evt.Type.Type == event.StateMember.Type && evt.GetStateKey() == c.http.UserID.String() {
				b.Invites = append(b.Invites, Invite{roomID.String(), evt.Sender.String()})
			}
		}
	}
	for roomID, room := range resp.Rooms.Join {
		if c.pairing != nil && roomID.String() == c.pairing.Room {
			b.Gap = room.Timeline.Limited
		}
		for _, evt := range room.Timeline.Events {
			if evt == nil || evt.StateKey != nil || evt.Sender == c.http.UserID {
				continue
			}
			evt.RoomID = roomID
			m, reason, err := c.judge(ctx, evt, &fresh)
			if err != nil {
				return b, err
			}
			if reason != "" {
				b.Refused = append(b.Refused, Refusal{evt.ID.String(), reason})
			} else {
				b.Messages = append(b.Messages, m)
			}
			c.step("read")
		}
	}
	return b, c.check()
}

// Read asks for one event again, and puts it through the gate. It is for a
// message whose key was not there yet.
func (c *Client) Read(ctx context.Context, event string) (Message, Reason, error) {
	if err := c.check(); err != nil {
		return Message{}, "", err
	}
	if c.pairing == nil {
		return Message{}, NotPaired, nil
	}
	evt, err := c.http.GetEvent(ctx, id.RoomID(c.pairing.Room), id.EventID(event))
	if err != nil {
		return Message{}, "", fmt.Errorf("ask for an event: %w", err)
	}
	if evt == nil || evt.ID.String() != event {
		return Message{}, "", errors.New("ask for an event: the homeserver sent another one")
	}
	evt.RoomID = id.RoomID(c.pairing.Room) // the encryption has the room too
	return c.judge(ctx, evt, new(bool))
}
