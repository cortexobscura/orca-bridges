package matrixtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

// notText sends what a signed device can write and what is no new text. An edit
// that passes would be a second order.
func (e Env) notText(ctx context.Context) error {
	owner, b, err := e.couple(ctx, e.URL)
	if err != nil {
		return err
	}
	defer b.end()
	if err = owner.share(ctx, b.room, b.user); err != nil {
		return err
	}
	first, err := owner.say(ctx, b.room, "one")
	if err != nil {
		return err
	}
	if err = named("a text", b.expect(ctx, first, passed)); err != nil {
		return err
	}
	text := func(change func(*event.MessageEventContent)) *event.MessageEventContent {
		m := &event.MessageEventContent{MsgType: event.MsgText, Body: "* two"}
		change(m)
		return m
	}
	edit := (&event.RelatesTo{}).SetReplace(id.EventID(first))
	newText := &event.MessageEventContent{MsgType: event.MsgText, Body: "two"}
	for _, c := range []struct {
		what    string
		kind    event.Type
		content any
	}{
		{"an edit", event.EventMessage, text(func(m *event.MessageEventContent) { m.RelatesTo, m.NewContent = edit, newText })},
		{"an edit with no new text", event.EventMessage, text(func(m *event.MessageEventContent) { m.RelatesTo = edit })},
		{"an edit of nothing", event.EventMessage, text(func(m *event.MessageEventContent) { m.NewContent = newText })},
		{"a notice", event.EventMessage, text(func(m *event.MessageEventContent) { m.MsgType = event.MsgNotice })},
		{"an emote", event.EventMessage, text(func(m *event.MessageEventContent) { m.MsgType = event.MsgEmote })},
		{"a sticker", event.EventSticker, text(func(*event.MessageEventContent) {})},
	} {
		sealed, err := owner.mach.EncryptMegolmEvent(ctx, b.room, c.kind, c.content)
		if err != nil {
			return err
		}
		sent, err := owner.put(ctx, b.room, sealed)
		if err != nil {
			return err
		}
		if err = named(c.what, b.expect(ctx, sent, string(matrix.NotText))); err != nil {
			return err
		}
	}
	// a text in the state of the room, which a homeserver can send again as new.
	sealed, err := owner.seal(ctx, b.room, "three")
	if err != nil {
		return err
	}
	state, err := owner.SendStateEvent(ctx, b.room, event.Type{Type: "m.room.encrypted", Class: event.StateEventType}, "", sealed)
	if err != nil {
		return err
	}
	last, err := owner.say(ctx, b.room, "four")
	if err != nil {
		return err
	}
	got, err := b.fates(ctx, last)
	if err != nil {
		return err
	}
	if got[last] != passed || got[state.EventID.String()] != "" {
		return fmt.Errorf("after a state event: %q, and the state event: %q", got[last], got[state.EventID.String()])
	}
	if _, reason, err := b.Read(ctx, state.EventID.String()); err != nil || reason != matrix.NotEncrypted {
		return fmt.Errorf("a state event, asked for: %q %w", reason, orNil(err))
	}
	return nil
}

// removed is about a thief who has the keys of a device of the owner, and a
// login of the owner. The owner has logged the device out.
func (e Env) removed(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	phone, err := e.another(ctx, owner)
	if err != nil {
		return err
	}
	if err = owner.sign(ctx, phone); err != nil {
		return err
	}
	phone.knows(ctx, b.room)
	event, err := phone.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return err
	}
	if err = named("the phone", b.expect(ctx, event, passed)); err != nil {
		return err
	}
	before, err := b.key(ctx, owner, "before")
	if err != nil {
		return err
	}
	if n := p.keysFor(phone.DeviceID); n != 1 {
		return fmt.Errorf("the phone got %d keys while it was there, not 1", n)
	}
	name := phone.DeviceID
	if _, err = phone.Logout(ctx); err != nil {
		return err
	}
	if err = b.quiet(ctx); err != nil {
		return err
	}
	login, err := e.login(ctx, owner, "")
	if err != nil {
		return err
	}
	phone.AccessToken = login.AccessToken
	// first with the session that the bot has, then with a new one.
	old, err := phone.say(ctx, b.room, "two")
	if err != nil {
		return err
	}
	if err = named("an old session of the removed device", b.expect(ctx, old, string(matrix.Removed))); err != nil {
		return err
	}
	if event, err = phone.tell(ctx, b.room, b.user, "three"); err != nil {
		return err
	}
	if err = named("a new session of the removed device", b.expect(ctx, event, string(matrix.Removed))); err != nil {
		return err
	}
	after, err := b.key(ctx, owner, "after")
	if err != nil {
		return err
	}
	if n := p.keysFor(name); n != 1 || before == after {
		return fmt.Errorf("the removed device got %d keys, and the key is still the same: %v", n, before == after)
	}

	// the keys of the phone come back under the name of the new login. the
	// library would find the old signature by the key.
	phone.DeviceID = login.DeviceID
	phone.mach.GetAccount().Shared = false
	if err = phone.mach.ShareKeys(ctx, 0); err != nil {
		return err
	}
	if err = b.quiet(ctx); err != nil {
		return err
	}
	if event, err = phone.tell(ctx, b.room, b.user, "four"); err != nil {
		return err
	}
	if err = named("the keys of the phone under a new name", b.expect(ctx, event, string(matrix.Removed))); err != nil {
		return err
	}
	if _, err = b.key(ctx, owner, "last"); err != nil {
		return err
	}
	if n := p.keysFor(login.DeviceID); n != 0 {
		return fmt.Errorf("the new name of the phone got %d keys", n)
	}
	return nil
}

// keysFor counts the encrypted messages of the bot to a device.
func (p *proxy) keysFor(device id.DeviceID) (n int) {
	for _, c := range p.calls("/sendToDevice/m.room.encrypted") {
		for _, devices := range sub(c.body, "messages") {
			if _, found := devices.(obj)[device.String()]; found {
				n++
			}
		}
	}
	return n
}

// key lets the bot send, and returns the session that the text is in.
func (b *bot) key(ctx context.Context, owner *party, transaction string) (id.SessionID, error) {
	sent, err := b.Send(ctx, transaction, "secret")
	if err != nil {
		return "", err
	}
	evt, err := owner.GetEvent(ctx, b.room, id.EventID(sent))
	if err != nil {
		return "", err
	}
	session, _ := evt.Content.Raw["session_id"].(string)
	if session == "" {
		return "", errors.New("the answer has no session")
	}
	return id.SessionID(session), nil
}

// newKey checks the new key after a pairing and after a change of the devices.
// The library makes one too, but only when it knows who is in the room.
func (e Env) newKey(ctx context.Context) error {
	owner, b, err := e.couple(ctx, e.URL)
	if err != nil {
		return err
	}
	defer b.end()
	forget := func() error { return b.sql(ctx, "DELETE FROM mx_user_profile") }
	one, err := b.key(ctx, owner, "one")
	if err != nil {
		return err
	}
	same, err := b.key(ctx, owner, "same")
	if err != nil {
		return err
	}
	if same != one {
		return errors.New("each answer has a new key, so this proves nothing")
	}
	if err = forget(); err != nil {
		return err
	}
	if _, err = e.another(ctx, owner); err != nil {
		return err
	}
	if err = b.quiet(ctx); err != nil {
		return err
	}
	two, err := b.key(ctx, owner, "two")
	if err != nil {
		return err
	}
	if two == one {
		return errors.New("a new device did not start a new key")
	}
	// the command that pairs again does not know the old pairing.
	b.Close()
	if err = forget(); err != nil {
		return err
	}
	pair := b.pair
	b.pair = matrix.Pairing{}
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	if err = b.quiet(ctx); err != nil {
		return err
	}
	if err = b.trust(ctx, pair.MasterKey); err != nil {
		return err
	}
	three, err := b.key(ctx, owner, "three")
	if err == nil && three == two {
		err = errors.New("the pairing did not start a new key")
	}
	return err
}

// twoDevices are signed one after the other, and the homeserver says nothing.
func (e Env) twoDevices(ctx context.Context) error {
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
	p.lie("/sync", func(o obj) { delete(o, "device_lists") })
	var fail atomic.Bool // the proxy reads it in its own goroutine
	fail.Store(true)
	p.cut("/keys/query", func(out []byte) []byte {
		if fail.Load() {
			return nil
		}
		return out
	})
	asked := len(p.calls("/keys/query"))
	for _, what := range []string{"the first new device", "the second new device"} {
		device, err := e.another(ctx, owner)
		if err != nil {
			return err
		}
		if err = owner.sign(ctx, device); err != nil {
			return err
		}
		device.knows(ctx, b.room)
		sent, err := device.tell(ctx, b.room, b.user, "one")
		if err != nil {
			return err
		}
		for fail.Load() {
			// the question fails, so nothing is decided and no token is saved.
			token, err := b.savedToken(ctx)
			if err != nil {
				return err
			}
			var took matrix.Batch
			err = b.Next(ctx, 5*time.Second, func(b matrix.Batch) error { took = b; return nil })
			now, err2 := b.savedToken(ctx)
			if err2 != nil {
				return err2
			}
			if len(took.Messages)+len(took.Refused) > 0 {
				return fmt.Errorf("the bot decided with no answer: %+v", took.Refused)
			}
			if err != nil {
				if now != token {
					return errors.New("the token was saved while the question was open")
				}
				fail.Store(false)
			}
		}
		if err = named(what, b.expect(ctx, sent, passed)); err != nil {
			return err
		}
	}
	calls := p.calls("/keys/query")[asked:]
	if len(calls) != 3 {
		return fmt.Errorf("%d questions, not 3", len(calls))
	}
	if gap := calls[2].at.Sub(calls[1].at); gap < 1900*time.Millisecond {
		return fmt.Errorf("two questions in %s", gap)
	}
	return nil
}

// savedToken is the token that is on the disk.
func (b *bot) savedToken(ctx context.Context) (token string, err error) {
	db, err := b.database()
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	err = db.QueryRowContext(ctx, "SELECT sync_token FROM crypto_account").Scan(&token)
	return token, err
}

// flood is a device that nobody signed, and that writes one text after the
// other. The owner writes between.
func (e Env) flood(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	unsigned, err := e.another(ctx, owner)
	if err != nil {
		return err
	}
	unsigned.knows(ctx, b.room)
	if err = b.quiet(ctx); err != nil {
		return err
	}
	if err = owner.share(ctx, b.room, b.user); err != nil {
		return err
	}
	asked := len(p.calls("/keys/query"))
	// one answer is enough for a new device and its text in the same batch.
	other, err := e.another(ctx, owner)
	if err != nil {
		return err
	}
	other.knows(ctx, b.room)
	first, err := other.tell(ctx, b.room, b.user, "first")
	if err != nil {
		return err
	}
	if err = b.expect(ctx, first, string(matrix.NotSigned)); err != nil {
		return err
	}
	if n := len(p.calls("/keys/query")) - asked; n != 1 {
		return fmt.Errorf("one new device started %d questions", n)
	}
	asked = len(p.calls("/keys/query"))
	start := time.Now()
	for range 6 {
		token, err := b.savedToken(ctx)
		if err != nil {
			return err
		}
		// a new session each time, so the memory must be of the device.
		bad, err := unsigned.tell(ctx, b.room, b.user, "bad")
		if err != nil {
			return err
		}
		good, err := owner.say(ctx, b.room, "good")
		if err != nil {
			return err
		}
		got, err := b.fates(ctx, bad, good)
		if err != nil {
			return err
		}
		if got[bad] != string(matrix.NotSigned) || got[good] != passed {
			return fmt.Errorf("the flood: %q, the owner: %q", got[bad], got[good])
		}
		if now, err := b.savedToken(ctx); err != nil || now == token {
			return fmt.Errorf("the flood holds the token: %w", orNil(err))
		}
	}
	if n := len(p.calls("/keys/query")) - asked; n > 1 && time.Since(start) < 25*time.Second {
		return fmt.Errorf("6 texts of one device started %d questions", n)
	}
	return nil
}

// lostAnswer cuts the answer to each upload of setup, one after the other.
func (e Env) lostAnswer(ctx context.Context) error {
	owner, err := e.person(ctx, "owner")
	if err != nil {
		return err
	}
	for _, again := range []string{"the same process", "a new process"} {
		for _, end := range []string{"/keys/upload", "/keys/device_signing/upload", "/keys/signatures/upload"} {
			if err = named(end+", then "+again, e.lostUpload(ctx, owner, end, again == "a new process")); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e Env) lostUpload(ctx context.Context, owner *party, end string, reopen bool) error {
	p := newProxy(e.URL)
	defer p.Close()
	p.cut(end, func([]byte) []byte { return nil })
	b, err := e.newBot(ctx, owner, p.URL)
	if b != nil {
		defer b.end()
	}
	if err == nil {
		return errors.New("setup did not notice the lost answer")
	}
	if b == nil || b.Client == nil {
		return err
	}
	p.cut(end, func(out []byte) []byte { return out })
	if reopen {
		b.Close()
		if err = b.open(ctx, owner); err != nil {
			return err
		}
	}
	if err = b.setup(ctx, ""); err != nil {
		return named("setup again", err)
	}
	// what the second setup found out must be on the disk.
	b.Close()
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	if err = b.meet(ctx, owner); err != nil {
		return err
	}
	if err = b.trust(ctx, owner.master()); err != nil {
		return err
	}
	event, err := owner.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return err
	}
	if err = b.expect(ctx, event, passed); err != nil {
		return err
	}
	// the owner used one key, so the bot has made a new one. it must not give the
	// others a second time.
	given := map[string]bool{}
	for _, c := range p.calls("/keys/upload") {
		for name := range sub(c.body, "one_time_keys") {
			if given[name] {
				return errors.New("the bot uploaded a one-time key two times")
			}
			given[name] = true
		}
	}
	if len(given) < 51 {
		return fmt.Errorf("only %d one-time keys, so this proves nothing", len(given))
	}
	return nil
}

// holes is a homeserver that sends null, another event, or less than it has.
func (e Env) holes(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	event, err := owner.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return err
	}
	p.lie("/sync", func(o obj) {
		rooms := sub(o, "rooms")
		if rooms == nil {
			rooms = obj{}
			o["rooms"] = rooms
		}
		for _, kind := range []string{"join", "invite", "leave", "knock"} {
			if sub(rooms, kind) == nil {
				rooms[kind] = obj{}
			}
			sub(rooms, kind)["!null:example.org"] = nil
		}
		for _, r := range sub(rooms, "join") {
			if line := sub(asObj(r), "timeline"); line != nil {
				line["events"] = append([]any{nil}, list(line["events"])...)
			}
		}
		if inbox := sub(o, "to_device"); inbox != nil {
			inbox["events"] = append([]any{nil}, list(inbox["events"])...)
		}
	})
	if err = named("a sync with null in it", b.expect(ctx, event, passed)); err != nil {
		return err
	}
	p.lie("/sync", func(obj) {})
	for _, answer := range []string{"null", "{}"} {
		p.cut("/sync", func([]byte) []byte { return []byte(answer) })
		took := false
		if err = b.Next(ctx, 0, func(matrix.Batch) error { took = true; return nil }); err == nil || took {
			return fmt.Errorf("the sync %s: %w", answer, orNil(err))
		}
		p.cut(event, func([]byte) []byte { return []byte(answer) })
		if _, _, err = b.Read(ctx, event); err == nil {
			return fmt.Errorf("the event %s was read", answer)
		}
	}
	p.cut("/sync", func(out []byte) []byte { return out })
	p.cut(event, func(out []byte) []byte { return out })

	// another event than the one that was asked for.
	other, err := owner.say(ctx, b.room, "two")
	if err != nil {
		return err
	}
	if err = b.expect(ctx, other, passed); err != nil {
		return err
	}
	p.lie(event, func(o obj) { o["event_id"] = other })
	if _, _, err = b.Read(ctx, event); err == nil {
		return errors.New("the bot asked for one event and took another")
	}
	return named("a gap", e.gap(ctx, p, owner, b))
}

func asObj(v any) obj { o, _ := v.(obj); return o }

// gap checks that the bridge hears of a gap in its room, and of no other one.
func (e Env) gap(ctx context.Context, p *proxy, owner *party, b *bot) error {
	other, err := owner.room(ctx, b.user)
	if err != nil {
		return err
	}
	if err = b.Join(ctx, other.String()); err != nil {
		return err
	}
	if err = b.quiet(ctx); err != nil {
		return err
	}
	for _, c := range []struct {
		room id.RoomID
		want bool
	}{{b.room, true}, {other, false}} {
		p.lie("/sync", func(o obj) {
			if line := sub(sub(sub(sub(o, "rooms"), "join"), c.room.String()), "timeline"); line != nil {
				line["limited"] = true
			}
		})
		for _, room := range []id.RoomID{b.room, other} {
			if _, err = owner.tell(ctx, room, b.user, "one"); err != nil {
				return err
			}
		}
		gap, seen := false, 0
		for range 20 {
			err = b.Next(ctx, 300*time.Millisecond, func(b matrix.Batch) error {
				gap, seen = gap || b.Gap, seen+len(b.Messages)+len(b.Refused)
				return nil
			})
			if err != nil {
				return err
			}
			if seen >= 2 {
				break
			}
		}
		if seen < 2 || gap != c.want {
			return fmt.Errorf("a cut in the paired room: %v, reported: %v, with %d events", c.want, gap, seen)
		}
	}
	return nil
}

// mended takes the olm sessions away from the bot. The next key cannot be read,
// and the bot must give the owner a new session for the one after it.
func (e Env) mended(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	sent, err := owner.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return err
	}
	if err = b.expect(ctx, sent, passed); err != nil {
		return err
	}
	b.Close()
	if err = b.sql(ctx, "DELETE FROM crypto_olm_session"); err != nil {
		return err
	}
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	if sent, err = owner.tell(ctx, b.room, b.user, "two"); err != nil {
		return err
	}
	if err = named("with no session", b.expect(ctx, sent, string(matrix.NoKey))); err != nil {
		return err
	}
	if err = owner.catchUp(ctx); err != nil {
		return err
	}
	owner.useLatest()
	if sent, err = owner.tell(ctx, b.room, b.user, "three"); err != nil {
		return err
	}
	if err = named("after the repair", b.expect(ctx, sent, passed)); err != nil {
		return err
	}
	// a key that no device has starts no work, or each message would.
	asked := len(p.calls("/keys/query"))
	if err = owner.garbage(ctx, b.user, owner.mach.OwnIdentity().IdentityKey[:42]+"0"); err != nil {
		return err
	}
	if sent, err = owner.say(ctx, b.room, "four"); err != nil {
		return err
	}
	if err = b.expect(ctx, sent, passed); err != nil {
		return err
	}
	if n := len(p.calls("/keys/query")) - asked; n != 0 {
		return fmt.Errorf("a message with an unknown key started %d questions", n)
	}
	return nil
}

// garbage sends the bot a message that it cannot read, and that names this key
// as the one of the sender.
func (p *party) garbage(ctx context.Context, to id.UserID, key id.IdentityKey) error {
	devices, err := p.mach.FetchKeys(ctx, []id.UserID{to}, true)
	if err != nil {
		return err
	}
	for name, d := range devices[to] {
		_, err = p.SendToDevice(ctx, event.ToDeviceEncrypted, &mautrix.ReqSendToDevice{
			Messages: map[id.UserID]map[id.DeviceID]*event.Content{to: {name: {Parsed: &event.EncryptedEventContent{
				Algorithm: id.AlgorithmOlmV1, SenderKey: key,
				OlmCiphertext: event.OlmCiphertexts{d.IdentityKey: {Type: id.OlmMsgTypeMsg, Body: "AwoAEAAiAA"}},
			}}}},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// useLatest writes with the olm session that was read last, as a client must.
// The memory store of the library takes the oldest one.
func (p *party) useLatest() {
	all := p.mach.CryptoStore.(*crypto.MemoryStore).Sessions
	for key, sessions := range all {
		all[key] = crypto.OlmSessionList{slices.MaxFunc(sessions, func(a, b *crypto.OlmSession) int {
			return a.LastDecryptedTime.Compare(b.LastDecryptedTime)
		})}
	}
}
