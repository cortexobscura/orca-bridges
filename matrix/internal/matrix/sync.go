package matrix

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync/atomic"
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

const (
	// answerTime is how long an answer can stand still, after the time that the bot
	// asked the homeserver to wait. A connection can be dead with no error, for
	// example after a sleep of the machine.
	answerTime = time.Minute
	// maxGap is how many events the bot reads back in a gap, and gapPage how many
	// at once.
	maxGap  = 500
	gapPage = 100
	// gapTime is how long the bot tries to read a gap before it goes on without it.
	gapTime = 5 * time.Minute
	// maxID is how long the name of an event or a session can be.
	maxID = 255
)

// Batch is what one answer of the homeserver has for the bridge.
type Batch struct {
	Messages []Message // passed the gate, in the order of the room
	Refused  []Refusal // did not
	Invites  []Invite
	// Deleted has the events of the paired room that somebody deleted. The
	// homeserver can make that up.
	Deleted []string
	// Gap says that the homeserver left out older events of the paired room. The
	// bot has read them back, and they are in the batch. Lost says that it could
	// not get all of them.
	Gap, Lost bool
	// Unreadable is how many events of the rooms the library cannot read. One that can
	// be a message of the owner is in Refused too.
	Unreadable int
	// LeftOut is how many messages to the device were no keys of the owner, and how
	// many invites were too many. Strangers can send both.
	LeftOut int
	// Room says that the members or the encryption of the paired room can have
	// changed. RoomAt is the Order of the last event that did it, or 0. Third says
	// that one of these changes was about somebody else, or cannot be read, and
	// OnlyUs that nobody but the owner and the bot is there after all of them. What
	// Alone says is newer: a change of the next batch can be in it.
	Room, Third, OnlyUs bool
	RoomAt              int
	// Replaced says that somebody has upgraded the paired room, see Room.
	Replaced bool
	// Idle is how long the homeserver took to say that there is nothing, although it was
	// asked not to wait. It is 0 when there was something, or when it was asked to wait.
	Idle time.Duration

	changes []id.EventID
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
	return c.Listen(ctx, wait, nil, take)
}

// ErrCut says that wake ended a wait. Nothing was read, and nothing has changed.
var ErrCut = errors.New("the wait for the homeserver was ended")

// Listen is Next, but wake can end the wait while the homeserver says nothing. From
// the first byte of the answer on, nothing ends it.
func (c *Client) Listen(ctx context.Context, wait time.Duration, wake <-chan struct{}, take func(Batch) error) error {
	if err := c.check(); err != nil {
		return err
	}
	if c.mach.GetAccount() == nil || !c.mach.GetAccount().Shared {
		return errors.New("the bot has no keys yet: run setup")
	}
	if !c.synced {
		wait = 0
	}
	start := time.Now()
	resp, err := c.poll(ctx, wait, wake)
	took := time.Since(start)
	if err != nil {
		return err
	}
	if resp == nil || resp.NextBatch == "" {
		return errors.New("sync: the homeserver sent no token")
	}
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

	lost, err := c.fill(ctx, resp)
	if err != nil {
		return err
	}
	batch, err := c.read(ctx, resp, fresh)
	if err != nil {
		return err
	}
	batch.Lost = lost
	if wait == 0 && len(resp.ToDevice.Events) == 0 && resp.DeviceLists.IsZero() && resp.Rooms.IsZero() {
		batch.Idle = took
	}
	if err = take(batch); err != nil {
		return err
	}
	if err = c.saveToken(ctx, resp.NextBatch); err != nil {
		return err
	}
	if len(batch.changes) > 0 {
		c.known = batch.changes
	}
	c.mach.MarkOlmHashSavePoint(ctx)
	if err = c.check(); err == nil {
		c.synced = true
	}
	return err
}

func (c *Client) poll(ctx context.Context, wait time.Duration, wake <-chan struct{}) (*mautrix.RespSync, error) {
	// nothing else runs with this context: when it ends, no work on the store is cut.
	asking, end := context.WithCancel(ctx)
	// the goroutine must not take a signal that comes after this.
	ended := make(chan struct{})
	defer func() { end(); <-ended }()
	var answers, cut atomic.Bool
	asking = httptrace.WithClientTrace(asking, &httptrace.ClientTrace{GotFirstResponseByte: func() { answers.Store(true) }})
	go func() {
		defer close(ended)
		select {
		case <-wake:
			if !answers.Load() {
				cut.Store(true)
				end()
			}
		case <-asking.Done():
		}
	}()
	resp, err := c.http.SyncRequest(asking, int(wait.Milliseconds()), c.token(), "", false, "")
	switch {
	case err != nil && cut.Load() && ctx.Err() == nil:
		return nil, ErrCut
	case err != nil:
		return nil, fmt.Errorf("sync: %w", refusal(err))
	}
	return resp, nil
}

// Hold keeps the token of each batch in the memory alone, until a Hold with false.
// The next Open then gets all of these batches again, but not their keys, which are
// in the store. So a pairing that does not come to its end takes nothing from the
// one before.
func (c *Client) Hold(on bool) { c.hold = on }

func (c *Client) token() string {
	if c.held != "" {
		return c.held
	}
	return c.store.SyncToken
}

func (c *Client) saveToken(ctx context.Context, token string) error {
	// the library saves store.SyncToken with other things too, so it stays the old one.
	if c.hold {
		c.held = token
		return nil
	}
	if err := c.store.PutNextBatch(ctx, token); err != nil {
		return errors.Join(c.check(), err)
	}
	c.held = ""
	c.step("token")
	return nil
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
					if evt.StateKey == nil {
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
			if evt.Type.Type != event.ToDeviceEncrypted.Type {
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

// fill reads what the homeserver left out of the paired room, and puts it before
// the events of the batch. lost says that it did not get all: the gap is too deep,
// or the homeserver gave no good answer for some minutes. No token is saved
// before one of these.
func (c *Client) fill(ctx context.Context, resp *mautrix.RespSync) (lost bool, err error) {
	if c.pairing == nil {
		return false, nil
	}
	room := resp.Rooms.Join[id.RoomID(c.pairing.Room)]
	if room == nil || !room.Timeline.Limited {
		return false, nil
	}
	older, whole, err := c.back(ctx, room.Timeline.PrevBatch)
	if broken := errors.Join(c.check(), ctx.Err()); broken != nil {
		return false, broken
	}
	if err != nil {
		// also when the clock was set back.
		if now := time.Now().Round(0); c.gapSince.IsZero() || c.gapSince.After(now) {
			c.gapSince = now
		}
		if time.Now().Round(0).Sub(c.gapSince) < gapTime {
			return false, fmt.Errorf("read a gap: %w", refusal(err))
		}
	}
	c.gapSince = time.Time{}
	known := map[id.EventID]bool{}
	for _, evt := range room.Timeline.Events {
		known[evt.ID] = true
	}
	older = slices.DeleteFunc(older, func(evt *event.Event) bool { return known[evt.ID] && evt.Type.Type != unreadable })
	slices.Reverse(older)
	room.Timeline.Events = append(older, room.Timeline.Events...)
	return !whole, nil
}

// back returns the events of the paired room before a place, the newest first.
// whole says that nothing is missing up to the last token, or up to the word of
// the pairing.
func (c *Client) back(ctx context.Context, from string) (list []*event.Event, whole bool, err error) {
	if from == "" {
		return nil, false, nil
	}
	known := map[id.EventID]bool{}
	for range maxGap / gapPage {
		page, err := c.page(ctx, from)
		if err != nil {
			return list, false, err
		}
		for _, evt := range page.Chunk {
			if known[evt.ID] && evt.Type.Type != unreadable { // that can have no name
				continue
			}
			if c.pairing.Word != "" && evt.ID.String() == c.pairing.Word {
				return list, true, nil
			}
			known[evt.ID] = true
			if list = append(list, evt); len(list) == maxGap {
				return list, false, nil
			}
		}
		if page.End == "" || page.End == from || page.End == c.token() {
			return list, true, nil
		}
		from = page.End
	}
	return list, false, nil
}

func (c *Client) page(ctx context.Context, from string) (*mautrix.RespMessages, error) {
	got, err := c.http.Messages(ctx, id.RoomID(c.pairing.Room), from, c.token(), mautrix.DirectionBackward, nil, gapPage)
	if err == nil && got == nil {
		err = errors.New("the homeserver sent nothing")
	}
	return got, err
}

// judge is the gate, and the question that it can start, see askAgain. fresh
// says that the devices of the owner are newer than the event.
func (c *Client) judge(ctx context.Context, evt *event.Event, fresh *bool) (Refusal, error) {
	r, err := c.gate(ctx, evt)
	if err == nil && (r.Reason == UnknownDevice || r.Reason == NotSigned || r.Reason == Removed) {
		session, err := c.store.GetGroupSession(ctx, evt.RoomID, evt.Content.AsEncrypted().SessionID)
		if err != nil || session == nil {
			return r, errors.Join(c.check(), err, errors.New("the key of an event is gone"))
		}
		writer := session.SenderKey
		if r.Key = writer.String(); r.Reason == Removed {
			return r, ctx.Err()
		}
		maps.DeleteFunc(c.denied, func(_ id.SenderKey, at time.Time) bool { return time.Since(at) > askAgain })
		if _, known := c.denied[writer]; !known && !*fresh {
			select {
			case <-time.After(askGap - time.Since(c.asked)):
			case <-ctx.Done():
				return r, ctx.Err()
			}
			if err = c.fetchOwner(ctx); err != nil {
				return r, err
			}
			c.asked, *fresh = time.Now(), true
			r, err = c.gate(ctx, evt)
			r.Key = writer.String()
		}
		if err == nil && r.Reason != "" && *fresh {
			c.denied[writer] = time.Now()
		}
		return r, errors.Join(err, ctx.Err())
	}
	// when ctx has ended, the library can take that for a fault of the event.
	return r, errors.Join(err, ctx.Err())
}

func (c *Client) read(ctx context.Context, resp *mautrix.RespSync, fresh bool) (b Batch, err error) {
	for _, evt := range resp.ToDevice.Events {
		if evt.Type.Type == unreadable {
			n, _ := evt.Content.Raw["left_out"].(float64)
			b.LeftOut += int(n)
		}
	}
	for roomID, room := range resp.Rooms.Invite {
		if roomID == "" || len(roomID) > maxID {
			continue
		}
		known := len(b.Invites)
		for _, evt := range room.State.Events {
			if evt.Type.Type == event.StateMember.Type && evt.GetStateKey() == c.http.UserID.String() {
				b.Invites = append(b.Invites, Invite{roomID.String(), evt.Sender.String()})
			}
		}
		if len(b.Invites) == known { // nobody can say whose it is
			b.Invites = append(b.Invites, Invite{Room: roomID.String()})
		}
	}
	if c.pairing != nil {
		// the bot was put out of the room, or left it.
		_, b.Room = resp.Rooms.Leave[id.RoomID(c.pairing.Room)]
	}
	order := 0
	for roomID, room := range resp.Rooms.Join {
		paired := c.pairing != nil && roomID.String() == c.pairing.Room
		if paired {
			b.Gap = room.Timeline.Limited
			b.Room = b.Room || b.Gap || slices.ContainsFunc(room.State.Events, whoIsThere)
			// Tuwunel sends the last change of a batch again, as state of the next one.
			// That is no new change, or the first text after it would be left out. After a
			// new start nobody knows that, so it counts as one.
			b.Third = slices.ContainsFunc(room.State.Events, func(evt *event.Event) bool {
				return c.third(evt) && (evt.ID == "" || !slices.Contains(c.known, evt.ID))
			})
			for _, evt := range slices.Concat(room.State.Events, room.Timeline.Events) {
				b.Replaced = b.Replaced || evt.Type.Type == event.StateTombstone.Type && evt.StateKey != nil && *evt.StateKey == ""
				if whoIsThere(evt) {
					b.changes = append(b.changes, evt.ID)
				}
			}
		}
		// what is before the word is old, also a text whose key is not there.
		old := -1
		if paired && c.pairing.Word != "" {
			old = slices.IndexFunc(room.Timeline.Events, func(evt *event.Event) bool { return evt.ID.String() == c.pairing.Word })
		}
		for i, evt := range room.Timeline.Events {
			if evt.Type.Type == unreadable {
				b.Unreadable++
			}
			if paired && whoIsThere(evt) {
				order++
				b.Room, b.RoomAt, b.Third = true, order, b.Third || c.third(evt)
			}
			if i < old {
				continue
			}
			if paired && evt.StateKey == nil && evt.Type.Type == event.EventRedaction.Type {
				b.Deleted = append(b.Deleted, redacted(evt)...)
				continue
			}
			if evt.StateKey != nil || evt.Sender == c.http.UserID || len(evt.ID) > maxID {
				continue
			}
			evt.RoomID = roomID
			r, err := c.judge(ctx, evt, &fresh)
			if err != nil {
				return b, err
			}
			order++
			r.Order = order
			switch r.Reason {
			case "":
				b.Messages = append(b.Messages, r.Message)
			case Deleted:
				b.Deleted = append(b.Deleted, r.Event)
			default:
				b.Refused = append(b.Refused, r)
			}
			c.step("read")
		}
		if paired && b.Room {
			hidden := func(evt *event.Event) bool { return evt.StateKey != nil && evt.Type.Type == unreadable }
			members, err := c.state.GetRoomJoinedOrInvitedMembers(ctx, roomID)
			if err != nil {
				return b, errors.Join(c.check(), err)
			}
			b.OnlyUs = len(members) == 2 && slices.Contains(members, c.owner) && slices.Contains(members, c.http.UserID) &&
				!slices.ContainsFunc(room.State.Events, hidden) && !slices.ContainsFunc(room.Timeline.Events, hidden)
		}
	}
	return b, c.check()
}

// third reports whether a change of the room is not that the owner or the bot came,
// or that it is encrypted.
func (c *Client) third(evt *event.Event) bool {
	if !whoIsThere(evt) {
		return false
	}
	switch content := evt.Content.Parsed.(type) {
	case *event.MemberEventContent:
		user := id.UserID(evt.GetStateKey())
		return user != c.owner && user != c.http.UserID || content.Membership != event.MembershipJoin
	case *event.EncryptionEventContent:
		return content.Algorithm != id.AlgorithmMegolmV1
	}
	return true
}

// whoIsThere reports whether an event can change who reads the room.
func whoIsThere(evt *event.Event) bool {
	return evt.StateKey != nil && slices.Contains([]string{event.StateMember.Type, event.StateEncryption.Type, unreadable}, evt.Type.Type)
}

// redacted returns what a redaction names. Its place has changed with the version
// of the room.
func redacted(evt *event.Event) (list []string) {
	inside, _ := evt.Content.Raw["redacts"].(string)
	for _, name := range []string{evt.Redacts.String(), inside} {
		if name != "" && len(name) <= maxID && !slices.Contains(list, name) {
			list = append(list, name)
		}
	}
	return list
}

// Read asks for one event again, and puts it through the gate. It is for a
// message whose key was not there yet.
func (c *Client) Read(ctx context.Context, event string) (Refusal, error) {
	if err := c.check(); err != nil {
		return Refusal{}, err
	}
	if c.pairing == nil {
		return Refusal{Reason: NotPaired}, nil
	}
	evt, err := c.http.GetEvent(ctx, id.RoomID(c.pairing.Room), id.EventID(event))
	if err != nil {
		return Refusal{}, fmt.Errorf("ask for an event: %w", refusal(err))
	}
	if evt == nil || evt.ID.String() != event {
		return Refusal{}, errors.New("ask for an event: the homeserver sent another one")
	}
	evt.RoomID = id.RoomID(c.pairing.Room) // the encryption has the room too
	return c.judge(ctx, evt, new(bool))
}

// HasKey reports whether the key of a session of the paired room is there. It
// makes no request.
func (c *Client) HasKey(ctx context.Context, session string) (is bool, err error) {
	if c.pairing == nil {
		return false, ErrNotPaired
	}
	err = c.db.QueryRow(ctx, "SELECT EXISTS("+roomSessions+" AND session_id=$3)",
		c.store.AccountID, c.pairing.Room, session).Scan(&is)
	return is, errors.Join(c.check(), err)
}

const roomSessions = `SELECT session_id FROM crypto_megolm_inbound_session
	WHERE account_id=$1 AND room_id=$2 AND session IS NOT NULL`

// Sessions names all sessions of the paired room whose key is there.
func (c *Client) Sessions(ctx context.Context) (list []string, err error) {
	if c.pairing == nil {
		return nil, ErrNotPaired
	}
	rows, err := c.db.Query(ctx, roomSessions, c.store.AccountID, c.pairing.Room)
	if err != nil {
		return nil, errors.Join(c.check(), err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var one string
		if err = rows.Scan(&one); err != nil {
			return nil, errors.Join(c.check(), err)
		}
		list = append(list, one)
	}
	return list, errors.Join(c.check(), rows.Err())
}

// Alone reports whether the bot is in the paired room, and the room is encrypted
// and has nobody but the owner and the bot in it.
func (c *Client) Alone(ctx context.Context) (bool, error) {
	if c.pairing == nil {
		return false, ErrNotPaired
	}
	in, err := c.http.JoinedRooms(ctx)
	if err != nil {
		return false, fmt.Errorf("ask for the rooms: %w", refusal(err))
	}
	if in == nil {
		return false, errors.New("ask for the rooms: the homeserver sent nothing")
	}
	if !slices.Contains(in.JoinedRooms, id.RoomID(c.pairing.Room)) {
		return false, nil
	}
	r, err := c.Look(ctx, c.pairing.Room)
	return err == nil && c.OnlyUs(r), err
}

// Why says what an error is, for a log: with no room, no user and no address, which
// the text of the library can have.
func Why(err error) string {
	for _, known := range []error{ErrDamaged, ErrStore, ErrToken, ErrNoneNamed, ErrNotPaired, ErrAnswer, ErrBig, ErrNoSync, ErrNoDevice, ErrOwnerChanged} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	if e, ok := errors.AsType[mautrix.HTTPError](err); ok && e.Response != nil {
		if e.Response.StatusCode == http.StatusOK {
			return ErrAnswer.Error()
		}
		return fmt.Sprintf("the homeserver answered with status %d", e.Response.StatusCode)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "the homeserver gave no answer in time"
	case errors.Is(err, context.Canceled):
		return "stopped"
	}
	return "the homeserver cannot be reached, or its answer is not usable"
}
