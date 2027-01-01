package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// The side of the owners: which messages become questions. All of them come from the
// archive of the server.

const (
	sayBusy      = "Too many of your messages wait, so I did not take this one. I take no more until the bot has answered one. Please send it again later."
	sayLong      = "Your message is too long for me, so I did not take it. Please send it in shorter ones."
	sayOld       = "A message of yours is more than a day old, so I did not use it. Please send it again if you still need it."
	sayMissed    = "I may have missed messages that you sent before now, because the server did not keep them. Please send again what got no answer."
	sayBack      = "The clock of the server went back, so I may have missed messages that you sent before now. Please send again what got no answer."
	sayFile      = "I cannot read files, so the bot does not get it. Please write it as text."
	sayEncrypted = "I cannot read your message, because it is encrypted. In Monal, open the details of this chat (tap the name at the top), turn encryption off, and send the message again."
)

const (
	// seenWait is how old state.Seen can be.
	seenWait = 24 * time.Hour
	// A bell brings the next look, and this is for a bell that did not come. It is also the
	// ping that finds a dead connection.
	lookWait = time.Minute
	// bellWait is the shortest time between two looks.
	bellWait = 250 * time.Millisecond
	// againWait is for one more look after a bell. A message can come live a moment before
	// it is in the archive.
	againWait = 2 * time.Second
	pingTime  = 30 * time.Second
	lookTime  = 2 * time.Minute
	// A page counts only when all of it came. So a small one gets through on a slow line,
	// also when the connection ends again and again.
	pageSize = 10
	// So much comes into the state with one write. The rest follows at once.
	maxBatch      = 200
	maxBatchBytes = 1 << 20

	// All that waits must fit into the state file, which can have 16 MiB. A byte can
	// need 6 there. With 1 MiB for the questions and 1 MiB for the answers, that is at
	// most 12 MiB.
	maxQueue      = 100
	maxQueueBytes = 1 << 20
	maxQuestion   = 32 << 10
	// An older message can be an order that is no longer right.
	queueAge = 24 * time.Hour
	// toldWait is how long one word about encryption or files is enough.
	toldWait = 10 * time.Minute
	// toldFull in owner.Told is there from the first message that the queue had no room for,
	// until the next one of this owner that it has room for.
	toldFull = "full"
	// repeatWait is how long the same message with the same id counts as sent again by the app.
	repeatWait = 5 * time.Minute
)

// inbox is what the bridge remembers about the looks. A restart may forget it.
type inbox struct {
	busy  bool
	next  time.Time
	again bool // one more look soon
	more  bool // the last look had too much for one write, and the next one goes on
	done  time.Time
	seen  time.Time // all that is older was read, by the clock of the server
	// seenAt is the same moment by the clock of this computer.
	seenAt time.Time
	// back is the time of the server after its clock went back, until a look has handled that.
	back time.Time
	// rang is true after a live order, until a look finds something.
	rang bool
}

// message is one of the archive that went through the gate.
type message struct {
	chat.Mail
	why chat.Reason
	at  time.Time
}

var errFull = errors.New("enough for one write")

// read looks into the archive for new messages.
func (b *Bridge) read(ctx context.Context, now time.Time) {
	if b.in.busy || now.Before(b.in.next) || now.Sub(b.in.done) < bellWait {
		return
	}
	b.in.busy = true
	again := b.in.again
	b.in.again, b.in.next = false, now.Add(lookWait)
	// The look has copies, because the state must change in one step with its messages.
	places := map[string]owner{}
	for address, o := range b.store.Owners {
		o.Inbox.Done = maps.Clone(o.Inbox.Done)
		places[address] = o
	}
	s, begin, back := b.net.s, b.now(), b.in.back
	b.start(func() func() error {
		found, seen, more, err := look(ctx, s, places, begin, back)
		return func() error {
			b.in.busy, b.in.done, b.in.more = false, time.Now(), more
			if more {
				b.in.next = time.Time{}
			} else if err == nil {
				b.in.seen, b.in.seenAt = begin, now
			}
			if !more && again && b.in.next.After(b.in.done.Add(againWait)) {
				b.in.next = b.in.done.Add(againWait)
			}
			switch {
			case seen > 0:
				b.in.rang = false
			case err == nil && !again && b.in.rang && time.Since(b.net.clocked) > lookWait:
				// Two looks did not find what came live. The clock of the server can have gone back.
				b.in.rang, b.net.ask = false, true
			}
			handled := err == nil && !back.IsZero() && back.Equal(b.in.back)
			if handled {
				b.in.back = time.Time{}
				for address := range places {
					b.saved(slog.LevelWarn, "the clock of the server went back, and the owner hears it", "owner", address)
					b.store.Last++
					b.store.note(address, b.store.Last, sayBack)
				}
			}
			if seen > 0 || handled {
				for address, o := range places {
					now := b.store.Owners[address]
					now.Inbox, now.From = o.Inbox, o.From
					b.store.Owners[address] = now
				}
				for _, m := range found {
					b.take(m)
				}
				if err := b.save(); err != nil {
					return err
				}
			}
			if err != nil && ctx.Err() == nil {
				return b.down(s, err)
			}
			return nil
		}
	})
}

// look reads the new messages of each owner, and moves the places over them. What was read
// before an error counts. seen also counts what is nothing for the bridge. now is the time of the
// server, and back is not zero when its clock went back to there.
func look(ctx context.Context, s *chat.Session, places map[string]owner, now, back time.Time) (found []message, seen int, more bool, err error) {
	// The ping has a shorter limit than the look, which can have much to read.
	short, cancel := context.WithTimeout(ctx, pingTime)
	defer cancel()
	if err = s.Ping(short); err != nil {
		return nil, 0, false, err
	}
	ctx, cancel = context.WithTimeout(ctx, lookTime)
	defer cancel()
	for address, o := range places {
		if !back.IsZero() {
			if err = o.Inbox.Back(ctx, s, pageSize, back); err != nil {
				break
			}
			if o.From.After(back) {
				o.From = back
			}
		}
		n, size := 0, 0
		err = o.Inbox.Read(ctx, s, pageSize, now, func(i chat.Item) error {
			if n == maxBatch || size > maxBatchBytes {
				return errFull
			}
			n, seen = n+1, seen+1
			if !i.Time.After(o.From) {
				return nil // From before they were an owner. The place goes back a minute.
			}
			mail, why := chat.Read(i.Message, s.Self, []string{address})
			size += len(mail.Text)
			found = append(found, message{Mail: mail, why: why, at: i.Time})
			return nil
		})
		if errors.Is(err, errFull) {
			more, err = true, nil
		} else if err == nil && o.Inbox.Time.Before(back) {
			o.Inbox.Time = back
		}
		places[address] = o
		if err != nil {
			break
		}
	}
	// Two owners have one order, the one of the server.
	slices.SortStableFunc(found, func(a, b message) int { return a.at.Compare(b.at) })
	return found, seen, more, err
}

// take makes a question of a message, or says why not. The caller saves it in the same
// write as its place in the archive, so each one is handled one time.
func (b *Bridge) take(m message) {
	s := b.store
	switch m.why {
	case chat.Order:
	case chat.Encrypted:
		b.tell(m.From, m.why, sayEncrypted)
		return
	case chat.File:
		b.tell(m.From, m.why, sayFile)
		return
	default:
		return
	}
	s.Last++
	key := repeatKey(m)
	if at, known := s.Owners[m.From].Recent[key]; known && m.at.Sub(at).Abs() <= repeatWait {
		b.saved(slog.LevelInfo, "a message came again with the same id and text, and is not used", "message", s.Last)
		return
	}
	q := question{N: s.Last, Owner: m.From, At: m.at, Text: strings.TrimSpace(secret.Clean(m.Text))}
	refuse := func(why, say string) {
		b.saved(slog.LevelWarn, why, "message", q.N)
		s.note(q.to(), q.N, say)
	}
	switch {
	case blank(q.Text):
	case b.now().Sub(q.At) > queueAge:
		refuse("a message is too old and is not used", sayOld)
	case len(q.Text) > maxQuestion:
		refuse("a message is too long and is not used", sayLong)
	case len(s.Queue) >= maxQueue || s.waiting()+len(q.Text) > maxQueueBytes:
		if s.Owners[q.Owner].Told[toldFull].IsZero() { // One word is enough for a flood.
			refuse("too many questions wait, so the next ones are refused", sayBusy)
			b.told(q.Owner, toldFull, wall(time.Now()))
		}
	default:
		b.told(q.Owner, toldFull, time.Time{})
		b.remember(m, key)
		// The rest of a large look can be older than what another owner wrote.
		i := len(s.Queue)
		for i > 0 && s.Queue[i-1].At.After(q.At) {
			i--
		}
		s.Queue = slices.Insert(s.Queue, i, q)
		b.saved(slog.LevelInfo, "question accepted", "message", q.N, "chars", utf8.RuneCountInString(q.Text))
	}
}

// tell says something to an owner, one time for a burst of messages.
func (b *Bridge) tell(address string, why chat.Reason, say string) {
	now := wall(time.Now())
	if ago := now.Sub(b.store.Owners[address].Told[string(why)]); ago >= 0 && ago < toldWait {
		return
	}
	b.told(address, string(why), now)
	b.store.Last++
	b.saved(slog.LevelInfo, "a message is not for the bot, and its owner hears why", "message", b.store.Last, "reason", why)
	b.store.note(address, b.store.Last, say)
}

// told notes when an owner heard a word. The zero time forgets it.
func (b *Bridge) told(address, word string, at time.Time) {
	o := b.store.Owners[address]
	o.Told = with(o.Told, word, at)
	b.store.Owners[address] = o
}

// with gives a copy of a map with one change. The zero time takes the key out.
func with(all map[string]time.Time, key string, at time.Time) map[string]time.Time {
	all = maps.Clone(all)
	if all == nil {
		all = map[string]time.Time{}
	}
	all[key] = at
	if at.IsZero() {
		delete(all, key)
	}
	return all
}

// repeatKey is the same when an app sends a message again, as after a connection that ended
// before the server confirmed it: the id and the text are the same. It is empty with no id.
func repeatKey(m message) string {
	if m.ID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(m.ID + "\x00" + m.Text))
	return hex.EncodeToString(sum[:12])
}

// remember notes a question for the next minutes, so that the same one counts one time. What
// was refused is not noted, because the owner can send it again.
func (b *Bridge) remember(m message, key string) {
	if key == "" {
		return
	}
	o := b.store.Owners[m.From]
	o.Recent = with(o.Recent, key, m.at)
	maps.DeleteFunc(o.Recent, func(_ string, at time.Time) bool { return m.at.Sub(at).Abs() > repeatWait })
	b.store.Owners[m.From] = o
}

// waiting is the size of the questions in the queue.
func (s *state) waiting() (n int) {
	for _, q := range s.Queue {
		n += len(q.Text)
	}
	return n
}
