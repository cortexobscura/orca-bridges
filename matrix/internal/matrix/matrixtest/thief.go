package matrixtest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"maunium.net/go/mautrix"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

// stolen is a phone of the owner. The thief has its keys, what the homeserver
// showed about it, and a login of the owner.
type stolen struct {
	*party
	public *mautrix.DeviceKeys
}

func (e Env) phone(ctx context.Context, owner *party, b *bot) (*stolen, error) {
	phone, err := e.another(ctx, owner)
	if err != nil {
		return nil, err
	}
	if err = owner.sign(ctx, phone); err != nil {
		return nil, err
	}
	phone.knows(ctx, b.room)
	event, err := phone.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return nil, err
	}
	if err = named("the phone", b.expect(ctx, event, passed)); err != nil {
		return nil, err
	}
	got, err := owner.QueryKeys(ctx, &mautrix.ReqQueryKeys{DeviceKeys: mautrix.DeviceKeysRequest{owner.UserID: {}}})
	if err != nil {
		return nil, err
	}
	public, found := got.DeviceKeys[owner.UserID][phone.DeviceID]
	if !found || len(public.Signatures[owner.UserID]) != 2 {
		return nil, errors.New("the phone has no signature of the owner")
	}
	public.Unsigned = nil
	return &stolen{phone, &public}, nil
}

// back logs the thief in under the name of the phone, which the owner has
// logged out. The thief brings the keys of the phone with the old signature, or
// other keys, and goes on with the keys of the phone.
func (e Env) back(ctx context.Context, owner *party, s *stolen, oldKeys bool) error {
	login, err := e.login(ctx, owner, s.DeviceID)
	if err != nil {
		return err
	}
	if login.DeviceID != s.DeviceID {
		return errors.New("the homeserver gave the login another name")
	}
	if oldKeys {
		_, err = login.UploadKeys(ctx, &mautrix.ReqUploadKeys{DeviceKeys: s.public})
	} else {
		err = login.begin(ctx)
	}
	s.AccessToken = login.AccessToken
	return err
}

// comesBack is the thief on an honest homeserver. The bot saw that the phone was
// gone, or it sees other keys under the name of the phone.
func (e Env) comesBack(ctx context.Context, oldKeys bool) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	phone, err := e.phone(ctx, owner, b)
	if err != nil {
		return err
	}
	if _, err = phone.Logout(ctx); err != nil {
		return err
	}
	if oldKeys {
		if err = b.quiet(ctx); err != nil {
			return err
		}
	}
	if err = e.back(ctx, owner, phone, oldKeys); err != nil {
		return err
	}
	return b.keepsOut(ctx, p, owner, phone.party)
}

// keepsOut checks that a device cannot write and gets no key: now, after a
// restart, and after a new pairing. Another device of the owner can write.
func (b *bot) keepsOut(ctx context.Context, p *proxy, owner, phone *party) error {
	keys := p.keysFor(phone.DeviceID)
	for i, what := range []string{"at once", "after a restart", "after a new pairing"} {
		if i == 1 {
			b.Close()
			if err := b.open(ctx, owner); err != nil {
				return err
			}
		}
		if i == 2 {
			if err := b.trust(ctx, owner.master()); err != nil {
				return err
			}
		}
		old, err := phone.say(ctx, b.room, "two")
		if err != nil {
			return err
		}
		if err = named(what+", an old session", b.expect(ctx, old, string(matrix.Removed))); err != nil {
			return err
		}
		event, err := phone.tell(ctx, b.room, b.user, "three")
		if err != nil {
			return err
		}
		if err = named(what+", a new session", b.expect(ctx, event, string(matrix.Removed))); err != nil {
			return err
		}
		good, err := owner.tell(ctx, b.room, b.user, "four")
		if err != nil {
			return err
		}
		if err = named(what+", the owner", b.expect(ctx, good, passed)); err != nil {
			return err
		}
		if _, err = b.key(ctx, owner, what); err != nil {
			return err
		}
		if n := p.keysFor(phone.DeviceID) - keys; n != 0 {
			return fmt.Errorf("%s, the phone got %d keys", what, n)
		}
	}
	// a broken message of the phone. the bot must not mend anything for it. the
	// library mends nothing when it has a session that is younger than an hour.
	key := phone.mach.OwnIdentity().IdentityKey
	b.Close()
	if err := b.sql(ctx, "DELETE FROM crypto_olm_session WHERE sender_key=?", key); err != nil {
		return err
	}
	if err := b.open(ctx, owner); err != nil {
		return err
	}
	claims := len(p.calls("/keys/claim"))
	if err := owner.garbage(ctx, b.user, key); err != nil {
		return err
	}
	if err := b.quiet(ctx); err != nil {
		return err
	}
	if n := len(p.calls("/keys/claim")) - claims; n != 0 {
		return errors.New("the bot started a session with the phone")
	}
	return nil
}

// killedRemoving kills the bot right after it has heard that the phone is gone.
// The next start sees only the thief under the name of the phone.
func (e Env) killedRemoving(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	phone, err := e.phone(ctx, owner, b)
	if err != nil {
		return err
	}
	before, err := b.key(ctx, owner, "before")
	if err != nil {
		return err
	}
	if n := p.keysFor(phone.DeviceID); n != 1 {
		return fmt.Errorf("the phone got %d keys while it was there, not 1", n)
	}
	if _, err = phone.Logout(ctx); err != nil {
		return err
	}
	b.Close()
	if err = (record{Pairing: b.pair, Want: 1}).save(b.dir); err != nil {
		return err
	}
	if killed, err := spawn(ctx, b.dir, "devices", 1); err != nil || !killed {
		return fmt.Errorf("the child was not killed: %w", orNil(err))
	}
	if err = e.back(ctx, owner, phone, true); err != nil {
		return err
	}
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	// an answer comes before the next sync.
	after, err := b.key(ctx, owner, "after")
	if err != nil {
		return err
	}
	if n := p.keysFor(phone.DeviceID); n != 1 || before == after {
		return fmt.Errorf("the phone got %d keys, and the key is still the same: %v", n, before == after)
	}
	return b.keepsOut(ctx, p, owner, phone.party)
}

// missing is a homeserver that leaves devices out of its answer. With none at
// all, the bot waits for a better answer. With one missing, that one is refused
// from then on, until the owner logs it in anew.
func (e Env) missing(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	phone, err := e.phone(ctx, owner, b)
	if err != nil {
		return err
	}
	name := owner.UserID.String()
	p.lie("/keys/query", func(o obj) {
		if all := sub(o, "device_keys"); all[name] != nil {
			all[name] = obj{}
		}
	})
	if _, err = e.another(ctx, owner); err != nil { // so the bot asks
		return err
	}
	token, err := b.savedToken(ctx)
	if err != nil {
		return err
	}
	failed := false
	for range 5 {
		if err = b.Next(ctx, time.Second, func(matrix.Batch) error { return nil }); err != nil {
			failed = true
			break
		}
		if token, err = b.savedToken(ctx); err != nil {
			return err
		}
	}
	if now, err := b.savedToken(ctx); err != nil || !failed || now != token {
		return fmt.Errorf("the bot took an answer with no device: %w", orNil(err))
	}
	p.lie("/keys/query", func(obj) {})
	event, err := phone.tell(ctx, b.room, b.user, "two")
	if err != nil {
		return err
	}
	if err = named("after an answer with no device", b.expect(ctx, event, passed)); err != nil {
		return err
	}

	p.lie("/keys/query", func(o obj) { delete(sub(sub(o, "device_keys"), name), phone.DeviceID.String()) })
	if _, err = e.another(ctx, owner); err != nil {
		return err
	}
	if err = b.quiet(ctx); err != nil {
		return err
	}
	p.lie("/keys/query", func(obj) {})
	if _, err = e.another(ctx, owner); err != nil {
		return err
	}
	if err = b.quiet(ctx); err != nil {
		return err
	}
	if err = b.keepsOut(ctx, p, owner, phone.party); err != nil {
		return err
	}
	anew, err := e.another(ctx, owner)
	if err != nil {
		return err
	}
	if err = owner.sign(ctx, anew); err != nil {
		return err
	}
	anew.knows(ctx, b.room)
	if event, err = anew.tell(ctx, b.room, b.user, "five"); err != nil {
		return err
	}
	return named("the phone, logged in anew", b.expect(ctx, event, passed))
}
