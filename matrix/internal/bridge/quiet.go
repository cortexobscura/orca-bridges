package bridge

import (
	"slices"
	"time"
)

const (
	// quiet is the time to correct a typo: the bot gets a message when the owner has
	// written nothing for so long. Messages that come this close together are one
	// thought. longest is the most that the first one waits.
	quiet   = 6 * time.Second
	longest = 15 * time.Second
	// upTime is how long a question waits for a good sync, after a start or a
	// sleep. With no homeserver the bridge cannot know more, and goes on.
	upTime = time.Minute
)

// upToDate reports whether the bridge knows what the owner took back until now.
func (b *Bridge) upToDate(now time.Time) bool { return b.current || !now.Before(b.syncBy) }

// next returns the messages that the bot may get now, in the order of the room, or
// none. Before that it drops those that the owner took back, and saves that.
func (b *Bridge) next(now time.Time) ([]message, error) {
	s := &b.state
	b.rewind(now)
	if len(s.Queue) == 0 || s.Quiet || !b.upToDate(now) {
		return nil, nil
	}
	first, last := now, time.Time{}
	for _, m := range s.Queue {
		if first.After(m.Got) {
			first = m.Got
		}
		if last.Before(m.Got) {
			last = m.Got
		}
	}
	if now.Sub(last) < quiet && now.Sub(first) < longest {
		b.at(last.Add(quiet))
		b.at(first.Add(longest))
		return nil, nil
	}
	hold := func(w waiting) bool { return now.Sub(w.Got) < holdTime }
	if now.Sub(first) < holdTime && slices.ContainsFunc(s.Waiting, hold) {
		b.at(first.Add(holdTime))
		return nil, nil
	}
	b.dropBack(now)
	if err := b.commit(); err != nil {
		return nil, err
	}
	list := slices.Clone(s.Queue)
	for _, w := range s.Waiting {
		if i := slices.IndexFunc(list, func(m message) bool { return m.Order > w.Order }); i >= 0 {
			list[i].Missing = true
		}
	}
	return list, nil
}

// dropBack drops the messages that the owner changed or deleted. What was written
// within seconds of one goes too, because the rest can mean something else without
// it.
func (b *Bridge) dropBack(now time.Time) {
	s := &b.state
	var left []message
	reply, dropped, others := "", 0, 0
	for queue := s.Queue; len(queue) > 0; {
		n := 1
		for n < len(queue) && queue[n].Sent.Sub(queue[n-1].Sent).Abs() <= quiet {
			n++
		}
		thought := queue[:n]
		queue = queue[n:]
		if !slices.ContainsFunc(thought, func(m message) bool { return m.Back }) {
			left = append(left, thought...)
			continue
		}
		dropped += n
		for _, m := range thought {
			s.unreact(m.Event)
			if !m.Back {
				reply = m.Event
				others++
			}
		}
	}
	if dropped == 0 {
		return
	}
	b.log.Info("messages were changed or deleted before the bot got them", "dropped", dropped, "left", len(left))
	s.Queue, b.changed = left, true
	say := sayGone
	if others > 0 {
		say = sayBack
	}
	s.tell(reply, now, say)
}
