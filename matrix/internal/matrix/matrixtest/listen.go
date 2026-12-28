package matrixtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/cortexobscura/orca-bridges/matrix/internal/bridge"
)

// These proofs use the bridge of the real program, from the homeserver to
// state.json. It is deaf: what comes after that is in loop.go.
func (e Env) listenProofs() []Proof {
	list := []Proof{
		{Name: "9 a text from before the pairing comes back as a new one", Run: func(ctx context.Context) error { return e.beforePairing(ctx, false) }},
		{Name: "9 the same, from another device", Run: func(ctx context.Context) error { return e.beforePairing(ctx, true) }},
		{Name: "9 a gap is read back", Run: e.realGap},
		{Name: "9 a gap that is too deep", Run: e.deepGap},
		{Name: "9 a third person whose invite nobody shows", Run: e.hiddenMember},
		{Name: "9 a cut at each request", Run: e.cuts},
		{Name: "9 an edit and a delete of what waits", Run: e.changes},
		{Name: "9 a third person, and the bot out of the room", Run: e.thirdPerson},
		{Name: "9 an invite while the bridge runs", Run: e.lateInvite},
		{Name: "9 a disk that takes nothing", Run: e.fullDisk},
	}
	for _, step := range []string{"hash", "key", "commit", "refill", "read", "before state", "state", "token"} {
		for run := range e.Runs {
			list = append(list, Proof{Name: fmt.Sprintf("9 the bridge killed after %q, run %d", step, run+1),
				Run: func(ctx context.Context) error { return e.killedListening(ctx, step, run) }})
		}
	}
	// the first two of these are for the message with no key, and the next for the
	// one with its key.
	for nth := 1; nth <= 2; nth++ {
		for _, step := range []string{"before state", "state"} {
			list = append(list, Proof{Name: fmt.Sprintf("9 a late key, and killed after %q number %d", step, nth),
				Run: func(ctx context.Context) error { return e.lateKey(ctx, step, nth) }})
		}
	}
	return list
}

// listened is what state.json has of the way in.
type listened struct {
	Leave []string `json:"leave"`
	Quiet bool     `json:"quiet"`

	Sessions []struct {
		Session string `json:"session"`
		From    uint   `json:"from"`
	} `json:"sessions"`
	Waiting []struct {
		Event string `json:"event"`
	} `json:"waiting"`
	Queue []struct {
		Event string `json:"event"`
		Text  string `json:"text"`
		Back  bool   `json:"back"`
	} `json:"queue"`
	Outbox []struct {
		Text  string `json:"text"`
		Reply string `json:"reply"`
		React bool   `json:"react"`
	} `json:"outbox"`
	Open *struct {
		ID string `json:"question_id"`
	} `json:"open"`
}

func (l listened) texts() (list []string) {
	for _, m := range l.Queue {
		list = append(list, m.Text)
	}
	return list
}

func (l listened) told(part string) (n int) {
	for _, i := range l.Outbox {
		if strings.Contains(i.Text, part) {
			n++
		}
	}
	return n
}

func (x *place) listened() (l listened, err error) {
	b, err := os.ReadFile(filepath.Join(x.dir, "state.json"))
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	return l, err
}

// have waits until exactly these texts wait for the bot, each with one reaction,
// and looks again after a moment.
func (x *place) have(ctx context.Context, want ...string) error {
	var l listened
	is := func() (bool, error) {
		var err error
		if l, err = x.listened(); err != nil {
			return false, err
		}
		for _, m := range l.Queue {
			n := 0
			for _, i := range l.Outbox {
				if i.React && i.Reply == m.Event {
					n++
				}
			}
			if n != 1 {
				return false, fmt.Errorf("%d reactions on one message", n)
			}
		}
		return slices.Equal(l.texts(), want), nil
	}
	if err := until(ctx, is); err != nil {
		return fmt.Errorf("want %q, got %q: %w", want, l.texts(), err)
	}
	time.Sleep(300 * time.Millisecond)
	if ok, err := is(); err != nil || !ok {
		return fmt.Errorf("want %q, got %q after a moment: %w", want, l.texts(), orNil(err))
	}
	return nil
}

func until(ctx context.Context, is func() (bool, error)) error {
	return within(ctx, 20*time.Second, is)
}

func within(ctx context.Context, limit time.Duration, is func() (bool, error)) error {
	for end := time.Now().Add(limit); time.Now().Before(end) && ctx.Err() == nil; time.Sleep(10 * time.Millisecond) {
		if ok, err := is(); ok || err != nil {
			return err
		}
	}
	return errors.New("it never came")
}

// listen runs the bridge, with no way out, until stop, which returns its error.
func (x *place) listen(ctx context.Context, step func(string)) (stop func() error, err error) {
	return x.goes(ctx, bridge.Options{Step: step, Deaf: true})
}

func (x *place) goes(ctx context.Context, o bridge.Options) (stop func() error, err error) {
	f, err := x.open(o)
	if err != nil {
		return nil, err
	}
	log := slog.New(slog.DiscardHandler)
	if x.log != nil {
		log = slog.New(slog.NewTextHandler(x.log, nil)) // as in the program
	}
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- f.Run(ctx, log) }()
	return sync.OnceValue(func() error { cancel(); return <-ended }), nil
}

// hears is listen, have and stop.
func (x *place) hears(ctx context.Context, want ...string) error {
	stop, err := x.listen(ctx, nil)
	if err != nil {
		return err
	}
	err = x.have(ctx, want...)
	return errors.Join(err, stop())
}

// coupled is a place that is paired, behind a proxy.
func (e Env) coupled(ctx context.Context) (x *place, p *proxy, room id.RoomID, end func(), err error) {
	p = newProxy(e.URL)
	real := e
	e.URL = p.URL
	x, err = e.ready(ctx)
	end = func() {
		if x != nil {
			x.end()
		}
		p.Close()
	}
	if err == nil {
		room, err = x.pairWith(ctx, x.owner.master())
	}
	if x != nil {
		// only the bot goes through the proxy from here.
		x.e = real
		x.owner.HomeserverURL = mustURL(real.URL)
	}
	return x, p, room, end, err
}

// hider is a homeserver that keeps events and keys back, and brings them later.
type hider struct {
	lock    sync.Mutex
	room    string
	events  map[string]bool // the ones to keep back, by name
	keys    bool            // keep each key back
	kept    []any
	inbox   []any
	release bool
}

func (h *hider) set(change func()) { h.lock.Lock(); defer h.lock.Unlock(); change() }

func (h *hider) lie(o obj) {
	h.lock.Lock()
	defer h.lock.Unlock()
	made := func(in obj, name string) obj {
		if sub(in, name) == nil {
			in[name] = obj{}
		}
		return sub(in, name)
	}
	joined := made(made(o, "rooms"), "join")
	if h.release && len(h.kept) > 0 {
		line := made(made(joined, h.room), "timeline")
		for _, one := range h.kept {
			one.(obj)["origin_server_ts"] = time.Now().UnixMilli()
		}
		line["events"] = append(list(line["events"]), h.kept...)
		h.kept = nil
		return
	}
	if line := sub(sub(joined, h.room), "timeline"); line != nil && !h.release {
		line["events"] = slices.DeleteFunc(list(line["events"]), func(one any) bool {
			hide := h.events[str(one.(obj), "event_id")]
			if hide {
				h.kept = append(h.kept, one)
			}
			return hide
		})
	}
	inbox := made(o, "to_device")
	if h.keys {
		h.inbox = append(h.inbox, list(inbox["events"])...)
		inbox["events"] = []any{}
	} else if len(h.inbox) > 0 {
		inbox["events"] = append(h.inbox, list(inbox["events"])...)
		h.inbox = nil
	}
}

// beforePairing is a homeserver that keeps a text back until the pairing is done,
// and then brings it with the time of that moment. The bot has its key and never
// saw its place in the encryption, so only the floor can refuse it.
func (e Env) beforePairing(ctx context.Context, other bool) error {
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
	writer := x.owner
	if other {
		if writer, err = e.another(ctx, x.owner); err != nil {
			return err
		}
		if err = x.owner.sign(ctx, writer); err != nil {
			return err
		}
		writer.knows(ctx, room)
	}
	h := &hider{room: room.String(), events: map[string]bool{}}
	old, err := writer.tell(ctx, room, x.bot.UserID, "old")
	if err != nil {
		return err
	}
	h.events[old] = true
	p.lie("/sync", h.lie)
	s.typed <- x.owner.master()
	if err = s.sees(asksWord); err != nil {
		return err
	}
	if other {
		if _, err = x.owner.tell(ctx, room, x.bot.UserID, "not the word"); err != nil {
			return err
		}
		select {
		case <-s.ended:
			return errors.New("the pairing ended without the word")
		case <-time.After(time.Second):
		}
		_, err = x.owner.tell(ctx, room, x.bot.UserID, childWord)
	} else {
		_, err = x.owner.say(ctx, room, childWord) // the same session as the old text
	}
	if err != nil {
		return err
	}
	if err = s.end(); err != nil {
		return err
	}
	x.owner.HomeserverURL = mustURL(real)
	h.set(func() { h.release = true })
	kept := func() (n int) { h.set(func() { n = len(h.kept) }); return n }
	if kept() != 1 {
		return errors.New("the homeserver has nothing to bring back, so this proves nothing")
	}
	stop, err := x.listen(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	if err = until(ctx, func() (bool, error) { return kept() == 0, nil }); err != nil {
		return err
	}
	// the next text of the device with the word is new, in the same session.
	if _, err = x.owner.say(ctx, room, "new"); err != nil {
		return err
	}
	if err = x.have(ctx, "new"); err != nil {
		return err
	}
	l, err := x.listened()
	if err != nil {
		return err
	}
	if n := l.told("before the pairing"); (n == 1) != other {
		return fmt.Errorf("the owner heard %d times of the other device", n)
	}
	return stop()
}

func (e Env) realGap(ctx context.Context) error {
	x, p, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	read := 0
	var lock sync.Mutex
	p.lie("/messages", func(o obj) { lock.Lock(); defer lock.Unlock(); read += len(list(o["chunk"])) })
	if err = x.owner.share(ctx, room, x.bot.UserID); err != nil {
		return err
	}
	var want []string
	for round := range 2 {
		for i := range 45 {
			text := fmt.Sprint("text ", round, "-", i)
			if _, err = x.owner.say(ctx, room, text); err != nil {
				return err
			}
			want = append(want, text)
		}
		lock.Lock()
		read = 0
		lock.Unlock()
		if err = x.hears(ctx, want...); err != nil {
			return err
		}
		lock.Lock()
		n := read
		lock.Unlock()
		if n == 0 || n > 45 {
			return fmt.Errorf("the bot read %d events back for a gap in 45", n)
		}
	}
	l, err := x.listened()
	if err == nil && l.told("away for a long time") != 0 {
		err = errors.New("the owner heard of a lost gap")
	}
	return err
}

func (e Env) deepGap(ctx context.Context) error {
	x, _, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	if _, err = x.owner.tell(ctx, room, x.bot.UserID, "too deep"); err != nil {
		return err
	}
	for i := range 540 {
		if _, err = x.owner.SendText(ctx, room, fmt.Sprint(i)); err != nil {
			return err
		}
	}
	if _, err = x.owner.say(ctx, room, "last"); err != nil {
		return err
	}
	if err = x.hears(ctx, "last"); err != nil {
		return err
	}
	l, err := x.listened()
	if err == nil && l.told("away for a long time") != 1 {
		err = errors.New("the owner did not hear of the lost gap")
	}
	return err
}

// hiddenMember is a homeserver that leaves the change of the members out of each
// batch and out of the gap. Only the list of who is there now has it, and the bridge
// asks for that because there was a gap.
func (e Env) hiddenMember(ctx context.Context) error {
	x, p, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	stop, err := x.listen(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	if _, err = x.owner.tell(ctx, room, x.bot.UserID, "one"); err != nil {
		return err
	}
	if err = x.have(ctx, "one"); err != nil {
		return err
	}
	var hidden, gaps atomic.Int32
	hide := func(o obj, name string) {
		o[name] = slices.DeleteFunc(list(o[name]), func(one any) bool {
			is := str(one.(obj), "type") == "m.room.member"
			if is {
				hidden.Add(1)
			}
			return is
		})
	}
	p.lie("/messages", func(o obj) { hide(o, "chunk") })
	p.lie("/sync", func(o obj) {
		if r := sub(sub(sub(o, "rooms"), "join"), room.String()); r != nil {
			hide(sub(r, "timeline"), "events")
			if state := sub(r, "state"); state != nil {
				hide(state, "events")
			}
			if limited, _ := sub(r, "timeline")["limited"].(bool); limited {
				gaps.Add(1)
			}
		}
	})
	p.cut("/sync", func([]byte) []byte { return nil })
	// a sync that waits since before the cut still has an answer. this ends it.
	calls := len(p.calls("/sync"))
	if _, err = x.owner.SendText(ctx, room, "news"); err != nil {
		return err
	}
	if err = until(ctx, func() (bool, error) { return len(p.calls("/sync")) > calls, nil }); err != nil {
		return err
	}
	if _, err = x.owner.InviteUser(ctx, room, inviteOf(stranger)); err != nil {
		return err
	}
	for i := range 40 {
		if _, err = x.owner.SendText(ctx, room, fmt.Sprint(i)); err != nil {
			return err
		}
	}
	p.cut("/sync", func(b []byte) []byte { return b })
	if err = until(ctx, func() (bool, error) { l, err := x.listened(); return l.Quiet, err }); err != nil {
		return fmt.Errorf("%d gaps, %d changes hidden, and the bridge did not see the third person: %w", gaps.Load(), hidden.Load(), err)
	}
	if gaps.Load() == 0 || hidden.Load() == 0 {
		return fmt.Errorf("%d gaps and %d hidden changes prove nothing", gaps.Load(), hidden.Load())
	}
	return stop()
}

// cuts ends the connection at each request that the bridge makes for a batch,
// after the homeserver has done its work.
func (e Env) cuts(ctx context.Context) error {
	x, p, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	if err = x.owner.share(ctx, room, x.bot.UserID); err != nil {
		return err
	}
	var want []string
	for _, path := range []string{"/sync", "/messages", "/joined_rooms", "/state"} {
		for i := range 30 { // a gap
			want = append(want, fmt.Sprint(path, i))
			if _, err = x.owner.say(ctx, room, want[len(want)-1]); err != nil {
				return err
			}
		}
		if err = x.owner.share(ctx, room, x.bot.UserID); err != nil {
			return err
		}
		before, err := x.listened()
		if err != nil {
			return err
		}
		calls := len(p.calls(path))
		p.cut(path, func([]byte) []byte { return nil })
		stop, err := x.listen(ctx, nil)
		if err != nil {
			return err
		}
		err = until(ctx, func() (bool, error) { return len(p.calls(path)) >= calls+2, nil })
		during, err2 := x.listened()
		p.cut(path, func(b []byte) []byte { return b })
		if err = errors.Join(err, err2); err == nil && len(during.Queue) != len(before.Queue) {
			err = errors.New("the bridge decided with no answer")
		}
		if err == nil {
			err = x.have(ctx, want...)
		}
		if err = errors.Join(err, stop()); err != nil {
			return named(path, err)
		}
	}
	return nil
}

func (e Env) changes(ctx context.Context) error {
	x, _, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	for _, off := range []bool{true, false} {
		if err = named(fmt.Sprintf("with the bridge off: %v", off), e.change(ctx, x, room, off)); err != nil {
			return err
		}
	}
	return nil
}

func (e Env) change(ctx context.Context, x *place, room id.RoomID, off bool) error {
	stop, err := x.listen(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	if off {
		if err = stop(); err != nil {
			return err
		}
	}
	before, err := x.listened()
	if err != nil {
		return err
	}
	if err = x.owner.share(ctx, room, x.bot.UserID); err != nil {
		return err
	}
	kept, err := x.owner.say(ctx, room, "kept")
	if err != nil {
		return err
	}
	edited, err := x.owner.say(ctx, room, "edited")
	if err != nil {
		return err
	}
	deleted, err := x.owner.say(ctx, room, "deleted")
	if err != nil {
		return err
	}
	if !off {
		if err = until(ctx, func() (bool, error) { l, err := x.listened(); return len(l.Queue) == len(before.Queue)+3, err }); err != nil {
			return err
		}
	}
	// somebody who cannot read the room, such as the homeserver, makes up an edit.
	forged := &event.MessageEventContent{MsgType: event.MsgText, Body: "* new", NewContent: &event.MessageEventContent{MsgType: event.MsgText, Body: "new"},
		RelatesTo: (&event.RelatesTo{}).SetReplace(id.EventID(kept))}
	if _, err = x.owner.SendMessageEvent(ctx, room, event.EventMessage, forged, mautrix.ReqSendEvent{DontEncrypt: true}); err != nil {
		return err
	}
	edit := &event.MessageEventContent{MsgType: event.MsgText, Body: "* new", NewContent: &event.MessageEventContent{MsgType: event.MsgText, Body: "new"},
		RelatesTo: (&event.RelatesTo{}).SetReplace(id.EventID(edited))}
	sealed, err := x.owner.mach.EncryptMegolmEvent(ctx, room, event.EventMessage, edit)
	if err != nil {
		return err
	}
	if _, err = x.owner.put(ctx, room, sealed); err != nil {
		return err
	}
	if _, err = x.owner.RedactEvent(ctx, room, id.EventID(deleted)); err != nil {
		return err
	}
	last, err := x.owner.say(ctx, room, "last")
	if err != nil {
		return err
	}
	if off {
		if stop, err = x.listen(ctx, nil); err != nil {
			return err
		}
	}
	var l listened
	err = until(ctx, func() (bool, error) {
		l, err = x.listened()
		return len(l.Queue) > 0 && l.Queue[len(l.Queue)-1].Event == last, err
	})
	if err != nil {
		return err
	}
	got := map[string]bool{}
	for _, m := range l.Queue[len(before.Queue):] {
		if got[m.Text] = m.Back; strings.Contains(m.Text, "new") {
			return errors.New("the new text of an edit is in the queue")
		}
	}
	// a homeserver does not show the text of a message that was deleted before.
	_, there := got["deleted"]
	if got["kept"] || got["last"] || !got["edited"] || there != !off || there && !got["deleted"] {
		return fmt.Errorf("taken back: %v", got)
	}
	return stop()
}

func (e Env) thirdPerson(ctx context.Context) error {
	x, _, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	stop, err := x.listen(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	say := func(text string) error { _, err := x.owner.tell(ctx, room, x.bot.UserID, text); return err }
	quiet := func(want bool) error {
		return until(ctx, func() (bool, error) { l, err := x.listened(); return l.Quiet == want, err })
	}
	if err = say("one"); err != nil {
		return err
	}
	if err = x.have(ctx, "one"); err != nil {
		return err
	}
	if _, err = x.owner.InviteUser(ctx, room, inviteOf(stranger)); err != nil {
		return err
	}
	if err = named("an invite", quiet(true)); err != nil {
		return err
	}
	if err = say("two"); err != nil {
		return err
	}
	if _, err = stranger.JoinRoomByID(ctx, room); err != nil {
		return err
	}
	if err = say("three"); err != nil {
		return err
	}
	if err = named("with a third person", x.have(ctx, "one")); err != nil {
		return err
	}
	if _, err = x.owner.KickUser(ctx, room, &mautrix.ReqKickUser{UserID: stranger.UserID}); err != nil {
		return err
	}
	if err = named("alone again", quiet(false)); err != nil {
		return err
	}
	if err = say("four"); err != nil {
		return err
	}
	if err = x.have(ctx, "one", "four"); err != nil {
		return err
	}
	l, err := x.listened()
	if err != nil || l.told("Somebody else was in this room") != 1 {
		return fmt.Errorf("the owner heard %d times of the third person: %w", l.told("Somebody else was in this room"), orNil(err))
	}
	// the owner has no more power than the bot, so its account leaves by itself.
	c, err := x.client()
	if err != nil {
		return err
	}
	if _, err = c.LeaveRoom(ctx, room); err != nil {
		return err
	}
	if err = named("out of the room", quiet(true)); err != nil {
		return err
	}
	return stop()
}

func (e Env) lateInvite(ctx context.Context) error {
	x, _, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	stop, err := x.listen(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	for _, p := range []*party{stranger, x.owner} {
		other, err := p.room(ctx, x.bot.UserID)
		if err != nil {
			return err
		}
		err = until(ctx, func() (bool, error) {
			state, err := p.State(ctx, other)
			if err != nil {
				return false, err
			}
			evt := state[event.StateMember][x.bot.UserID.String()]
			return evt != nil && evt.Content.Raw["membership"] == "leave", nil
		})
		if err != nil {
			return err
		}
	}
	if err = x.in(ctx, room); err != nil {
		return err
	}
	return stop()
}

// fullDisk takes the right to make files away when the batch is read. So
// state.json cannot be saved, and the token must not be saved either.
func (e Env) fullDisk(ctx context.Context) error {
	x, _, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	if _, err = x.owner.tell(ctx, room, x.bot.UserID, "one"); err != nil {
		return err
	}
	saved := false
	stop, err := x.listen(ctx, func(name string) {
		switch name {
		case "before state":
			_ = os.Chmod(x.dir, 0o500) // #nosec G302 -- a folder needs it
		case "token":
			saved = true
		}
	})
	if err != nil {
		return err
	}
	time.Sleep(time.Second)
	err = stop()
	if back := os.Chmod(x.dir, 0o700); back != nil { // #nosec G302 -- a folder needs it
		return back
	}
	if err == nil || saved || !strings.Contains(err.Error(), "save state") {
		return fmt.Errorf("the token was saved: %v, the bridge ended with %w", saved, orNil(err))
	}
	return x.hears(ctx, "one")
}

func (e Env) killedListening(ctx context.Context, step string, run int) error {
	x, _, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	for _, text := range []string{"one", "two", "three"} {
		if _, err = x.owner.tell(ctx, room, x.bot.UserID, text); err != nil {
			return err
		}
	}
	nth := 1
	if step == "hash" || step == "key" || step == "read" {
		nth += run % 3 // another one of the three
	}
	if killed, err := spawn(ctx, x.dir, step, nth, x.env("run", "")...); err != nil || !killed {
		return fmt.Errorf("the child was not killed: %w", orNil(err))
	}
	return x.hears(ctx, "one", "two", "three")
}

// lateKey is a homeserver that brings the key of a text later than the text.
func (e Env) lateKey(ctx context.Context, step string, nth int) error {
	x, p, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	h := &hider{room: room.String(), keys: true}
	p.lie("/sync", h.lie)
	if _, err = x.owner.tell(ctx, room, x.bot.UserID, "one"); err != nil {
		return err
	}
	child := func() error {
		if killed, err := spawn(ctx, x.dir, step, 1, x.env("run", "")...); err != nil || !killed {
			return fmt.Errorf("the child was not killed: %w", orNil(err))
		}
		return nil
	}
	if nth == 1 {
		if err = child(); err != nil {
			return err
		}
	}
	stop, err := x.listen(ctx, nil)
	if err != nil {
		return err
	}
	err = until(ctx, func() (bool, error) { l, err := x.listened(); return len(l.Waiting) == 1, err })
	if err = errors.Join(err, stop()); err != nil {
		return err
	}
	h.set(func() { h.keys = false })
	if nth == 2 {
		if err = child(); err != nil {
			return err
		}
	}
	if err = x.hears(ctx, "one"); err != nil {
		return err
	}
	l, err := x.listened()
	if err == nil && (len(l.Waiting) != 0 || len(l.Outbox) != 1) {
		err = fmt.Errorf("%d still wait, %d items for the owner", len(l.Waiting), len(l.Outbox))
	}
	return err
}
