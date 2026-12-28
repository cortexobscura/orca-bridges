package matrixtest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/cortexobscura/orca-bridges/matrix/internal/bridge"
)

// These proofs are for what somebody else can do to the bridge with events that are
// made up: a stranger with any account, or the homeserver.
func (e Env) hostileProofs() []Proof {
	return []Proof{
		{Name: "9 a stranger sends what nobody can read", Run: func(ctx context.Context) error { return e.poison(ctx, false) }},
		{Name: "9 a stranger sends that while the bot pairs", Run: func(ctx context.Context) error { return e.poison(ctx, true) }},
		{Name: "9 a stranger sends sealed messages with anything in them", Run: e.sealedPoison},
		{Name: "9 a stranger sends more than any answer can have", Run: e.tooMuch, Alone: true},
		{Name: "9 a pairing that ends early takes nothing from the old one", Run: e.failedPair},
		{Name: "9 the key of the word comes late", Run: e.lateWord},
		{Name: "9 a message that was given up comes back", Run: e.evict},
	}
}

// bodies is what a stranger can put into a message to a device. A homeserver looks
// at little of it.
var bodies = []string{
	`"x"`, `[1]`, `[]`, `5`, `true`, `null`, `{"a":"\ud800"}`, `{"a":1,"a":2}`, `{"algorithm":5}`, `{"algorithm":"m.olm.v1.curve25519-aes-sha2","ciphertext":"x"}`,
	`{"algorithm":"m.olm.v1.curve25519-aes-sha2","ciphertext":null,"sender_key":[]}`, `{"algorithm":"m.megolm.v1.aes-sha2","ciphertext":{}}`,
	strings.Repeat(`{"a":`, 11000) + "1" + strings.Repeat("}", 11000),
}

// device sends one raw message to the bot, and reports whether the homeserver took it.
func (p *party) device(ctx context.Context, url string, x *place, kind, body string) (bool, error) {
	l, err := x.login()
	if err != nil {
		return false, err
	}
	in := fmt.Sprintf(`{"messages":{%q:{%q:%s}}}`, x.bot.UserID, l.Device, body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url+"/_matrix/client/v3/sendToDevice/"+kind+"/"+random(), strings.NewReader(in))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+p.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req) // #nosec G704 -- the test server
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, err = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK, err
}

// wake ends a sync that waits for news.
func (p *party) wake(ctx context.Context, x *place) error {
	ok, err := p.device(ctx, p.HomeserverURL.String(), x, "x.wake", "{}")
	if err == nil && !ok {
		err = errors.New("the homeserver does not take a message to a device")
	}
	return err
}

// next waits until the bot asks for another batch.
func (x *place) next(ctx context.Context, p *proxy) error {
	calls := len(p.calls("/sync"))
	if err := x.owner.wake(ctx, x); err != nil {
		return err
	}
	return until(ctx, func() (bool, error) { return len(p.calls("/sync")) > calls, nil })
}

func (e Env) poison(ctx context.Context, pairing bool) error {
	x, p, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	took := 0
	for _, kind := range []string{"x.any", "m.room.encrypted", "m.room_key"} {
		for _, body := range bodies {
			ok, err := stranger.device(ctx, e.URL, x, kind, body)
			if err != nil {
				return err
			}
			if ok {
				took++
			}
		}
	}
	if took < 6 {
		return fmt.Errorf("the homeserver took %d of them, so this proves little", took)
	}
	if pairing {
		_, err = x.pairWith(ctx, x.owner.master())
		return err
	}
	if _, err = x.owner.tell(ctx, room, x.bot.UserID, "one"); err != nil {
		return err
	}
	if err = x.hears(ctx, "one"); err != nil {
		return err
	}
	l, err := x.listened()
	if err == nil && len(l.Outbox) != 1 { // the reaction
		err = fmt.Errorf("the owner hears of the stranger: %+v", l.Outbox)
	}
	if syncs := p.query("/sync", "since"); err == nil && len(syncs) > 200 {
		err = fmt.Errorf("%d syncs", len(syncs))
	}
	return err
}

// finds asks for the keys of the bot. Anybody can do that.
func (p *party) finds(ctx context.Context, x *place) (*id.Device, error) {
	l, err := x.login()
	if err != nil {
		return nil, err
	}
	all, err := p.mach.FetchKeys(ctx, []id.UserID{x.bot.UserID}, true)
	if err != nil {
		return nil, err
	}
	bot := all[x.bot.UserID][id.DeviceID(l.Device)]
	if bot == nil {
		return nil, errors.New("the bot has no device")
	}
	return bot, nil
}

// sealedPoison is a stranger who opens a real session with the bot. Then what is in
// the message is not to be seen by the homeserver, or by anything that looks at its
// answers.
func (e Env) sealedPoison(ctx context.Context) error {
	x, _, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	s, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	bot, err := s.finds(ctx, x)
	if err != nil {
		return err
	}
	var contents []any
	for _, value := range []any{nil, "x", 5, []any{}, []any{nil}, map[string]any{}, map[string]any{"a": nil}} {
		contents = append(contents, value)
		for _, name := range []string{"algorithm", "room_id", "session_id", "session_key", "secret", "name", "file", "org.matrix.msc3061.shared_history", "forwarding_curve25519_key_chain", "io.element.max_age"} {
			contents = append(contents, map[string]any{"algorithm": id.AlgorithmMegolmV1, "room_id": room, "session_id": "x", "session_key": "x", "request_id": "x", name: value})
		}
	}
	// a real key for the room of the owner, from somebody who is not in it.
	own, err := crypto.NewOutboundGroupSession(room, megolm, nil)
	if err != nil {
		return err
	}
	contents = append(contents, own.ShareContent().Parsed)
	sent := 0
	for _, kind := range []event.Type{
		event.ToDeviceRoomKey, event.ToDeviceForwardedRoomKey, event.ToDeviceRoomKeyBundle, event.ToDeviceRoomKeyRequest, event.ToDeviceRoomKeyWithheld,
		event.ToDeviceSecretRequest, event.ToDeviceSecretSend, event.ToDeviceSecretPush, event.ToDeviceDummy, event.ToDeviceEncrypted, event.ToDeviceVerificationRequest,
	} {
		for _, content := range contents {
			if s.mach.SendEncryptedToDevice(ctx, bot, kind, event.Content{Parsed: content}) == nil {
				sent++
			}
		}
	}
	if sent < 500 {
		return fmt.Errorf("only %d of them were sent", sent)
	}
	if _, err = x.owner.tell(ctx, room, x.bot.UserID, "one"); err != nil {
		return err
	}
	if err = x.hears(ctx, "one"); err != nil {
		return err
	}
	// nothing of the stranger is in the key store, and the session of the owner is.
	db, err := sql.Open("sqlite", filepath.Join(x.dir, "crypto.db"))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	for p, want := range map[*party]bool{s: false, x.owner: true} {
		var is bool
		err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM crypto_olm_session WHERE sender_key=$1)", p.mach.OwnIdentity().IdentityKey.String()).Scan(&is)
		if err != nil {
			return err
		}
		if is != want {
			return fmt.Errorf("a session of %s in the key store: %v", p.UserID, is)
		}
	}
	return nil
}

// tooMuch is a stranger who sends so many messages to the bot that one answer with all
// of them is bigger than the library can read. Its own time for an answer does not
// count any more either.
func (e Env) tooMuch(ctx context.Context) error {
	x, err := e.ready(ctx) // with no proxy, which would keep all of it
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	room, err := x.pairWith(ctx, x.owner.master())
	if err != nil {
		return err
	}
	s, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	const size = 60_000
	n := e.Flood
	if n == 0 {
		n = 1200 // more than the bot keeps of one answer
	}
	body := `{"a":"` + strings.Repeat("x", size) + `"}`
	send := func() error {
		var group sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			group.Go(func() {
				for range n / 2 / len(errs) {
					ok, err := s.device(ctx, e.URL, x, "m.room.encrypted", body)
					if err == nil && !ok {
						err = errors.New("the homeserver takes no more")
					}
					if err != nil {
						errs[i] = err
						return
					}
				}
			})
		}
		group.Wait()
		return errors.Join(errs...)
	}
	// the key of the owner is in the middle.
	if err = send(); err != nil {
		return err
	}
	if _, err = x.owner.tell(ctx, room, x.bot.UserID, "one"); err != nil {
		return err
	}
	if err = send(); err != nil {
		return err
	}
	l, err := x.login()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.URL+"/_matrix/client/v3/sync?timeout=0", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+l.Token)
	resp, err := http.DefaultClient.Do(req) // #nosec G704 -- the test server
	if err != nil {
		return err
	}
	all, err := io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	if all < int64(n)*size {
		return fmt.Errorf("the answer has only %d MB, so this proves nothing", all>>20)
	}

	var most atomic.Uint64
	watch, end := context.WithCancel(ctx)
	defer end()
	go func() {
		for watch.Err() == nil {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			most.Store(max(most.Load(), m.HeapAlloc))
			time.Sleep(50 * time.Millisecond)
		}
	}()
	stop, err := x.listen(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	// a slow computer needs more than one try.
	for range 4 {
		if err = x.have(ctx, "one"); err == nil {
			break
		}
	}
	if err != nil {
		return err
	}
	if used := most.Load(); e.Flood > 0 && used > 200<<20 {
		return fmt.Errorf("the bot used %d MB", used>>20)
	}
	if _, err = x.owner.say(ctx, room, "two"); err != nil {
		return err
	}
	return errors.Join(x.have(ctx, "one", "two"), stop())
}

// failedPair is a pairing that the owner stops. All that came to the old chat in
// that time still gets to its bridge.
func (e Env) failedPair(ctx context.Context) error {
	x, p, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	if _, err = x.owner.tell(ctx, room, x.bot.UserID, "before"); err != nil {
		return err
	}
	for _, far := range []bool{false, true} {
		s, err := x.pair(ctx, bridge.Options{})
		if err != nil {
			return err
		}
		defer s.stop()
		if err = s.sees(waits); err != nil {
			return err
		}
		if _, err = x.owner.tell(ctx, room, x.bot.UserID, fmt.Sprint("during ", far)); err != nil {
			return err
		}
		if far { // up to the word
			if _, err = x.owner.room(ctx, x.bot.UserID); err != nil {
				return err
			}
			if err = s.sees(asks); err != nil {
				return err
			}
			s.typed <- x.owner.master()
			if err = s.sees(asksWord); err != nil {
				return err
			}
		}
		if _, err = x.owner.say(ctx, room, fmt.Sprint("at the end ", far)); err != nil {
			return err
		}
		// for a new session the bot saves its account, and the token is in the same row.
		if err = x.next(ctx, p); err != nil {
			return err
		}
		stranger, err := e.person(ctx, "stranger")
		if err != nil {
			return err
		}
		bot, err := stranger.finds(ctx, x)
		if err != nil {
			return err
		}
		if err = stranger.mach.SendEncryptedToDevice(ctx, bot, event.ToDeviceDummy, event.Content{}); err != nil {
			return err
		}
		// the bot has had the batch with the text when it asks two times more.
		for range 2 {
			if err = x.next(ctx, p); err != nil {
				return err
			}
		}
		s.stop()
		<-s.ended
	}
	if _, err = x.owner.say(ctx, room, "after"); err != nil {
		return err
	}
	if err = x.hears(ctx, "before", "during false", "at the end false", "during true", "at the end true", "after"); err != nil {
		return err
	}
	// with a pairing that is complete, the next run goes on from there.
	begin := len(p.query("/sync", "since"))
	if room, err = x.pairWith(ctx, ""); err != nil {
		return err
	}
	run := len(p.query("/sync", "since"))
	if _, err = x.owner.say(ctx, room, "in the new chat"); err != nil {
		return err
	}
	if err = x.hears(ctx, "in the new chat"); err != nil {
		return err
	}
	if since := p.query("/sync", "since"); slices.Contains(since[begin:run], since[run]) {
		return errors.New("the token of the new pairing was not saved")
	}
	return nil
}

// lateWord is a word whose key comes in a later sync, with another text after it.
func (e Env) lateWord(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	real := e.URL
	e.URL = p.URL
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	s, err := x.pair(ctx, bridge.Options{Word: childWord})
	if err != nil {
		return err
	}
	defer s.stop()
	if err = s.sees(waits); err != nil {
		return err
	}
	room, err := x.owner.room(ctx, x.bot.UserID)
	if err != nil {
		return err
	}
	if err = s.sees(asks); err != nil {
		return err
	}
	x.owner.HomeserverURL = mustURL(real)
	s.typed <- x.owner.master()
	if err = s.sees(asksWord); err != nil {
		return err
	}
	h := &hider{room: room.String(), keys: true}
	p.lie("/sync", h.lie)
	if err = x.next(ctx, p); err != nil { // the sync from before the lie
		return err
	}
	if _, err = x.owner.tell(ctx, room, x.bot.UserID, childWord); err != nil {
		return err
	}
	if _, err = x.owner.say(ctx, room, "too early"); err != nil {
		return err
	}
	if err = s.sees("whose key did not come yet"); err != nil {
		return err
	}
	kept := func() (n int) { h.set(func() { n = len(h.inbox) }); return n }
	if err = until(ctx, func() (bool, error) { return kept() > 0, nil }); err != nil {
		return err
	}
	if err = x.next(ctx, p); err != nil {
		return err
	}
	h.set(func() { h.keys = false })
	if err = x.owner.wake(ctx, x); err != nil {
		return err
	}
	if err = s.end(); err != nil {
		return err
	}
	if !strings.Contains(s.shown(), "1 text(s) that you wrote after the word") {
		return errors.New("nobody says what came too early")
	}
	l, err := x.listened()
	if err != nil {
		return err
	}
	if len(l.Sessions) == 0 || l.Sessions[0].From != 2 {
		return fmt.Errorf("the floor is not after the text that was too early: %+v", l.Sessions)
	}
	if _, err = x.owner.say(ctx, room, "new"); err != nil {
		return err
	}
	return x.hears(ctx, "new")
}

func clone(one any) (o obj) {
	b, _ := json.Marshal(one)
	_ = json.Unmarshal(b, &o)
	return o
}

// fakes are events of the owner that nobody can read. The homeserver needs no key to
// make them up.
func fakes(one any, n int) (list []any) {
	for range n {
		f := clone(one)
		f["event_id"] = "$" + random()
		sub(f, "content")["session_id"] = strings.Repeat("A", 31) + random()
		list = append(list, f)
	}
	return list
}

// evict is a homeserver that keeps the key of a message back, until the owner has
// sent it again. Then it makes up events, and brings the first message with its key.
func (e Env) evict(ctx context.Context) error {
	x, p, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	var first any
	var keys []any
	stage := make(chan string, 1)
	stage <- "keep"
	p.lie("/sync", func(o obj) {
		line := sub(sub(sub(sub(o, "rooms"), "join"), room.String()), "timeline")
		select {
		case how := <-stage:
			switch {
			case how == "keep" && line != nil && len(list(line["events"])) > 0:
				events := list(line["events"])
				first = clone(events[len(events)-1])
				keys = list(sub(o, "to_device")["events"])
				o["to_device"] = obj{"events": []any{}}
				line["events"] = append(append(fakes(first, 50), first), fakes(first, 300)...)
			case how == "back":
				f := clone(first)
				f["origin_server_ts"] = time.Now().UnixMilli()
				o["rooms"] = obj{"join": obj{room.String(): obj{"timeline": obj{"events": []any{f}}}}}
				o["to_device"] = obj{"events": keys}
			default:
				stage <- how
			}
		default:
		}
	})
	if _, err = x.owner.tell(ctx, room, x.bot.UserID, "order"); err != nil {
		return err
	}
	stop, err := x.listen(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	if err = until(ctx, func() (bool, error) { l, err := x.listened(); return l.told("could not read one") == 1, err }); err != nil {
		return err
	}
	if _, err = x.owner.tell(ctx, room, x.bot.UserID, "order"); err != nil { // as the bridge asked
		return err
	}
	if err = x.have(ctx, "order"); err != nil {
		return err
	}
	stage <- "back"
	if err = x.owner.wake(ctx, x); err != nil {
		return err
	}
	if err = until(ctx, func() (bool, error) { return len(stage) == 0, nil }); err != nil {
		return fmt.Errorf("the message never came back: %w", err)
	}
	if _, err = x.owner.say(ctx, room, "last"); err != nil {
		return err
	}
	return errors.Join(x.have(ctx, "order", "last"), stop())
}
