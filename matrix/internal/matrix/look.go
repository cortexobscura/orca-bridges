package matrix

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto/signatures"
	"maunium.net/go/mautrix/id"
)

// Saved is what a folder says about its login, with nothing secret in it.
type Saved struct {
	Homeserver, User string
	Device           string
	// LoggedIn is false before the first login was done.
	LoggedIn bool
	// MasterKey is the public key of the bot, or nothing before the end of Setup.
	MasterKey string
	// Old counts the devices that DropOld did not log out yet.
	Old int
}

// ReadSaved reads login.json. It needs no lock, because this file is always
// whole. found is false when there is none.
func ReadSaved(dir string) (s Saved, found bool, err error) {
	l, found, err := readLogin(dir)
	return Saved{l.Homeserver, l.User, l.Device, l.Token != "", l.MasterKey, len(l.Old)}, found, err
}

// Report is what the homeserver says now.
type Report struct {
	// OwnKey says that it shows the master key of the bot, and SignedDevice that
	// the device of the bot is there and signed with it.
	OwnKey, SignedDevice bool
	// Others counts the other devices of the bot account.
	Others int

	// The rest is about a pairing.

	// Owner is nil when it shows the paired master key for the owner, or it is
	// ErrOtherKey or ErrNoKey.
	Owner error
	// Signed counts the devices of the owner that Send would give a key to.
	Signed int
	// InRoom says that the bot is in the paired room.
	InRoom bool
	Room   Room
	OnlyUs bool
}

// Ask asks the homeserver about the bot and its pairing. It changes nothing, and
// uses no key and no sync. So it works while another process has the folder. k can
// be nil, and then nothing is compared with the key store.
func Ask(ctx context.Context, dir string, k *Keys, p *Pairing) (r Report, err error) {
	l, found, err := readLogin(dir)
	if err != nil {
		return r, err
	}
	if !found || l.Token == "" {
		return r, ErrNoLogin
	}
	c := &Client{login: l}
	if c.http, err = newHTTP(l.Homeserver); err != nil {
		return r, err
	}
	c.http.Client.Transport = guard{c}
	c.http.StateStore = nil
	c.http.UserID, c.http.DeviceID, c.http.AccessToken = id.UserID(l.User), id.DeviceID(l.Device), l.Token
	if r.Others, err = c.Others(ctx); err != nil {
		return r, err
	}
	own, err := c.queryOwn(ctx)
	if err != nil {
		return r, err
	}
	r.OwnKey = l.MasterKey != "" && sameMaster(own, c.http.UserID, id.Ed25519(l.MasterKey)) == nil
	_, signed := signedWith(own, c.http.UserID, id.Ed25519(l.MasterKey))[c.http.DeviceID]
	r.SignedDevice = r.OwnKey && signed
	if p == nil {
		return r, nil
	}
	c.owner = id.UserID(p.Owner)
	theirs, err := c.query(ctx, c.owner)
	if err != nil {
		return r, err
	}
	r.Owner = sameMaster(theirs, c.owner, id.Ed25519(p.MasterKey))
	for _, key := range signedWith(theirs, c.owner, id.Ed25519(p.MasterKey)) {
		if k == nil || !k.removed[removedKey{c.owner, key}] {
			r.Signed++
		}
	}
	in, err := c.http.JoinedRooms(ctx)
	if err != nil {
		return r, fmt.Errorf("ask for the rooms: %w", refusal(err))
	}
	if in == nil {
		return r, errors.New("ask for the rooms: the homeserver sent nothing")
	}
	if r.InRoom = slices.Contains(in.JoinedRooms, id.RoomID(p.Room)); r.InRoom {
		r.Room, err = c.Look(ctx, p.Room)
		r.OnlyUs = err == nil && c.OnlyUs(r.Room)
	}
	return r, err
}

// Others counts the devices of the bot account that are not this one.
func (c *Client) Others(ctx context.Context) (int, error) {
	names, err := c.devices(ctx)
	return len(slices.DeleteFunc(names, func(n string) bool { return n == c.login.Device })), err
}

func signedBy(own *mautrix.RespQueryKeys, user id.UserID, device id.DeviceID, signer id.Ed25519) bool {
	keys, known := own.DeviceKeys[user][device]
	if !known {
		return false
	}
	ok, err := signatures.VerifySignatureJSON(keys, user, signer.String(), signer)
	return err == nil && ok
}

// signedWith returns the keys of the devices that the master key stands behind:
// it signed the key that signed the device.
func signedWith(got *mautrix.RespQueryKeys, user id.UserID, master id.Ed25519) map[id.DeviceID]id.Ed25519 {
	list := map[id.DeviceID]id.Ed25519{}
	self := got.SelfSigningKeys[user]
	if ok, err := signatures.VerifySignatureJSON(self, user, master.String(), master); err != nil || !ok {
		return list
	}
	for name, device := range got.DeviceKeys[user] {
		key := device.Keys.GetEd25519(name)
		if ok, err := signatures.VerifySignatureJSON(device, user, name.String(), key); err != nil || !ok || device.DeviceID != name {
			continue
		}
		if signedBy(got, user, name, self.FirstKey()) {
			list[name] = key
		}
	}
	return list
}
