package bridge

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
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
// one that is still in the channel, as it is now. The events for an edit and a
// delete are not used: a break of the stream loses them.
func (b *Bridge) reread(ctx context.Context, ids []int64) (map[int64]kallisti.Message, error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	there := map[int64]kallisti.Message{}
	for len(ids) > 0 {
		newest := ids[len(ids)-1]
		page, more, err := b.server.History(ctx, b.cfg.Channel, newest+1)
		if err != nil {
			return nil, err
		}
		oldest := newest
		for _, m := range page {
			oldest = min(oldest, m.ID)
			there[m.ID] = m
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

// until returns the end of the quiet time of a thought, from the server's times
// of its first and its last message, in milliseconds. An edit has a time of the
// same clock, so an edit in the quiet time and one in a later wait are never
// mixed up, also after a restart. The bridge gets a message after the server
// stored it, so its own quiet time, and the look that follows, end later.
func (b *Bridge) until(first, last int64) int64 {
	return min(last+b.quiet.Milliseconds(), first+b.longest.Milliseconds())
}

// collect notes the end of the quiet time for the messages of a question that
// are context for later ones.
func (b *Bridge) collect(q question) {
	ids, first := q.ids(), q.Said
	for _, m := range b.recent {
		if slices.Contains(ids, m.id) {
			first = min(first, m.at.UnixMilli())
		}
	}
	for i := range b.recent {
		if m := &b.recent[i]; slices.Contains(ids, m.id) {
			m.until = b.until(first, q.Said)
		}
	}
}

// again is the gate for a message that was read again, as if it was new. An edit
// from before the end of the quiet time counts as the first text.
func (b *Bridge) again(m kallisti.Message, until int64) (text, by, why string) {
	if m.Edited < until {
		m.Edited = 0
	}
	return gate(b.cfg, b.store.own(), m)
}

// context returns the messages from before a question as they are now, without
// those that were taken back.
func (b *Bridge) context(recent []said, there map[int64]kallisti.Message) []said {
	var out []said
	for _, m := range recent {
		now, ok := there[m.id]
		if !ok {
			continue
		}
		if now.Edited != 0 {
			text, _, why := b.again(now, m.until)
			files, _ := b.cfg.files(now)
			if why != "" || text == "" && len(files) == 0 || utf8.RuneCountInString(text) > b.cfg.Limits.QuestionChars {
				continue
			}
			m.Text, m.Files = brief(strings.TrimSpace(now.Text)), len(files)
		}
		out = append(out, m)
	}
	return out
}

// fate is what a new look at the messages of a question found.
type fate int

const (
	stays     fate = iota // It goes to the bot, perhaps with a new text.
	takenBack             // A part was deleted, or edited after the quiet time.
	refused               // An edit made it one that does not go to the bot.
)

// repair looks at one thought again. When its owner edited a part in the quiet
// time, it is made again from all of its parts, and each rule for a new message
// counts for it. For a refused one, say is the word to its owner, or "", as a
// reply to the message in the result.
func (b *Bridge) repair(q question, there map[int64]kallisti.Message) (fixed question, f fate, say string) {
	ids, edited := q.ids(), false
	first := q.Said
	for _, id := range ids {
		m, ok := there[id]
		if !ok {
			return q, takenBack, ""
		}
		edited = edited || m.Edited != 0
		first = min(first, m.At)
	}
	if !edited {
		if q.empty() {
			return q, refused, sayEmpty
		}
		return q, stays, ""
	}
	until := b.until(first, q.Said)
	// An older version did not note each part, so the text cannot be made again.
	unknown := len(q.Parts) == 0 && len(ids) > 1
	if unknown || slices.ContainsFunc(ids, func(id int64) bool { return there[id].Edited != 0 && there[id].Edited >= until }) {
		return q, takenBack, ""
	}
	var n question
	for _, id := range ids {
		m := there[id]
		text, by, why := b.again(m, until)
		if why == "" && *m.AuthorID != q.User {
			why = "another sender"
		}
		if why != "" {
			b.log.Info("an edited message does not go to the bot", "message", id, "user", q.User, "reason", why)
			continue
		}
		part := b.cfg.thought(m, text, by)
		if n.Message == 0 {
			n = part
		} else {
			n = join(n, part)
		}
	}
	if n.Message == 0 {
		return q, refused, ""
	}
	fixed = q
	fixed.Message, fixed.First, fixed.Parts = n.Message, n.First, n.Parts
	fixed.Text, fixed.Reply, fixed.Files, fixed.FilesLeft, fixed.Unsure = n.Text, n.Reply, n.Files, n.FilesLeft, n.Unsure
	// A part that is left out must not move the end of the quiet time, because
	// a second attempt looks at the edits again.
	fixed.Said = until - b.quiet.Milliseconds()
	now := time.Now()
	counts := fixed.asks() && !q.asks()
	switch {
	case utf8.RuneCountInString(fixed.Text) > b.cfg.Limits.QuestionChars || len(fixed.Files) > maxFiles:
		say = sayLong
	case fixed.empty():
		say = sayEmpty
	case counts && b.overRate(q.User, now):
		say = sayRate
	}
	if say != "" {
		if fixed.Unsure {
			say = ""
		}
		return fixed, refused, say
	}
	if counts {
		for i := range b.store.Handled {
			if h := &b.store.Handled[i]; h.Message == fixed.Message {
				h.Asked = true
			}
		}
		b.see(fixed.Message)
	}
	b.log.Info("a message was edited in time", "message", fixed.Message, "user", q.User, "chars", utf8.RuneCountInString(fixed.Text), "files", len(fixed.Files))
	return fixed, stays, ""
}

// takeBack repairs what its owner edited in the quiet time, and drops what they
// deleted or edited later. It returns the question as it is now, and true when
// something was dropped. A question of joined messages is dropped whole, because
// the rest can mean something else without the part. The others from an outage
// stay, as one question that has to be looked at again.
func (b *Bridge) takeBack(q question, there map[int64]kallisti.Message) (question, bool, error) {
	s := b.store
	i := slices.IndexFunc(s.Queue, func(o question) bool { return o.Message == q.Message })
	var kept []question
	reply, back := int64(0), 0
	refusals := map[string]int64{}
	for _, m := range q.messages() {
		m, fate, say := b.repair(m, there)
		switch fate {
		case stays:
			kept = append(kept, m)
			continue
		case refused:
			if say != "" {
				refusals[say] = max(refusals[say], m.Message)
			}
		case takenBack:
			// The word about it needs a message that is still there. As always,
			// there is none for a message that may not be for the bot.
			for _, id := range m.ids() {
				if _, ok := there[id]; ok && (!m.Unsure || q.Failed != nil) {
					reply = max(reply, id)
				}
			}
		}
		back++
	}
	if len(kept) > 0 {
		if len(q.Missed) > 0 {
			limitFiles(kept)
			q = q.rebundle(kept)
		} else {
			q = kept[0]
		}
		if i >= 0 {
			s.Queue[i] = q
		}
	}
	if back == 0 {
		return q, false, nil
	}
	b.log.Info("a message was deleted or edited before the bot got it", "message", q.Message, "user", q.User, "dropped", back, "left", len(kept))
	if len(kept) == 0 && q.Failed != nil {
		// Orca has the first attempt, so an answer to it still counts.
		for _, id := range refusals {
			reply = max(reply, id)
		}
		say := ""
		if reply != 0 {
			say = sayFailed
		}
		q.Message = cmp.Or(reply, q.Message)
		return q, true, b.unanswered(q, say)
	}
	if len(kept) == 0 && i >= 0 {
		s.Queue = slices.Delete(s.Queue, i, i+1)
	}
	now := time.Now()
	if reply != 0 {
		say := sayTakenBack
		if q.Failed != nil {
			say = sayTakenBackLate
		}
		s.enqueue(reply, now, say)
	}
	for _, say := range []string{sayLong, sayRate} {
		if id := refusals[say]; id != 0 {
			s.enqueue(id, now, say)
		}
	}
	if id := refusals[sayEmpty]; id != 0 {
		b.refuse(id, now, sayEmpty) // Only this one can come in a flood.
	}
	return q, true, s.save()
}
