package bridge

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/text"
)

// The side of the owners: which posts become questions.

const (
	sayBusy   = "Too many of your posts wait, so I did not take this one. Please send it again later."
	sayLong   = "Your post is too long for me, so I did not take it. Please send it in shorter ones."
	sayOld    = "This post is more than a day old, so I did not use it. Please send it again if you still need it."
	sayFiles  = "I cannot read files, so the bot gets only the text of this post and not what is attached to it."
	sayNoText = "I cannot read files, and this post has no text, so the bot does not get it."
	sayNoRead = "I cannot read the text of this post, so the bot does not get it. Please send it in a simpler form."
)

const (
	pollWait = 5 * time.Second
	pageSize = 80

	// All that waits must fit into the state file, which can have 16 MiB. A byte can
	// need 6 there. With 1 MiB for the questions and 1 MiB for the answers, that is at
	// most 12 MiB.
	maxQueue      = 100
	maxQueueBytes = 1 << 20
	maxQuestion   = 32 << 10
	// An older post can be an order that is no longer right.
	queueAge = 24 * time.Hour
	// So many posts of the owners are known. A server can tell of one two times, such as
	// after an edit.
	maxTaken = 200
)

// inbox is what the bridge remembers about the reads. A restart may forget it.
type inbox struct {
	busy  bool
	next  time.Time
	fails int
}

// poll reads the new notifications.
func (b *Bridge) poll(ctx context.Context, now time.Time) {
	if b.in.busy || now.Before(b.in.next) {
		return
	}
	b.in.busy = true
	// The read has a copy, because the state can change while it runs.
	place := masto.Inbox{Mark: b.store.Inbox.Mark, Done: maps.Clone(b.store.Inbox.Done)}
	b.start(func() func() error {
		found, err := place.New(ctx, b.server, pageSize)
		err = b.check(ctx, err)
		return func() error {
			b.in.busy, b.in.next = false, now.Add(b.pollWait)
			if ctx.Err() != nil {
				return nil // The next start reads it.
			}
			if err != nil {
				return b.unread(err)
			}
			b.in.fails = 0
			changed := b.back()
			b.hear(found)
			if b.store.Inbox.Settle(found, wall(now)) || len(found) > 0 || changed {
				return b.save()
			}
			return nil
		}
	})
}

// unread is after a read that failed. The place stays, so the next read has it all.
func (b *Bridge) unread(err error) error {
	if errors.As(err, new(Stop)) {
		return err
	}
	b.in.next = time.Now().Add(max(b.pollWait, b.backoff(b.in.fails)))
	level := slog.LevelDebug // one warning for each outage
	if b.in.fails == 0 {
		level = slog.LevelWarn
	}
	b.in.fails++
	b.log.Log(context.Background(), level, "the notifications cannot be read", "error", err)
	if b.gone(err) {
		return b.save()
	}
	return nil
}

// hear makes questions of notifications, the oldest one first. The caller saves them in
// the same write as their ids, so each one is handled one time.
func (b *Bridge) hear(found []masto.Notification) {
	s, now, strangers := b.store, wall(time.Now()), 0
	ids := make([]string, 0, len(s.Owners))
	for _, o := range s.Owners {
		ids = append(ids, o.ID)
	}
	for _, n := range found {
		if masto.Order(n, ids...) {
			b.take(n, now)
		} else {
			strangers++
		}
		s.Inbox.Finish(n.ID, now)
	}
	if strangers > 0 {
		b.saved(slog.LevelInfo, "dropped what is no direct post of an owner", "count", strangers)
	}
}

// take makes a question of a post that passed the gate.
func (b *Bridge) take(n masto.Notification, now time.Time) {
	s, p := b.store, n.Status
	address := ""
	for a, o := range s.Owners {
		if o.ID == n.Account.ID {
			address = a
			if o.From != "" && !masto.Newer(n.ID, o.From) {
				return // It is from before they were an owner.
			}
		}
	}
	if address == "" || p.ID == "" || slices.Contains(s.Taken, p.ID) {
		return
	}
	s.Taken = append(s.Taken[max(0, len(s.Taken)-maxTaken+1):], p.ID)
	s.Last++
	q := question{N: s.Last, Owner: address, Post: p.ID, At: p.CreatedAt, Files: len(p.Files)}
	if q.At.IsZero() || q.At.After(now) {
		q.At = now // The clock of another server can be wrong.
	}
	words, err := text.Plain(p.Content, b.me.name, b.me.host)
	if warning := strings.TrimSpace(p.Warning); warning != "" {
		words = warning + "\n\n" + words
	}
	q.Text = strings.TrimSpace(secret.Clean(words))
	refuse := func(why, say string) {
		b.saved(slog.LevelWarn, why, "message", q.N)
		s.note(q.to(), q.N, say)
	}
	switch {
	case err != nil:
		refuse("a post cannot be read", sayNoRead)
	case now.Sub(q.At) > queueAge:
		refuse("a post is too old and is not used", sayOld)
	case q.Text == "" && q.Files > 0:
		refuse("a post has only files and is not used", sayNoText)
	case q.Text == "":
	case len(q.Text) > maxQuestion:
		refuse("a post is too long and is not used", sayLong)
	case len(s.Queue) >= maxQueue || s.waiting()+len(q.Text) > maxQueueBytes:
		refuse("too many questions wait, and one is refused", sayBusy)
	default:
		s.Queue = append(s.Queue, q)
		b.saved(slog.LevelInfo, "question accepted", "message", q.N, "chars", utf8.RuneCountInString(q.Text), "files", q.Files)
		if q.Files > 0 {
			s.note(q.to(), q.N, sayFiles)
		}
	}
}

// waiting is the size of the questions in the queue.
func (s *state) waiting() (n int) {
	for _, q := range s.Queue {
		n += len(q.Text)
	}
	return n
}
