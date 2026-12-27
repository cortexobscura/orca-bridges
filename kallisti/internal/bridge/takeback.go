package bridge

import (
	"cmp"
	"context"
	"slices"
	"time"
)

const sayTakenBack = "You changed or deleted a message before the bot could work on it, so I left it out. Please write it again."

// sayTakenBackLate is for a message that the bot had in a first turn.
const sayTakenBackLate = "You changed or deleted a message after the first try of the bot failed, so I left it out of the second one. The first try can have done a part of it. Please check that before you write it again."

// historyPause keeps the reads of one look below the rate of the server.
const historyPause = 250 * time.Millisecond

// ids returns the messages that a question is made of, oldest first. A question
// from an older state file has only the first and the last one.
func (q question) ids() []int64 {
	if len(q.Parts) > 0 {
		return slices.Clone(q.Parts)
	}
	if q.First != 0 && q.First != q.Message {
		return []int64{q.First, q.Message}
	}
	return []int64{q.Message}
}

// messages returns the parts of a question that their owner can take back one
// by one: the messages of an outage, or the question itself.
func (q question) messages() []question {
	if len(q.Missed) > 0 {
		return q.Missed
	}
	return []question{q}
}

// reread reads messages again, just before the bot gets them. The result has each
// one that is still in the channel, and true when nobody edited it. The events
// for an edit and a delete are not used: a break of the stream loses them.
func (b *Bridge) reread(ctx context.Context, ids []int64) (map[int64]bool, error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	there := map[int64]bool{}
	for len(ids) > 0 {
		newest := ids[len(ids)-1]
		page, more, err := b.server.History(ctx, b.cfg.Channel, newest+1)
		if err != nil {
			return nil, err
		}
		oldest := newest
		for _, m := range page {
			oldest = min(oldest, m.ID)
			there[m.ID] = m.Edited == 0
		}
		if !more {
			break
		}
		ids = slices.DeleteFunc(ids, func(id int64) bool { return id >= oldest })
		if len(ids) > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(historyPause):
			}
		}
	}
	return there, nil
}

// takeBack drops what its owner deleted or edited since the bridge got it, and
// reports whether there was something. A question of joined messages is dropped
// whole, because the rest can mean something else without the part. The others
// from an outage stay, as one question that has to be looked at again.
func (b *Bridge) takeBack(q question, there map[int64]bool) (bool, error) {
	var kept []question
	reply, back := int64(0), 0
	for _, m := range q.messages() {
		ids := m.ids()
		if !slices.ContainsFunc(ids, func(id int64) bool { return !there[id] }) {
			kept = append(kept, m)
			continue
		}
		back++
		// The word about it needs a message that is still there. As always,
		// there is none for a message that may not be for the bot.
		for _, id := range ids {
			if _, ok := there[id]; ok && (!m.Unsure || q.Failed != nil) {
				reply = max(reply, id)
			}
		}
	}
	if back == 0 {
		return false, nil
	}
	s := b.store
	b.log.Info("a message was deleted or edited before the bot got it", "message", q.Message, "user", q.User, "dropped", back, "left", len(kept))
	if len(kept) == 0 && q.Failed != nil {
		// Orca has the first attempt, so an answer to it still counts.
		say := ""
		if reply != 0 {
			say = sayFailed
		}
		q.Message = cmp.Or(reply, q.Message)
		return true, b.unanswered(q, say)
	}
	if i := slices.IndexFunc(s.Queue, func(o question) bool { return o.Message == q.Message }); i >= 0 {
		if len(kept) == 0 {
			s.Queue = slices.Delete(s.Queue, i, i+1)
		} else {
			s.Queue[i] = q.rebundle(kept)
		}
	}
	if reply != 0 {
		say := sayTakenBack
		if q.Failed != nil {
			say = sayTakenBackLate
		}
		s.enqueue(reply, time.Now(), say)
	}
	return true, s.save()
}
