package masto

import (
	"context"
	"slices"
	"time"
)

// overlap is how far behind the newest notification the mark stays. The ids of two
// notifications can be in another order than the one in which they appear, when they
// are made at nearly the same time. One that appears late, below a mark at the newest
// one, would never be read.
const overlap = time.Minute

// An Inbox is the place of the bot in its notifications. A program saves it after each
// notification that it handled.
type Inbox struct {
	Mark string          `json:"mark"` // all up to this id is done
	Done map[string]Seen `json:"done"` // what is done after the mark
}

// Seen says when the bot saw a notification that is done.
type Seen struct {
	At time.Time `json:"at"`
}

// New gives the notifications that are not done, the oldest one first.
func (b *Inbox) New(ctx context.Context, c *Client, page int) ([]Notification, error) {
	all, err := c.After(ctx, b.Mark, page)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(n Notification) bool { _, done := b.Done[n.ID]; return done }), nil
}

// Finish marks one as done. The mark moves only over what was done long enough ago.
func (b *Inbox) Finish(id string, now time.Time) {
	if b.Done == nil {
		b.Done = map[string]Seen{}
	}
	b.Done[id] = Seen{At: now}
	for id, seen := range b.Done {
		if now.Sub(seen.At) > overlap && id > b.Mark {
			b.Mark = id
		}
	}
	for id := range b.Done {
		if id <= b.Mark {
			delete(b.Done, id)
		}
	}
}
