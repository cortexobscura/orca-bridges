package masto

import (
	"context"
	"slices"
	"strings"
	"time"
)

// overlap is how far behind the newest notification the mark stays. The ids of two
// notifications can be in another order than the one in which they appear, when they
// are made at nearly the same time. One that appears late, below a mark at the newest
// one, would never be read.
const overlap = time.Minute

// An Inbox is the place of the bot in its notifications. A program saves it in the same
// write as what it made of a notification.
type Inbox struct {
	Mark string          `json:"mark"`           // all up to this id is done
	Done map[string]Seen `json:"done,omitempty"` // what is done after the mark
}

// Seen says when the bot saw a notification that is done.
type Seen struct {
	At time.Time `json:"at"`
}

// New gives the notifications that are not done, the oldest one first. It changes nothing.
func (b *Inbox) New(ctx context.Context, c *Client, page int) ([]Notification, error) {
	all, err := c.After(ctx, b.Mark, page)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(n Notification) bool { _, done := b.Done[n.ID]; return done }), nil
}

// Finish marks one as done. The mark does not move, see Settle.
func (b *Inbox) Finish(id string, now time.Time) {
	if b.Done == nil {
		b.Done = map[string]Seen{}
	}
	b.Done[id] = Seen{At: now}
}

// Settle moves the mark after a read with New, and says if it moved. began is the time
// from before that read, and found is all that the read gave.
//
// The mark goes over an id only when it was done a minute before the read began: what
// appears late below it was there for this read. And it never goes over one that the read
// gave and that is not done, so one that failed comes again, also when later ones are done.
func (b *Inbox) Settle(found []Notification, began time.Time) bool {
	first := "" // the lowest one that is not done
	for _, n := range found {
		if _, done := b.Done[n.ID]; !done && (first == "" || Newer(first, n.ID)) {
			first = n.ID
		}
	}
	old := b.Mark
	for id, seen := range b.Done {
		if began.Sub(seen.At) > overlap && Newer(id, b.Mark) && (first == "" || Newer(first, id)) {
			b.Mark = id
		}
	}
	for id := range b.Done {
		if !Newer(id, b.Mark) {
			delete(b.Done, id)
		}
	}
	return b.Mark != old
}

// Newer says if the id a is after b. Servers have two kinds: a text of a fixed length whose
// order is the one of its letters, and a number, where 1000 is after 999.
func Newer(a, b string) bool {
	if number(a) && number(b) {
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if len(a) != len(b) {
			return len(a) > len(b)
		}
	}
	return a > b
}

func number(id string) bool {
	return id != "" && strings.Trim(id, "0123456789") == ""
}
