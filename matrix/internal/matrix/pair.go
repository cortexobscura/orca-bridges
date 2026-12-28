package matrix

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// Pairing is what the bridge keeps of the owner. It is no secret, but whoever
// can change it chooses the owner.
type Pairing struct {
	Room      string `json:"room"`
	Owner     string `json:"owner"`
	MasterKey string `json:"master_key"`
	// Word is the event with the word that ended the pairing. Nothing before it is
	// for the bot. It is empty for a pairing of an older version.
	Word string `json:"word_event,omitempty"`
}

// The ways in which a pairing fails.
var (
	ErrKeyForm   = errors.New("this is not a whole master key: it has 43 letters, digits, + and /")
	ErrOtherKey  = errors.New("the homeserver has another master key for the owner")
	ErrNoKey     = errors.New("the homeserver has no master key for the owner")
	ErrNoSigned  = errors.New("the owner has no device that is signed with this key")
	ErrNotPaired = errors.New("the bot is not paired with this owner")
)

// Pair compares the master key that the owner brought with the one that the
// homeserver has at this moment. When both are the same, it signs the key and
// returns the pairing, which counts when Use gets it. It writes nothing before
// the comparison.
func (c *Client) Pair(ctx context.Context, room, key string) (Pairing, error) {
	var none Pairing
	if err := c.check(); err != nil {
		return none, err
	}
	if !wholeKey(key) {
		return none, ErrKeyForm
	}
	got, err := c.query(ctx, c.owner)
	if err != nil {
		return none, err
	}
	if err = sameMaster(got, c.owner, id.Ed25519(key)); err != nil {
		return none, err
	}
	if err = c.fetchOwner(ctx); err != nil {
		return none, err
	}
	p := Pairing{Room: room, Owner: c.owner.String(), MasterKey: key}
	// the library asked again, so look at what it has now.
	saved, err := c.store.GetCrossSigningKeys(ctx, c.owner)
	if err != nil {
		return none, errors.Join(c.check(), err)
	}
	if saved[id.XSUsageMaster].Key.String() != key {
		return none, ErrOtherKey
	}
	if signed, err := c.signedDevices(ctx, id.TrustStateCrossSignedUntrusted); err != nil {
		return none, err
	} else if signed == 0 {
		return none, ErrNoSigned
	}
	if err = c.mach.SignUser(ctx, c.owner, id.Ed25519(key)); err != nil {
		return none, errors.Join(c.check(), fmt.Errorf("sign the owner: %w", err))
	}
	if signed, err := c.signedDevices(ctx, id.TrustStateCrossSignedVerified); err != nil {
		return none, err
	} else if signed == 0 {
		return none, errors.New("the signature of the bot does not count")
	}
	// the old identity may have the key of the old session.
	if err = c.store.RemoveOutboundGroupSession(ctx, id.RoomID(room)); err != nil {
		return none, errors.Join(c.check(), err)
	}
	if err = c.store.setProved(ctx, c.owner, key); err != nil {
		return none, errors.Join(c.check(), err)
	}
	return p, c.check()
}

// Proved returns the master key that the owner proved last to this identity of
// the bot, or nothing. That the homeserver shows it does not mean that the owner
// still uses it, so the owner must say so before it goes to Pair.
func (c *Client) Proved(ctx context.Context) (string, error) {
	key, err := c.store.proved(ctx, c.owner)
	return key, errors.Join(c.check(), err)
}

func wholeKey(key string) bool {
	b, err := base64.RawStdEncoding.Strict().DecodeString(key)
	return err == nil && len(key) == 43 && len(b) == 32
}

func sameMaster(got *mautrix.RespQueryKeys, owner id.UserID, key id.Ed25519) error {
	master, found := got.MasterKeys[owner]
	if !found {
		return ErrNoKey
	}
	if master.UserID != owner || !slices.Contains(master.Usage, id.XSUsageMaster) || len(master.Keys) != 1 ||
		master.Keys[id.NewKeyID(id.KeyAlgorithmEd25519, key.String())] != key {
		return ErrOtherKey
	}
	return nil
}

// signedDevices counts the devices of the owner with at least this trust. A
// device that is marked by hand is an error: nothing here makes such a mark.
func (c *Client) signedDevices(ctx context.Context, atLeast id.TrustState) (n int, err error) {
	devices, err := c.store.GetDevices(ctx, c.owner)
	if err != nil {
		return 0, errors.Join(c.check(), err)
	}
	for _, d := range devices {
		if d.Trust == id.TrustStateVerified {
			return 0, errors.New("a device of the owner is marked as verified by hand")
		}
		trust, err := c.mach.ResolveTrustContext(ctx, d)
		if err != nil {
			return 0, errors.Join(c.check(), err)
		}
		if trust >= atLeast {
			n++
		}
	}
	return n, c.check()
}

// Use sets the pairing that the bridge has saved.
func (c *Client) Use(p Pairing) error {
	if p.Room == "" || p.Owner != c.owner.String() || !wholeKey(p.MasterKey) {
		return ErrNotPaired
	}
	c.pairing = &p
	return nil
}

// Room is what the homeserver says about a room.
type Room struct {
	Encrypted bool
	Members   []string // joined and invited
	// Replaced says that there is a newer room for this one. The homeserver can make
	// that up, so nothing follows it.
	Replaced bool
}

// Look asks for the state of a room that the bot is in.
func (c *Client) Look(ctx context.Context, room string) (r Room, err error) {
	state, err := c.http.State(ctx, id.RoomID(room))
	if err != nil {
		return r, fmt.Errorf("ask for the room: %w", refusal(err))
	}
	if evt := state[event.StateEncryption][""]; evt != nil {
		content, ok := evt.Content.Parsed.(*event.EncryptionEventContent)
		r.Encrypted = ok && content.Algorithm == id.AlgorithmMegolmV1
	}
	r.Replaced = state[event.StateTombstone][""] != nil
	for kind := range state {
		if kind.Type == unreadable {
			r.Members = append(r.Members, "") // somebody can hide behind it
		}
	}
	for user, evt := range state[event.StateMember] {
		content, ok := evt.Content.Parsed.(*event.MemberEventContent)
		if !ok || content.Membership == event.MembershipJoin || content.Membership == event.MembershipInvite {
			r.Members = append(r.Members, user)
		}
	}
	slices.Sort(r.Members)
	return r, nil
}

// OnlyUs reports whether the room is encrypted and has the owner and the bot in
// it, and nobody else.
func (c *Client) OnlyUs(r Room) bool {
	us := []string{c.owner.String(), c.http.UserID.String()}
	slices.Sort(us)
	return r.Encrypted && slices.Equal(r.Members, us)
}

// Join follows an invite.
func (c *Client) Join(ctx context.Context, room string) error {
	_, err := c.http.JoinRoomByID(ctx, id.RoomID(room))
	return err
}

// Leave leaves a room, or refuses an invite. It is no error when the bot is not
// in the room and has no invite to it.
func (c *Client) Leave(ctx context.Context, room string) error {
	_, err := c.http.LeaveRoom(ctx, id.RoomID(room))
	if err == nil {
		return nil
	}
	// a homeserver has many answers for a room that it does not have.
	if out, err2 := c.outside(ctx, id.RoomID(room)); err2 == nil && out {
		return nil
	}
	return refusal(err)
}

// outside reports whether the homeserver says that the bot is not in the room, and
// has no open invite to it. Only a sync tells of an invite. This one has no token,
// so it has all of them, and the homeserver forgets nothing that the next batch
// must bring. Its answer goes nowhere else.
func (c *Client) outside(ctx context.Context, room id.RoomID) (bool, error) {
	in, err := c.http.JoinedRooms(ctx)
	if err != nil {
		return false, err
	}
	all, err := c.http.SyncRequest(context.WithValue(ctx, wanted{}, room.String()), 0, "", "", false, "")
	if err != nil {
		return false, err
	}
	if in == nil || all == nil || all.NextBatch == "" {
		return false, errors.New("the homeserver sent no whole answer")
	}
	_, invited := all.Rooms.Invite[room]
	_, joined := all.Rooms.Join[room]
	return !invited && !joined && !slices.Contains(in.JoinedRooms, room), nil
}
