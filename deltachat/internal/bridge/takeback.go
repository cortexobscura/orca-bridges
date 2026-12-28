package bridge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
)

const sayTakenBack = "A message of yours was changed or deleted before the bot got it. I left it out, with what you wrote within seconds of it. Please write again what you still need."

// syncWait is how long a question waits for core to read the relay, after a
// start or a sleep. With no network the bridge cannot know more, and goes on.
const syncWait = time.Minute

// refusedFor is how long core must refuse to read a message before it counts as
// gone, so that it does not stop the others. An error of core can be short.
const refusedFor = 5 * time.Minute

var errRefused = &deltachat.RPCError{Code: -1, Message: "a waiting message cannot be read"}

// fate is what became of a message while it waited. The zero value is a message
// that was not looked at.
type fate int

const (
	kept fate = iota + 1
	edited
	gone
	refused
)

// behind notes that core does not know yet what the owner did in the meantime.
func (i *inbox) behind(now time.Time) { i.synced, i.syncBy = false, now.Add(syncWait) }

// upToDate reports whether core can say if the owner took a message back.
func (b *Bridge) upToDate(now time.Time) bool {
	return b.core != nil && (b.inbox.synced || !now.Before(b.inbox.syncBy)) &&
		now.Sub(b.lastTick) < slept // else the next tick finds a sleep
}

// reread looks at waiting messages again, just before the bot gets them. No event
// is used: one that came while the bridge was down never comes again.
func reread(ctx context.Context, c Core, account, chat uint32, queue []message, clock func() time.Time) (map[message]fate, error) {
	ids, err := c.MessageIDs(ctx, account, chat)
	if err != nil {
		return nil, err
	}
	fates := map[message]fate{}
	for _, m := range queue {
		fates[m] = gone
		if !slices.Contains(ids, m.ID) {
			if m.Expires != 0 && clock().Unix() >= m.Expires {
				fates[m] = kept // its timer removed it, and not the owner
			}
			continue
		}
		now, err := c.Message(ctx, account, m.ID)
		if unreadable(err) {
			fates[m] = refused
			continue
		}
		switch {
		case err != nil:
			return nil, err
		case now.Timestamp != m.Sent:
			// Core lost it in a power cut, and the id has a new message.
		case now.IsEdited && strings.TrimSpace(now.Text) != m.Text:
			// The text alone can also change when a download ends.
			fates[m] = edited
		default:
			fates[m] = kept
		}
	}
	return fates, nil
}

// unreadable reports whether an error is about this one message, and core works: core
// refused to read it, or its answer cannot be used, such as one over 16 MB.
func unreadable(err error) bool {
	_, refused := errors.AsType[*deltachat.RPCError](err)
	return refused || errors.Is(err, deltachat.ErrAnswer)
}

// refusals decides about the messages that core refused to read. It returns the
// error while one of them has to wait. Without a look the count starts again.
func (b *Bridge) refusals(fates map[message]fate, now time.Time) (err error) {
	if len(fates) == 0 {
		clear(b.bot.refused)
	}
	for m, f := range fates {
		if f != refused {
			delete(b.bot.refused, m.ID)
			continue
		}
		first, seen := b.bot.refused[m.ID]
		if !seen {
			first = now
			b.bot.refused[m.ID] = now
		}
		if now.Sub(first) >= refusedFor {
			fates[m] = gone
		} else {
			err = errRefused
		}
	}
	return err
}

// takeBack drops the waiting messages that the owner changed or deleted. What was
// written within seconds of one goes too, because the rest can mean something
// else without it. The caller saves the state.
func (b *Bridge) takeBack(fates map[message]fate) {
	s := &b.state
	var left []message
	reply, dropped := uint32(0), 0
	for queue := s.Queue; len(queue) > 0; {
		n := 1
		for n < len(queue) && time.Duration(max(queue[n].Sent-queue[n-1].Sent, queue[n-1].Sent-queue[n].Sent))*time.Second <= quiet {
			n++
		}
		thought := queue[:n]
		queue = queue[n:]
		if !slices.ContainsFunc(thought, func(m message) bool { return fates[m] == edited || fates[m] == gone }) {
			left = append(left, thought...)
			continue
		}
		dropped += n
		for _, m := range thought {
			if fates[m] != gone {
				reply = m.ID
			}
		}
	}
	if dropped == 0 {
		return
	}
	b.log.Info("messages were changed or deleted before the bot got them", "dropped", dropped, "left", len(left))
	s.Queue = left
	s.enqueue(reply, b.now(), sayTakenBack)
}
