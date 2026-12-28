// Package matrixtest proves the claims of docs/facts.md against a homeserver:
// one in this process, or a real one that the caller names. It plays the owner,
// a thief and a stranger with the library. No bridge imports it.
package matrixtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// party is one device of a person.
type party struct {
	*mautrix.Client
	mach     *crypto.OlmMachine
	password string
	token    string
	version  string // of its new rooms, or "" for the one of the homeserver
}

func random() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// account makes a throwaway account, with no keys.
func (e Env) account(ctx context.Context, name string) (*party, error) {
	c, err := mautrix.NewClient(e.URL, "", "")
	if err != nil {
		return nil, err
	}
	p := &party{Client: c, password: random()}
	req := &mautrix.ReqRegister[any]{Username: name + "-" + random(), Password: p.password}
	got, ui, err := c.Register(ctx, req)
	if got == nil && ui != nil {
		req.Auth = map[string]any{"type": "m.login.registration_token", "token": e.Token, "session": ui.Session}
		got, _, err = c.Register(ctx, req)
	}
	if err != nil {
		return nil, fmt.Errorf("register: %w", err)
	}
	c.UserID, c.DeviceID, c.AccessToken = got.UserID, got.DeviceID, got.AccessToken
	return p, nil
}

func (p *party) begin(ctx context.Context) error {
	state := mautrix.NewMemoryStateStore()
	p.StateStore = state
	p.mach = crypto.NewOlmMachine(p.Client, nil, crypto.NewMemoryStore(nil), state.(crypto.StateStore))
	if err := p.mach.Load(ctx); err != nil {
		return err
	}
	return p.mach.ShareKeys(ctx, 0)
}

// person makes an account with a signed device.
func (e Env) person(ctx context.Context, name string) (*party, error) {
	p, err := e.account(ctx, name)
	if err == nil {
		err = p.begin(ctx)
	}
	if err == nil {
		err = p.reset(ctx)
	}
	return p, err
}

// reset makes a new identity and signs this device with it.
func (p *party) reset(ctx context.Context) error {
	if err := p.identity(ctx); err != nil {
		return err
	}
	return p.mach.SignOwnDevice(ctx, p.mach.OwnIdentity())
}

func (p *party) identity(ctx context.Context) error {
	keys, err := p.mach.GenerateCrossSigningKeys()
	if err != nil {
		return err
	}
	return p.publish(ctx, keys)
}

func (p *party) publish(ctx context.Context, keys *crypto.CrossSigningKeysCache) error {
	err := p.mach.PublishCrossSigningKeys(ctx, keys, func(ui *mautrix.RespUserInteractive) any {
		return &mautrix.ReqUIAuthLogin{
			BaseAuthData: mautrix.BaseAuthData{Type: mautrix.AuthTypePassword, Session: ui.Session},
			User:         p.UserID.String(), Password: p.password,
		}
	})
	if err != nil {
		return fmt.Errorf("publish: %w", err)
	}
	return nil
}

func (p *party) master() string {
	return p.mach.GetCrossSigningKeys().MasterKey.PublicKey().String()
}

// another logs in a second device of the same person, which nobody signed.
func (e Env) another(ctx context.Context, p *party) (*party, error) {
	other, err := e.login(ctx, p, "")
	if err != nil {
		return nil, err
	}
	return other, other.begin(ctx)
}

// login is a new login of the same person, with no keys yet. It can ask for the
// name of a device that is gone.
func (e Env) login(ctx context.Context, p *party, name id.DeviceID) (*party, error) {
	c, err := mautrix.NewClient(e.URL, "", "")
	if err != nil {
		return nil, err
	}
	_, err = c.Login(ctx, &mautrix.ReqLogin{
		Type:       mautrix.AuthTypePassword,
		Identifier: mautrix.UserIdentifier{Type: mautrix.IdentifierTypeUser, User: p.UserID.String()},
		Password:   p.password, StoreCredentials: true, DeviceID: name,
	})
	if err != nil {
		return nil, fmt.Errorf("log in: %w", err)
	}
	return &party{Client: c, password: p.password}, nil
}

// sign signs another device of the same person.
func (p *party) sign(ctx context.Context, other *party) error {
	if _, err := p.mach.FetchKeys(ctx, []id.UserID{p.UserID}, true); err != nil {
		return err
	}
	return p.mach.SignOwnDevice(ctx, other.mach.OwnIdentity())
}

var megolm = &event.EncryptionEventContent{Algorithm: id.AlgorithmMegolmV1}

func (p *party) knows(ctx context.Context, room id.RoomID) {
	_ = p.StateStore.SetEncryptionEvent(ctx, room, megolm)
}

func (p *party) room(ctx context.Context, guests ...id.UserID) (id.RoomID, error) {
	got, err := p.CreateRoom(ctx, &mautrix.ReqCreateRoom{
		Preset: "trusted_private_chat", IsDirect: true, Invite: guests, RoomVersion: id.RoomVersion(p.version),
		InitialState: []*event.Event{{Type: event.StateEncryption, Content: event.Content{Parsed: megolm}}},
	})
	if err != nil {
		return "", err
	}
	p.knows(ctx, got.RoomID)
	return got.RoomID, nil
}

// share makes a new session and gives its key to all devices of these people.
func (p *party) share(ctx context.Context, room id.RoomID, to ...id.UserID) error {
	if err := p.mach.CryptoStore.RemoveOutboundGroupSession(ctx, room); err != nil {
		return err
	}
	return p.mach.ShareGroupSession(ctx, room, to)
}

func (p *party) seal(ctx context.Context, room id.RoomID, text string) (*event.EncryptedEventContent, error) {
	return p.mach.EncryptMegolmEvent(ctx, room, event.EventMessage,
		&event.MessageEventContent{MsgType: event.MsgText, Body: text})
}

func (p *party) put(ctx context.Context, room id.RoomID, sealed *event.EncryptedEventContent) (string, error) {
	got, err := p.SendMessageEvent(ctx, room, event.EventEncrypted, sealed)
	if err != nil {
		return "", err
	}
	return got.EventID.String(), nil
}

// say sends a text with the current session.
func (p *party) say(ctx context.Context, room id.RoomID, text string) (string, error) {
	sealed, err := p.seal(ctx, room, text)
	if err != nil {
		return "", err
	}
	return p.put(ctx, room, sealed)
}

// tell is share and say.
func (p *party) tell(ctx context.Context, room id.RoomID, to id.UserID, text string) (string, error) {
	if err := p.share(ctx, room, to); err != nil {
		return "", err
	}
	return p.say(ctx, room, text)
}

// catchUp takes the keys that came for this device.
func (p *party) catchUp(ctx context.Context) error {
	resp, err := p.SyncRequest(ctx, 0, p.token, "", false, "")
	if err != nil {
		return err
	}
	p.token = resp.NextBatch
	p.mach.ProcessSyncResponse(ctx, resp, "")
	return nil
}

// reads returns how often this device can read each text of a sender.
func (p *party) reads(ctx context.Context, room id.RoomID, from id.UserID) (texts map[string]int, sealed int, err error) {
	if err = p.catchUp(ctx); err != nil {
		return nil, 0, err
	}
	got, err := p.Messages(ctx, room, "", "", mautrix.DirectionBackward, nil, 100)
	if err != nil {
		return nil, 0, err
	}
	texts = map[string]int{}
	for _, evt := range got.Chunk {
		if evt.Sender != from || evt.Type.Type != event.EventEncrypted.Type {
			continue
		}
		sealed++
		evt.RoomID, evt.Type.Class = room, event.MessageEventType
		if err = evt.Content.ParseRaw(evt.Type); err != nil && !errors.Is(err, event.ErrContentAlreadyParsed) {
			return nil, 0, err
		}
		if clear, err := p.mach.DecryptMegolmEvent(ctx, evt); err == nil {
			texts[clear.Content.AsMessage().Body]++
		}
	}
	return texts, sealed, nil
}
