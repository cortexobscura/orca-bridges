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
	// the key of the answers went in the same save as the phone.
	if n, err := b.count(ctx, "crypto_megolm_outbound_session"); err != nil || n != 0 {
		return fmt.Errorf("%d keys of the answers are left: %w", n, orNil(err))
	}
	if err = b.quiet(ctx); err != nil {
		return err
	}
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

// loggedOut lets the owner log out everywhere, on an honest homeserver. The bot
// sends nothing until the owner has a device again, also after a restart.
func (e Env) loggedOut(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	if _, err = b.key(ctx, owner, "before"); err != nil {
		return err
	}
	// a homeserver that names no device one time, while nothing has changed.
	if err = b.quiet(ctx); err != nil {
		return err
	}
	none := func(o obj) { delete(sub(o, "device_keys"), owner.UserID.String()) }
	p.lie("/keys/query", none)
	if _, err = b.Pair(ctx, b.room.String(), owner.master()); !errors.Is(err, matrix.ErrNoneNamed) {
		return fmt.Errorf("a pairing with no device: %w", orNil(err))
	}
	if err = b.silent(ctx, p, "after one bad answer"); err != nil {
		return err
	}
	p.lie("/keys/query", func(obj) {})
	if err = b.quiet(ctx); err != nil {
		return err
	}
	if _, err = b.key(ctx, owner, "between"); err != nil {
		return named("after one bad answer", err)
	}

	if _, err = owner.Logout(ctx); err != nil {
		return err
	}
	stands := func(what string) error {
		if err := b.quiet(ctx); !errors.Is(err, matrix.ErrNoneNamed) {
			return fmt.Errorf("%s, the bot goes on with no device: %w", what, orNil(err))
		}
		return b.silent(ctx, p, what)
	}
	if err = stands("logged out"); err != nil {
		return err
	}
	b.Close()
	// with no session, a send would first give a new key to the devices.
	if err = b.sql(ctx, "DELETE FROM crypto_megolm_outbound_session"); err != nil {
		return err
	}
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	// an answer that waits can go out before the first sync.
	if err = b.silent(ctx, p, "after a restart"); err != nil {
		return err
	}
	// a question with no answer says nothing about the devices.
	p.cut("/keys/query", func([]byte) []byte { return nil })
	if err = b.quiet(ctx); err == nil || errors.Is(err, matrix.ErrNoneNamed) {
		return fmt.Errorf("a sync whose question fails: %w", orNil(err))
	}
	if err = b.silent(ctx, p, "after a sync whose question failed"); err != nil {
		return err
	}
	if _, err = b.Pair(ctx, b.room.String(), owner.master()); err == nil || errors.Is(err, matrix.ErrNoneNamed) {
		return fmt.Errorf("a pairing whose question fails: %w", orNil(err))
	}
	if err = b.silent(ctx, p, "after a pairing whose question failed"); err != nil {
		return err
	}
	p.cut("/keys/query", func(b []byte) []byte { return b })
	// a homeserver can also leave the owner out of its answer.
	p.lie("/keys/query", none)
	if err = stands("left out"); err != nil {
		return err
	}
	p.lie("/keys/query", func(obj) {})

	fresh, err := e.another(ctx, owner)
	if err != nil {
		return err
	}
	owner.AccessToken = fresh.AccessToken // only to sign the new device
	if err = owner.sign(ctx, fresh); err != nil {
		return err
	}
	if err = b.quiet(ctx); err != nil {
		return named("with a new device", err)
	}
	_, err = b.key(ctx, fresh, "again")
	return named("with a new device", err)
}

// firstSync is an owner who logs out everywhere while the bot is off, or whose
// logout the bot has heard of and not saved. What the bot knows from the disk
// would let an answer go to a lost phone.
func (e Env) firstSync(ctx context.Context) error {
	for _, heard := range []bool{false, true} {
		if err := named(fmt.Sprintf("the bot has heard of it: %v", heard), e.sendFirst(ctx, heard)); err != nil {
			return err
		}
	}
	return nil
}

// failedQuestion is a phone that the owner logs out while the bot runs. The
// homeserver tells of the change, but it does not answer the question about it.
func (e Env) failedQuestion(ctx context.Context) error {
	for _, killed := range []bool{false, true} {
		if err := named(fmt.Sprintf("the bot is killed before the question: %v", killed), e.inDoubt(ctx, killed)); err != nil {
			return err
		}
	}
	return nil
}

func (e Env) inDoubt(ctx context.Context, killed bool) error {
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
	if err = b.quiet(ctx); err != nil {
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
	if killed {
		b.Close()
		if err = (record{Pairing: b.pair, Want: 1}).save(b.dir); err != nil {
			return err
		}
		if killed, err := spawn(ctx, b.dir, "doubt", 1); err != nil || !killed {
			return fmt.Errorf("the child was not killed: %w", orNil(err))
		}
		if err = b.open(ctx, owner); err != nil {
			return err
		}
		if err = b.silent(ctx, p, "after the kill"); err != nil {
			return err
		}
	}
	p.cut("/keys/query", func([]byte) []byte { return nil })
	for _, what := range []string{"after a failed question", "after another one"} {
		if err = b.quiet(ctx); err == nil {
			return fmt.Errorf("%s, the sync is good", what)
		}
		if err = b.silent(ctx, p, what); err != nil {
			return err
		}
	}
	p.cut("/keys/query", func(out []byte) []byte { return out })
	if err = b.quiet(ctx); err != nil {
		return err
	}
	after, err := b.key(ctx, owner, "after")
	if err != nil {
		return err
	}
	if n := p.keysFor(phone.DeviceID); n != 1 || before == after {
		return fmt.Errorf("the phone got %d keys, and the key is still the same: %v", n, before == after)
	}
	return nil
}

func (e Env) sendFirst(ctx context.Context, heard bool) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	if err = b.quiet(ctx); err != nil {
		return err
	}
	b.Close()
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	refuses := func(what string, want error) error {
		before := len(p.calls("/send"))
		if _, err := b.Send(ctx, "first-"+random(), "secret"); !errors.Is(err, want) {
			return fmt.Errorf("%s: %w", what, orNil(err))
		}
		if n := len(p.calls("/send")) - before; n != 0 {
			return fmt.Errorf("%s, %d requests to send", what, n)
		}
		return nil
	}
	// nothing has changed, and the bot cannot know that.
	if err = refuses("the first send of a run", matrix.ErrNoSync); err != nil {
		return err
	}
	p.cut("/sync", func([]byte) []byte { return nil })
	if err = b.quiet(ctx); err == nil {
		return errors.New("a sync with no answer is good")
	}
	if err = refuses("after a failed sync", matrix.ErrNoSync); err != nil {
		return err
	}
	p.cut("/sync", func(out []byte) []byte { return out })
	// an answer to the sync is not enough: the whole batch must have a good end.
	forced := errors.New("forced")
	if err = b.Next(ctx, 0, func(matrix.Batch) error { return forced }); !errors.Is(err, forced) {
		return fmt.Errorf("a batch that was not saved: %w", orNil(err))
	}
	if err = refuses("after a batch that was not saved", matrix.ErrNoSync); err != nil {
		return err
	}
	// an answer can wait for this one, so it must not wait itself.
	if err = b.Next(ctx, time.Second, func(matrix.Batch) error { return nil }); err != nil {
		return err
	}
	if asked := p.query("/sync", "timeout"); asked[len(asked)-1] != "0" && asked[len(asked)-1] != "" {
		return errors.New("the first sync of a run waits for news")
	}
	if _, err = b.key(ctx, owner, "good"); err != nil {
		return named("after a good sync", err)
	}
	b.Close()

	if _, err = owner.Logout(ctx); err != nil {
		return err
	}
	if heard {
		if err = (record{Pairing: b.pair, Want: 1}).save(b.dir); err != nil {
			return err
		}
		if killed, err := spawn(ctx, b.dir, "asked", 1); err != nil || !killed {
			return fmt.Errorf("the child was not killed: %w", orNil(err))
		}
	}
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	want := matrix.ErrNoSync
	if heard {
		want = matrix.ErrNoneNamed // that is on the disk already
	}
	if err = refuses("after the logout", want); err != nil {
		return err
	}
	if err = b.quiet(ctx); !errors.Is(err, matrix.ErrNoneNamed) {
		return fmt.Errorf("the first sync after the logout: %w", orNil(err))
	}
	return refuses("after that sync", matrix.ErrNoneNamed)
}

// silent checks that Send refuses, and that nothing goes to the homeserver.
func (b *bot) silent(ctx context.Context, p *proxy, what string) error {
	before := len(p.calls("/send"))
	if _, err := b.Send(ctx, "silent-"+random(), "secret"); !errors.Is(err, matrix.ErrNoneNamed) {
		return fmt.Errorf("%s, a send with no device: %w", what, orNil(err))
	}
	if n := len(p.calls("/send")) - before; n != 0 {
		return fmt.Errorf("%s, %d requests to send", what, n)
	}
	return nil
}
