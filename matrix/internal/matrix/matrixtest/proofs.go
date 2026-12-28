package matrixtest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

// Env is where the proofs run.
type Env struct {
	URL   string
	Token string // for new accounts
	// Restart restarts the homeserver, hard with a kill. Without it, the proofs
	// that need it are not there.
	Restart func(ctx context.Context, hard bool) error
	// Runs is how often each kill is repeated.
	Runs int
	// Flood is how many messages of 60 KB the proof with the big answer sends, or 0
	// for as many as show it.
	Flood int
}

// Proof is one claim. Run returns why it is wrong.
type Proof struct {
	Name string
	Run  func(context.Context) error
	// Alone says that nothing else may run at this time.
	Alone bool
	// Long says that it waits for most of a minute, so it must be among the first.
	Long bool
}

// Proofs returns all of them. The number at the front is the one of the job.
func Proofs(e Env) []Proof {
	e.Runs = max(e.Runs, 1)
	list := []Proof{
		{Name: "10 an old wait for mail takes the answer", Long: true, Run: e.oldWait},
		{Name: "1 the right key pairs, any other does not", Run: e.pairing},
		{Name: "1 a homeserver that shows another key pairs nothing", Run: e.falseServer},
		{Name: "1 an owner with no signed device does not pair", Run: e.noSignedDevice},
		{Name: "2 the gate", Run: e.gate},
		{Name: "2 what is not a new text", Run: e.notText},
		{Name: "2 a device that the owner removed", Run: e.removed},
		{Name: "2 the old keys come back under the old name", Run: func(ctx context.Context) error { return e.comesBack(ctx, true) }},
		{Name: "2 other keys come under the old name", Run: func(ctx context.Context) error { return e.comesBack(ctx, false) }},
		{Name: "2 devices that are missing in one answer", Run: e.missing},
		{Name: "4 no answer while the owner has no device", Run: e.loggedOut},
		{Name: "4 no answer before the first sync of a run", Run: e.firstSync},
		{Name: "4 no answer after a change of the devices, until a good answer", Run: e.failedQuestion},
		{Name: "2 a forged sender", Run: e.forged},
		{Name: "2 forwarded keys", Run: e.forwarded},
		{Name: "3 one signature chain for each device, also after a reset", Run: e.chain},
		{Name: "3 a homeserver that does not tell of a new signature", Run: e.forgetful},
		{Name: "3 two new devices, and a question that fails", Run: e.twoDevices},
		{Name: "3 a device that nobody signed writes all the time", Run: e.flood},
		{Name: "4 each pairing starts a new key", Run: e.newKey},
		{Name: "4 who gets the keys of the bot", Run: e.keys},
		{Name: "5 a failed write saves nothing", Run: e.failedWrites},
		{Name: "5 setup goes on when an answer is lost", Run: e.lostAnswer},
		{Name: "5 answers with holes, and a gap", Run: e.holes},
		{Name: "5 a broken olm session is mended", Run: e.mended},
		{Name: "5 a new start goes on from the last token", Run: e.goesOn},
		{Name: "3 a new folder of the bot makes a new identity", Run: e.newFolder},
		{Name: "5 the password login, and setup two times", Run: e.logIn},
	}
	for _, step := range []string{"hash", "session", "account", "key", "commit", "refill", "read", "before state", "state", "token"} {
		for run := range e.Runs {
			list = append(list, Proof{
				Name: fmt.Sprintf("5 killed after %q, run %d", step, run+1),
				Run:  func(ctx context.Context) error { return e.killedReading(ctx, step, run) },
			})
		}
	}
	for run := range e.Runs {
		list = append(list, Proof{Name: fmt.Sprintf("2 killed after a removal, run %d", run+1), Run: e.killedRemoving})
	}
	for _, step := range sendSteps {
		for run := range e.Runs {
			list = append(list, Proof{
				Name: fmt.Sprintf("6 killed after %q, run %d", step, run+1),
				Run:  func(ctx context.Context) error { return e.killedSending(ctx, step) },
			})
		}
	}
	list = append(list, e.bridgeProofs()...)
	list = append(list, e.listenProofs()...)
	list = append(list, e.loopProofs()...)
	list = append(list, e.restartProofs()...)
	list = append(list, e.hostileProofs()...)
	if e.Restart != nil {
		for _, hard := range []bool{false, true} {
			list = append(list, Proof{
				Name: fmt.Sprintf("6 with a restart of the homeserver between, by a kill: %v", hard), Alone: true,
				Run: func(ctx context.Context) error { return e.killedAndRestarted(ctx, hard) },
			})
		}
	}
	return list
}

// bot is the side that is tested.
type bot struct {
	*matrix.Client
	dir  string
	user id.UserID
	room id.RoomID
	// token is the one of the bot, for requests that the bridge does not make.
	token, password string
	pair            matrix.Pairing
}

func (b *bot) end() {
	if b.Client != nil {
		b.Close()
	}
	_ = os.RemoveAll(b.dir)
}

func (e Env) newBot(ctx context.Context, owner *party, homeserver string) (*bot, error) {
	account, err := e.account(ctx, "bot")
	if err != nil {
		return nil, err
	}
	b := &bot{user: account.UserID, token: account.AccessToken, password: account.password}
	if b.dir, err = os.MkdirTemp("", "matrix-proof-"); err != nil {
		return nil, err
	}
	err = matrix.SaveLogin(ctx, b.dir, matrix.Login{Homeserver: homeserver, User: account.UserID.String(),
		Device: account.DeviceID.String(), Token: account.AccessToken})
	if err != nil {
		return b, err
	}
	if err = b.open(ctx, owner); err != nil {
		return b, err
	}
	return b, b.setup(ctx, "")
}

func (b *bot) setup(ctx context.Context, password string) error {
	_, err := b.Setup(ctx, matrix.Known(password))
	return err
}

func (b *bot) open(ctx context.Context, owner *party) (err error) {
	b.Client, err = matrix.Open(ctx, b.dir, matrix.Options{Owner: owner.UserID.String()})
	if err == nil && b.pair.Room != "" {
		err = b.Use(b.pair)
	}
	return err
}

// meet lets the bot follow the invite of the owner.
func (b *bot) meet(ctx context.Context, owner *party) (err error) {
	if b.room, err = owner.room(ctx, b.user); err != nil {
		return err
	}
	for range 20 {
		joined := false
		err = b.Next(ctx, time.Second, func(batch matrix.Batch) error {
			for _, i := range batch.Invites {
				if i.Room == b.room.String() && i.From == owner.UserID.String() {
					joined = true
					return b.Join(ctx, i.Room)
				}
			}
			return nil
		})
		if err != nil || joined {
			break
		}
	}
	if err != nil {
		return err
	}
	look, err := b.Look(ctx, b.room.String())
	if err != nil {
		return err
	}
	if !b.OnlyUs(look) {
		return fmt.Errorf("the room is not only for two: %+v", look)
	}
	return nil
}

func (b *bot) trust(ctx context.Context, key string) (err error) {
	p, err := b.Pair(ctx, b.room.String(), key)
	if err != nil {
		return err
	}
	b.pair = p
	return b.Use(p)
}

// couple makes an owner and a bot that are paired.
func (e Env) couple(ctx context.Context, homeserver string) (*party, *bot, error) {
	owner, err := e.person(ctx, "owner")
	if err != nil {
		return nil, nil, err
	}
	b, err := e.newBot(ctx, owner, homeserver)
	if err == nil {
		err = b.meet(ctx, owner)
	}
	if err == nil {
		err = b.trust(ctx, owner.master())
	}
	if err != nil && b != nil {
		b.end()
	}
	return owner, b, err
}

const passed = "passed"

// fates waits until the bot has decided about these events.
func (b *bot) fates(ctx context.Context, events ...string) (map[string]string, error) {
	got := map[string]string{}
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); {
		err := b.Next(ctx, 300*time.Millisecond, func(batch matrix.Batch) error {
			for _, m := range batch.Messages {
				got[m.Event] = passed
			}
			for _, r := range batch.Refused {
				got[r.Event] = string(r.Reason)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(events, func(e string) bool { return got[e] == "" }) {
			return got, nil
		}
	}
	return nil, errors.New("the bot did not get all events")
}

func (b *bot) expect(ctx context.Context, event string, want string) error {
	got, err := b.fates(ctx, event)
	if err == nil && got[event] != want {
		err = fmt.Errorf("want %q, got %q", want, got[event])
	}
	return err
}

func named(what string, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

func (e Env) pairing(ctx context.Context) error {
	owner, err := e.person(ctx, "owner")
	if err != nil {
		return err
	}
	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	b, err := e.newBot(ctx, owner, e.URL)
	if b != nil {
		defer b.end()
	}
	if err != nil {
		return err
	}
	if err = b.meet(ctx, owner); err != nil {
		return err
	}
	right := owner.master()
	flipped := "A" + right[1:]
	if right[0] == 'A' {
		flipped = "B" + right[1:]
	}
	for _, c := range []struct {
		what, key string
		want      error
	}{
		{"no key", "", matrix.ErrKeyForm},
		{"a short key", right[:42], matrix.ErrKeyForm},
		{"a long key", right + "A", matrix.ErrKeyForm},
		{"a key with a space", " " + right, matrix.ErrKeyForm},
		{"a key with one other letter", flipped, matrix.ErrOtherKey},
		{"the key of another user", stranger.master(), matrix.ErrOtherKey},
		{"the key of the bot", b.MasterKey(), matrix.ErrOtherKey},
		{"the key of a device", owner.mach.OwnIdentity().SigningKey.String(), matrix.ErrOtherKey},
	} {
		if err = b.trust(ctx, c.key); !errors.Is(err, c.want) {
			return fmt.Errorf("%s: %w", c.what, orNil(err))
		}
	}
	if _, err = b.Send(ctx, "early", "text"); !errors.Is(err, matrix.ErrNotPaired) {
		return fmt.Errorf("a text before the pairing: %w", orNil(err))
	}
	early, err := owner.tell(ctx, b.room, b.user, "early")
	if err != nil {
		return err
	}
	if err = named("before the pairing", b.expect(ctx, early, string(matrix.NotPaired))); err != nil {
		return err
	}
	if n, err := b.count(ctx, "crypto_cross_signing_signatures WHERE signed_user_id=? AND signer_user_id=?", owner.UserID, b.user); err != nil || n != 0 {
		return fmt.Errorf("a failed pairing left %d signatures: %w", n, orNil(err))
	}
	if err = named("the right key", b.trust(ctx, right)); err != nil {
		return err
	}
	event, err := owner.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return err
	}
	return named("after the pairing", b.expect(ctx, event, passed))
}

// noSignedDevice is an owner with the right master key, whose device it did not
// sign.
func (e Env) noSignedDevice(ctx context.Context) error {
	owner, err := e.account(ctx, "owner")
	if err == nil {
		err = owner.begin(ctx)
	}
	if err == nil {
		err = owner.identity(ctx)
	}
	if err != nil {
		return err
	}
	b, err := e.newBot(ctx, owner, e.URL)
	if b != nil {
		defer b.end()
	}
	if err != nil {
		return err
	}
	if err = b.meet(ctx, owner); err != nil {
		return err
	}
	if err = b.trust(ctx, owner.master()); !errors.Is(err, matrix.ErrNoSigned) {
		return orNil(err)
	}
	return nil
}

func orNil(err error) error {
	if err == nil {
		return errors.New("no error")
	}
	return err
}

func (e Env) falseServer(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, err := e.person(ctx, "owner")
	if err != nil {
		return err
	}
	thief, err := e.person(ctx, "thief")
	if err != nil {
		return err
	}
	b, err := e.newBot(ctx, owner, p.URL)
	if b != nil {
		defer b.end()
	}
	if err != nil {
		return err
	}
	if err = b.meet(ctx, owner); err != nil {
		return err
	}
	name := owner.UserID.String()
	for what, change := range map[string]func(obj){
		"another key": func(o obj) {
			sub(sub(o, "master_keys"), name)["keys"] = obj{"ed25519:" + thief.master(): thief.master()}
		},
		"two keys": func(o obj) {
			sub(sub(sub(o, "master_keys"), name), "keys")["ed25519:"+thief.master()] = thief.master()
		},
		"another name on the key": func(o obj) { sub(sub(o, "master_keys"), name)["user_id"] = thief.UserID.String() },
	} {
		p.lie("/keys/query", change)
		if err = b.trust(ctx, owner.master()); !errors.Is(err, matrix.ErrOtherKey) {
			return fmt.Errorf("%s: %w", what, orNil(err))
		}
	}
	// pair asks two times. the second answer must not get past the first.
	looks := 0
	p.lie("/keys/query", func(o obj) {
		if looks++; looks > 1 {
			sub(sub(o, "master_keys"), name)["keys"] = obj{"ed25519:" + thief.master(): thief.master()}
		}
	})
	if err = b.trust(ctx, owner.master()); !errors.Is(err, matrix.ErrOtherKey) || looks != 2 {
		return fmt.Errorf("another key in answer %d: %w", looks, orNil(err))
	}
	p.lie("/keys/query", func(o obj) { delete(sub(o, "master_keys"), name) })
	if err = b.trust(ctx, owner.master()); !errors.Is(err, matrix.ErrNoKey) {
		return fmt.Errorf("no key: %w", orNil(err))
	}
	if n := len(p.calls("/keys/signatures/upload")); n != 1 {
		return fmt.Errorf("the bot uploaded %d signatures, and only the one of its device is right", n)
	}
	p.lie("/keys/query", func(obj) {})
	return named("the truth", b.trust(ctx, owner.master()))
}

func (e Env) gate(ctx context.Context) error {
	owner, b, err := e.couple(ctx, e.URL)
	if err != nil {
		return err
	}
	defer b.end()
	unsigned, err := e.another(ctx, owner)
	if err != nil {
		return err
	}
	unsigned.knows(ctx, b.room)
	first, err := owner.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return err
	}
	if err = named("a signed device", b.expect(ctx, first, passed)); err != nil {
		return err
	}
	bad, err := unsigned.tell(ctx, b.room, b.user, "two")
	if err != nil {
		return err
	}
	if err = named("a device that nobody signed", b.expect(ctx, bad, string(matrix.NotSigned))); err != nil {
		return err
	}
	plain, err := owner.SendText(ctx, b.room, "three")
	if err != nil {
		return err
	}
	if err = named("a text with no encryption", b.expect(ctx, plain.EventID.String(), string(matrix.NotEncrypted))); err != nil {
		return err
	}
	sealed, err := owner.seal(ctx, b.room, "four")
	if err != nil {
		return err
	}
	one, err := owner.put(ctx, b.room, sealed)
	if err != nil {
		return err
	}
	two, err := owner.put(ctx, b.room, sealed)
	if err != nil {
		return err
	}
	got, err := b.fates(ctx, one, two)
	if err != nil {
		return err
	}
	if got[one] != passed || got[two] != string(matrix.Replayed) {
		return fmt.Errorf("the same ciphertext two times: %q and %q", got[one], got[two])
	}
	// the same event again passes the library, so the bridge needs its record.
	again, err := b.Read(ctx, one)
	if err != nil || again.Reason != "" || again.Event != one || again.Index != 1 || again.Session == "" {
		return fmt.Errorf("the same event again: %+v %w", again, orNil(err))
	}
	if err = owner.share(ctx, b.room); err != nil { // with nobody
		return err
	}
	silent, err := owner.seal(ctx, b.room, "six")
	if err != nil {
		return err
	}
	lost, err := owner.put(ctx, b.room, silent)
	if err != nil {
		return err
	}
	if err = named("a text with no key", b.expect(ctx, lost, string(matrix.NoKey))); err != nil {
		return err
	}
	// another room of the same owner.
	other, err := owner.room(ctx, b.user)
	if err == nil {
		err = b.Join(ctx, other.String())
	}
	if err != nil {
		return err
	}
	elsewhere, err := owner.tell(ctx, other, b.user, "seven")
	if err != nil {
		return err
	}
	if err = named("another room", b.expect(ctx, elsewhere, string(matrix.OtherRoom))); err != nil {
		return err
	}
	// after the signature of the owner, the other device passes, with no pairing.
	if err = owner.sign(ctx, unsigned); err != nil {
		return err
	}
	good, err := unsigned.tell(ctx, b.room, b.user, "eight")
	if err != nil {
		return err
	}
	return named("the device after its signature", b.expect(ctx, good, passed))
}

func (e Env) forged(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	thief, err := e.person(ctx, "thief")
	if err != nil {
		return err
	}
	if _, err = owner.InviteUser(ctx, b.room, inviteOf(thief)); err != nil {
		return err
	}
	if _, err = thief.JoinRoomByID(ctx, b.room); err != nil {
		return err
	}
	thief.knows(ctx, b.room)
	event, err := thief.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return err
	}
	if err = named("the thief with the own name", b.expect(ctx, event, string(matrix.OtherSender))); err != nil {
		return err
	}
	// now the homeserver says that the owner wrote it: first only in the room,
	// then also around the key.
	name, from := owner.UserID.String(), thief.UserID.String()
	rename := func(events any) {
		for _, evt := range list(events) {
			if o := evt.(obj); str(o, "sender") == from {
				o["sender"] = name
			}
		}
	}
	inRoom := func(o obj) {
		for _, r := range sub(sub(o, "rooms"), "join") {
			rename(sub(r.(obj), "timeline")["events"])
		}
	}
	p.lie("/sync", inRoom)
	if event, err = thief.tell(ctx, b.room, b.user, "two"); err != nil {
		return err
	}
	if err = named("a forged sender in the room", b.expect(ctx, event, string(matrix.NoKey))); err != nil {
		return err
	}
	p.lie("/sync", func(o obj) { inRoom(o); rename(sub(o, "to_device")["events"]) })
	if event, err = thief.tell(ctx, b.room, b.user, "three"); err != nil {
		return err
	}
	if err = named("a forged sender of the key too", b.expect(ctx, event, string(matrix.NoKey))); err != nil {
		return err
	}
	// the thief helps, and says the same inside of the encryption. then the key gets
	// in, and only the device tells who it is.
	thief.Client.UserID = owner.UserID
	thief.mach = crypto.NewOlmMachine(thief.Client, nil, thief.mach.CryptoStore, thief.mach.StateStore) // the old one remembers its name
	if err = thief.mach.Load(ctx); err != nil {
		return err
	}
	if event, err = thief.tell(ctx, b.room, b.user, "with help"); err != nil {
		return err
	}
	if err = named("a forged sender in the encryption too", b.expect(ctx, event, string(matrix.UnknownDevice))); err != nil {
		return err
	}
	// and it adds the device of the thief to the list of the owner.
	p.lie("/sync", func(o obj) {
		inRoom(o)
		rename(sub(o, "to_device")["events"])
		lists := sub(o, "device_lists")
		if lists == nil {
			lists = obj{}
			o["device_lists"] = lists
		}
		lists["changed"] = []string{name}
	})
	p.lie("/keys/query", func(o obj) {
		all := sub(o, "device_keys")
		if mine := sub(all, name); mine != nil {
			mine[thief.DeviceID.String()] = obj{
				"user_id": name, "device_id": thief.DeviceID.String(), "algorithms": []string{},
				"keys": obj{
					"curve25519:" + thief.DeviceID.String(): thief.mach.OwnIdentity().IdentityKey.String(),
					"ed25519:" + thief.DeviceID.String():    thief.mach.OwnIdentity().SigningKey.String(),
				},
			}
		}
	})
	if event, err = thief.tell(ctx, b.room, b.user, "four"); err != nil {
		return err
	}
	got, err := b.fates(ctx, event)
	if err != nil {
		return err
	}
	if got[event] != string(matrix.UnknownDevice) && got[event] != string(matrix.NotSigned) {
		return fmt.Errorf("the device of the thief in the list of the owner: %q", got[event])
	}
	good, err := owner.tell(ctx, b.room, b.user, "five")
	if err != nil {
		return err
	}
	return named("the owner, with the lies on", b.expect(ctx, good, passed))
}

func inviteOf(p *party) *mautrix.ReqInviteUser { return &mautrix.ReqInviteUser{UserID: p.UserID} }

// forward gives the bot the key of a session, as a device that has it can.
func forward(ctx context.Context, from, writer *party, b *bot, room id.RoomID, session id.SessionID) error {
	s, err := writer.mach.CryptoStore.GetGroupSession(ctx, room, session)
	if err != nil || s == nil {
		return fmt.Errorf("no session to forward: %w", orNil(err))
	}
	key, err := s.Internal.Export(s.Internal.FirstKnownIndex())
	if err != nil {
		return err
	}
	devices, err := from.mach.FetchKeys(ctx, []id.UserID{b.user}, true)
	if err != nil {
		return err
	}
	own := writer.mach.OwnIdentity()
	for _, d := range devices[b.user] {
		err = from.mach.SendEncryptedToDevice(ctx, d, event.ToDeviceForwardedRoomKey, event.Content{
			Parsed: &event.ForwardedRoomKeyEventContent{
				RoomKeyEventContent: event.RoomKeyEventContent{
					Algorithm: id.AlgorithmMegolmV1, RoomID: room, SessionID: session, SessionKey: string(key),
				},
				SenderKey: own.IdentityKey, SenderClaimedKey: own.SigningKey, ForwardingKeyChain: []string{},
			},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (e Env) forwarded(ctx context.Context) error {
	owner, b, err := e.couple(ctx, e.URL)
	if err != nil {
		return err
	}
	defer b.end()
	second, err := e.another(ctx, owner)
	if err != nil {
		return err
	}
	if err = owner.sign(ctx, second); err != nil {
		return err
	}
	for what, from := range map[string]*party{"another signed device": second, "the writer itself": owner} {
		if err = owner.share(ctx, b.room); err != nil {
			return err
		}
		sealed, err := owner.seal(ctx, b.room, "one")
		if err != nil {
			return err
		}
		if err = forward(ctx, from, owner, b, b.room, sealed.SessionID); err != nil {
			return err
		}
		event, err := owner.put(ctx, b.room, sealed)
		if err != nil {
			return err
		}
		if err = named("a key forwarded by "+what, b.expect(ctx, event, string(matrix.NotDirect))); err != nil {
			return err
		}
	}
	return nil
}

func (e Env) chain(ctx context.Context) error {
	owner, b, err := e.couple(ctx, e.URL)
	if err != nil {
		return err
	}
	defer b.end()
	second, err := e.another(ctx, owner)
	if err != nil {
		return err
	}
	if err = owner.sign(ctx, second); err != nil {
		return err
	}
	second.knows(ctx, b.room)
	both := func(want string) error {
		for what, p := range map[string]*party{"the first device": owner, "the second device": second} {
			event, err := p.tell(ctx, b.room, b.user, "text "+random())
			if err != nil {
				return err
			}
			if err = named(what, b.expect(ctx, event, want)); err != nil {
				return err
			}
		}
		n, err := b.count(ctx, "crypto_device WHERE trust<>0")
		if err == nil && n != 0 {
			err = fmt.Errorf("%d devices have a mark", n)
		}
		return err
	}
	if err = named("after the pairing", both(passed)); err != nil {
		return err
	}
	old := owner.master()
	if err = owner.reset(ctx); err != nil {
		return err
	}
	if err = owner.sign(ctx, second); err != nil {
		return err
	}
	if err = named("after a reset", both(string(matrix.OwnerChanged))); err != nil {
		return err
	}
	if _, err = b.Send(ctx, "after-reset", "secret"); !errors.Is(err, matrix.ErrOwnerChanged) {
		return fmt.Errorf("an answer after a reset: %w", orNil(err))
	}
	if err = b.trust(ctx, old); !errors.Is(err, matrix.ErrOtherKey) {
		return fmt.Errorf("the old key after a reset: %w", orNil(err))
	}
	if err = named("still not paired", both(string(matrix.OwnerChanged))); err != nil {
		return err
	}
	if err = named("the new key", b.trust(ctx, owner.master())); err != nil {
		return err
	}
	if err = named("after the new pairing", both(passed)); err != nil {
		return err
	}
	// a mark that something else made counts for nothing.
	if err = b.sql(ctx, "UPDATE crypto_device SET trust=300 WHERE user_id=?", owner.UserID); err != nil {
		return err
	}
	event, err := owner.tell(ctx, b.room, b.user, "marked")
	if err != nil {
		return err
	}
	if err = named("a device that is marked by hand", b.expect(ctx, event, string(matrix.NotSigned))); err != nil {
		return err
	}
	if _, err = b.Send(ctx, "marked", "secret"); err == nil {
		return errors.New("the bot sent to a device that is marked by hand")
	}
	return nil
}

// forgetful is about a homeserver that does not say that the devices of the
// owner have changed.
func (e Env) forgetful(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	second, err := e.another(ctx, owner)
	if err != nil {
		return err
	}
	second.knows(ctx, b.room)
	if err = b.quiet(ctx); err != nil {
		return err
	}
	if n, err := b.count(ctx, "crypto_device WHERE user_id=?", owner.UserID); err != nil || n != 2 {
		return fmt.Errorf("the bot knows %d devices of the owner, not 2: %w", n, orNil(err))
	}
	p.lie("/sync", func(o obj) { delete(o, "device_lists") })
	if err = owner.sign(ctx, second); err != nil {
		return err
	}
	event, err := second.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return err
	}
	return b.expect(ctx, event, passed)
}

func (e Env) keys(ctx context.Context) error {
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
	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	if _, err = owner.InviteUser(ctx, b.room, inviteOf(stranger)); err != nil {
		return err
	}
	if _, err = stranger.JoinRoomByID(ctx, b.room); err != nil {
		return err
	}
	// a text of the owner, after which the bot knows all this.
	event, err := owner.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return err
	}
	if err = b.expect(ctx, event, passed); err != nil {
		return err
	}
	look, err := b.Look(ctx, b.room.String())
	if err != nil {
		return err
	}
	if b.OnlyUs(look) || len(look.Members) != 3 {
		return fmt.Errorf("the bot does not see the third member: %+v", look)
	}
	sent, err := b.Send(ctx, "answer", "secret")
	if err != nil {
		return err
	}
	for who, device := range map[string]*party{"the stranger": stranger, "the unsigned device": unsigned, "the signed device": owner} {
		texts, sealed, err := device.reads(ctx, b.room, b.user)
		if err != nil {
			return err
		}
		if want := map[bool]int{true: 1}[device == owner]; sealed != 1 || texts["secret"] != want {
			return fmt.Errorf("%s: %d events, reads %d of them", who, sealed, texts["secret"])
		}
	}
	// each of them asks for the key.
	evt, err := owner.GetEvent(ctx, b.room, id.EventID(sent))
	if err != nil {
		return err
	}
	session := id.SessionID(evt.Content.Raw["session_id"].(string))
	var asked atomic.Int32
	p.lie("/sync", func(o obj) {
		for _, one := range list(sub(o, "to_device")["events"]) {
			if str(one.(obj), "type") == "m.room_key_request" {
				asked.Add(1)
			}
		}
	})
	for _, device := range []*party{stranger, unsigned, owner} {
		err = device.mach.SendRoomKeyRequest(ctx, b.room, "", session, "", map[id.UserID][]id.DeviceID{b.user: {"*"}})
		if err != nil {
			return err
		}
	}
	if event, err = owner.tell(ctx, b.room, b.user, "two"); err != nil {
		return err
	}
	if err = b.expect(ctx, event, passed); err != nil {
		return err
	}
	if n := asked.Load(); n != 3 {
		return fmt.Errorf("the bot got %d requests for the key, not 3", n)
	}
	for _, device := range []*party{stranger, unsigned} {
		if texts, _, err := device.reads(ctx, b.room, b.user); err != nil || len(texts) > 0 {
			return fmt.Errorf("after a request, somebody reads %d texts: %w", len(texts), orNil(err))
		}
	}
	// the library would ask for the keys of a stranger before it says no.
	for _, c := range p.calls("/keys/query") {
		for name := range sub(c.body, "device_keys") {
			if name != owner.UserID.String() && name != b.user.String() {
				return errors.New("a request of a stranger started work in the bot")
			}
		}
	}
	// and what the bot really sent: encrypted messages for one device alone.
	for _, c := range p.calls("/sendToDevice/m.room.encrypted") {
		for name, devices := range sub(c.body, "messages") {
			to := slices.Collect(maps.Keys(devices.(obj)))
			if name != owner.UserID.String() || len(to) != 1 || to[0] != owner.DeviceID.String() {
				return fmt.Errorf("the bot sent a key to %d devices, not only to the signed one", len(to))
			}
		}
	}
	return nil
}

// database opens the store of a bot next to the bot.
func (b *bot) database() (*sql.DB, error) {
	where := url.URL{Scheme: "file", OmitHost: true, Path: filepath.Join(b.dir, "crypto.db"), RawQuery: "_pragma=busy_timeout(5000)"}
	return sql.Open("sqlite", where.String())
}

func (b *bot) sql(ctx context.Context, query string, args ...any) error {
	db, err := b.database()
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	_, err = db.ExecContext(ctx, query, args...)
	return err
}

func (b *bot) count(ctx context.Context, from string, args ...any) (n int, err error) {
	db, err := b.database()
	if err != nil {
		return 0, err
	}
	defer func() { _ = db.Close() }()
	// #nosec G202 -- a text of this file.
	err = db.QueryRowContext(ctx, "SELECT count(*) FROM "+from, args...).Scan(&n)
	return n, err
}

// failedWrites lets sqlite refuse each write of a key message, which the
// library only logs. The batch must leave nothing behind.
func (e Env) failedWrites(ctx context.Context) error {
	trigger := func(at string) (string, string) {
		return "CREATE TRIGGER forced BEFORE " + at + " BEGIN SELECT RAISE(ABORT, 'forced'); END", "DROP TRIGGER forced"
	}
	for _, at := range []string{
		"INSERT ON crypto_olm_message_hash", "INSERT ON crypto_olm_session",
		"UPDATE ON crypto_account", "INSERT ON crypto_megolm_inbound_session",
	} {
		damage, repair := trigger(at)
		if err := named(at, e.failedQuery(ctx, damage, repair, "forced", true)); err != nil {
			return err
		}
	}
	// the library uses a query for one row for these two, and hides the error
	// from its own logger. the first is after the commit of the keys.
	damage, repair := trigger("INSERT ON crypto_message_index")
	if err := named("the message index", e.failedQuery(ctx, damage, repair, "forced", false)); err != nil {
		return err
	}
	const table = "ALTER TABLE crypto_megolm_inbound_session RENAME TO away"
	const back = "ALTER TABLE away RENAME TO crypto_megolm_inbound_session"
	return named("a read", e.failedQuery(ctx, table, back, "no such table", true))
}

func (e Env) failedQuery(ctx context.Context, damage, repair, want string, inKeys bool) error {
	owner, b, err := e.couple(ctx, e.URL)
	if err != nil {
		return err
	}
	defer b.end()
	if err = b.quiet(ctx); err != nil {
		return err
	}
	event, err := owner.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return err
	}
	if err = b.sql(ctx, damage); err != nil {
		return err
	}
	took := false
	take := func(matrix.Batch) error { took = true; return nil }
	for try := range 2 {
		err = b.Next(ctx, 5*time.Second, take)
		if !errors.Is(err, matrix.ErrStore) || (try == 0 && !strings.Contains(err.Error(), want)) || took {
			return fmt.Errorf("try %d: took a batch: %v, error: %w", try, took, orNil(err))
		}
		// the client stays broken, also when the disk is well again.
		if try > 0 {
			break
		}
		if err = b.sql(ctx, repair); err != nil {
			return err
		}
	}
	for _, table := range []string{"crypto_olm_message_hash", "crypto_olm_session WHERE last_decrypted > created_at", "crypto_megolm_inbound_session"} {
		if n, err := b.count(ctx, table); err != nil || (n != 0 && inKeys) {
			return fmt.Errorf("%d rows are left in %s: %w", n, table, orNil(err))
		}
	}
	b.Close()
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	return named("after a new start", b.expect(ctx, event, passed))
}

// quiet takes what is on its way, so that the next batch is the next message.
func (b *bot) quiet(ctx context.Context) error {
	for range 3 {
		if err := b.Next(ctx, 0, func(matrix.Batch) error { return nil }); err != nil {
			return err
		}
	}
	return nil
}

func (e Env) logIn(ctx context.Context) error {
	account, err := e.account(ctx, "bot")
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "matrix-proof-")
	if err != nil {
		return err
	}
	b := &bot{dir: dir, user: account.UserID}
	defer b.end()
	owner, err := e.person(ctx, "owner")
	if err != nil {
		return err
	}
	if err = matrix.LogIn(ctx, dir, e.URL, account.UserID.String(), matrix.Known("wrong"), matrix.Options{}); err == nil {
		return errors.New("a wrong password logs in")
	}
	if err = matrix.LogIn(ctx, dir, e.URL, account.UserID.String(), matrix.Known(account.password), matrix.Options{}); err != nil {
		return err
	}
	if err = matrix.LogIn(ctx, dir, e.URL, account.UserID.String(), matrix.Known(account.password), matrix.Options{}); !errors.Is(err, matrix.ErrLoggedIn) {
		return fmt.Errorf("a second login: %w", orNil(err))
	}
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	if err = b.setup(ctx, account.password); err != nil {
		return err
	}
	key := b.MasterKey()
	b.Close()
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	if err = b.setup(ctx, ""); err != nil {
		return named("setup again", err)
	}
	if key == "" || b.MasterKey() != key {
		return errors.New("a second setup made another key")
	}
	if err = os.Chmod(dir, 0o750); err != nil { // #nosec G302 -- the test needs an open folder
		return err
	}
	if other, err := matrix.Open(ctx, dir, matrix.Options{Owner: owner.UserID.String()}); err == nil || !strings.Contains(err.Error(), "chmod 700") {
		if other != nil {
			other.Close()
		}
		return fmt.Errorf("a folder that others can open: %w", orNil(err))
	}
	for _, name := range []string{"login.json", "crypto.db", "crypto.db-wal", "matrix.lock"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != 0o600 {
			return fmt.Errorf("%s is open to others or not there: %w", name, orNil(err))
		}
	}
	return nil
}

// newFolder checks what a bot does whose folder is lost: a new login gets a new
// identity, for which the homeserver asks for the password.
func (e Env) newFolder(ctx context.Context) error {
	owner, b, err := e.couple(ctx, e.URL)
	if err != nil {
		return err
	}
	defer b.end()
	again := &bot{user: b.user}
	defer again.end()
	if again.dir, err = os.MkdirTemp("", "matrix-proof-"); err != nil {
		return err
	}
	if err = matrix.LogIn(ctx, again.dir, e.URL, b.user.String(), matrix.Known(b.password), matrix.Options{}); err != nil {
		return err
	}
	if err = again.open(ctx, owner); err != nil {
		return err
	}
	if err = again.setup(ctx, "wrong"); err == nil {
		return errors.New("a wrong password replaces the identity of the bot")
	}
	if err = again.setup(ctx, b.password); err != nil {
		return err
	}
	if again.MasterKey() == b.MasterKey() {
		return errors.New("the new folder has the old identity")
	}
	if err = again.meet(ctx, owner); err != nil {
		return err
	}
	if err = again.trust(ctx, owner.master()); err != nil {
		return err
	}
	event, err := owner.tell(ctx, again.room, again.user, "one")
	if err != nil {
		return err
	}
	return again.expect(ctx, event, passed)
}

// goesOn checks that a new start goes on from the saved token.
func (e Env) goesOn(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if err != nil {
		return err
	}
	defer b.end()
	var last string
	p.lie("/sync", func(o obj) { last = str(o, "next_batch") })
	if err = b.quiet(ctx); err != nil {
		return err
	}
	b.Close()
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	saved := last
	if err = b.quiet(ctx); err != nil {
		return err
	}
	if got := p.query("/sync", "since"); len(got) < 6 || got[len(got)-3] != saved || saved == "" {
		return errors.New("the first sync after a start does not have the last token")
	}
	return nil
}

func (e Env) killedReading(ctx context.Context, step string, run int) error {
	owner, b, err := e.couple(ctx, e.URL)
	if err != nil {
		return err
	}
	defer b.end()
	// in each second run the key comes in an olm session that exists already,
	// which is another way through the library. it does not save the account.
	if run%2 == 1 && step != "account" {
		event, err := owner.tell(ctx, b.room, b.user, "zero")
		if err != nil {
			return err
		}
		if err = b.expect(ctx, event, passed); err != nil {
			return err
		}
	}
	if err = b.quiet(ctx); err != nil {
		return err
	}
	keys, err := b.count(ctx, "crypto_megolm_inbound_session")
	if err != nil {
		return err
	}
	b.Close()
	if err = (record{Pairing: b.pair, Want: 3}).save(b.dir); err != nil {
		return err
	}
	if err = owner.share(ctx, b.room, b.user); err != nil {
		return err
	}
	want := []string{"one", "two", "three"}
	for _, text := range want {
		if _, err = owner.say(ctx, b.room, text); err != nil {
			return err
		}
	}
	nth := 1
	if step == "read" {
		nth = 1 + run%3
	}
	if killed, err := spawn(ctx, b.dir, step, nth); err != nil || !killed {
		return fmt.Errorf("the child was not killed: %w", orNil(err))
	}
	// one more start after the last one must bring nothing again.
	for range 2 {
		if killed, err := spawn(ctx, b.dir, "", 0); err != nil || killed {
			return fmt.Errorf("the second start: %w", orNil(err))
		}
	}
	r, err := load(b.dir)
	if err != nil {
		return err
	}
	if !slices.Equal(r.Texts, want) {
		return fmt.Errorf("want %q one time each, got %q", want, r.Texts)
	}
	now, err := b.count(ctx, "crypto_megolm_inbound_session")
	if err == nil && now != keys+1 {
		err = fmt.Errorf("%d keys came, and 1 was sent", now-keys)
	}
	if err != nil {
		return err
	}
	// and the bot is well: the next text passes too.
	if err = b.open(ctx, owner); err != nil {
		return err
	}
	next, err := owner.tell(ctx, b.room, b.user, "four")
	if err != nil {
		return err
	}
	return named("the next text", b.expect(ctx, next, passed))
}

var sendSteps = []string{"share", "ratchet", "sent"}

type answer struct {
	owner *party
	b     *bot
	text  string
}

// startAnswer kills a bot while it sends.
func (e Env) startAnswer(ctx context.Context, step string) (*answer, error) {
	owner, b, err := e.couple(ctx, e.URL)
	if err != nil {
		return nil, err
	}
	a := &answer{owner, b, "answer " + random()}
	b.Close()
	if err = (record{Pairing: b.pair, Transaction: "answer-1", Answer: a.text}).save(b.dir); err != nil {
		return a, err
	}
	if killed, err := spawn(ctx, b.dir, step, 1); err != nil || !killed {
		return a, fmt.Errorf("the child was not killed: %w", orNil(err))
	}
	return a, nil
}

func (a *answer) finish(ctx context.Context) error {
	if killed, err := spawn(ctx, a.b.dir, "", 0); err != nil || killed {
		return fmt.Errorf("the second start: %w", orNil(err))
	}
	r, err := load(a.b.dir)
	if err != nil {
		return err
	}
	texts, sealed, err := a.owner.reads(ctx, a.b.room, a.b.user)
	if err != nil {
		return err
	}
	if r.Sent == "" || sealed != 1 || texts[a.text] != 1 {
		return fmt.Errorf("the room has %d answers, and the owner reads %d", sealed, texts[a.text])
	}
	return a.isNamed(ctx, r)
}

// isNamed checks that the homeserver tells the bot which transaction made an
// event. The bridge can then find its own text in the room.
func (a *answer) isNamed(ctx context.Context, r record) error {
	c, err := mautrix.NewClient(a.owner.HomeserverURL.String(), a.b.user, a.b.token)
	if err != nil {
		return err
	}
	evt, err := c.GetEvent(ctx, a.b.room, id.EventID(r.Sent))
	if err == nil && evt.Unsigned.TransactionID != r.Transaction {
		err = errors.New("the homeserver does not name the transaction of the event")
	}
	return err
}

func (e Env) killedSending(ctx context.Context, step string) error {
	a, err := e.startAnswer(ctx, step)
	if a != nil {
		defer a.b.end()
	}
	if err != nil {
		return err
	}
	return a.finish(ctx)
}

func (e Env) killedAndRestarted(ctx context.Context, hard bool) error {
	var all []*answer
	defer func() {
		for _, a := range all {
			a.b.end()
		}
	}()
	for _, step := range sendSteps {
		a, err := e.startAnswer(ctx, step)
		if a != nil {
			all = append(all, a)
		}
		if err != nil {
			return named(step, err)
		}
	}
	if err := e.Restart(ctx, hard); err != nil {
		return named("restart", err)
	}
	for i, a := range all {
		if err := named(sendSteps[i], a.finish(ctx)); err != nil {
			return err
		}
	}
	return nil
}
