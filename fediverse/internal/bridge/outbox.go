package bridge

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/text"
)

// The way back to the owners. A post counts as sent when the server gave it back. When
// that did not come, the thread under the post of the owner says if it is there.

const (
	sayPart   = "I do not know if my last answer arrived in full, and I will not send it again. All of it is in the chat in Orca."
	sayNoPost = "The server did not take my last answer. It is in the chat in Orca."
	sayHalted = "The server gave my last answer another visibility or other readers than I asked for. So I took it back and stopped, until somebody looked at it. The answer is in the chat in Orca."
)

const (
	// An answer waits so long for a server that cannot be reached.
	answerAge = 7 * 24 * time.Hour
	maxOutbox = 50
	// See maxQueueBytes.
	maxOutboxBytes = 1 << 20
	// lookWait is the time that the server gets for a post whose answer was lost.
	lookWait = 2 * time.Second
	// How often one post, or one look for it, is tried after a clear no.
	maxRejects = 3
	// So many own posts are known, so that a look does not take one for another.
	maxPosted = 200
	// deleteTries is how often the bridge tries to take back a wrong post before it stops.
	deleteTries = 3
)

// outbox is what the bridge remembers about the way back. A restart may forget it.
type outbox struct {
	busy    bool
	after   time.Time
	rejects int
	// since is the first look in a row that found nothing.
	since time.Time
}

// post sends the next part of the first answer, or looks if it is there.
func (b *Bridge) post(ctx context.Context, now time.Time) error {
	s := b.store
	if b.out.busy || now.Before(b.out.after) || len(s.Outbox) == 0 {
		return nil
	}
	a := &s.Outbox[0]
	if a.Going {
		b.look(ctx, *a)
		return nil
	}
	if a.Parts == nil {
		// The parts are cut one time and saved, so their numbers stay right.
		if a.Parts = b.parts(a.Owner, a.Text); a.Parts == nil {
			b.remove(a)
			return b.save()
		}
		a.Text = ""
	}
	// The state says first that the post can be on its way. So after a kill the bridge
	// looks for it. The key stays the same for each try.
	if a.Key == "" {
		a.Key = rand.Text()
	}
	a.Going = true
	key, p := a.Key, b.compose(*a)
	if err := b.save(); err != nil {
		return err
	}
	b.out.busy = true
	b.start(func() func() error {
		// A stop of the bridge must not cut a post in the middle.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*callTime)
		defer cancel()
		got, err := b.server.Post(ctx, p)
		if err == nil && got.ID == "" {
			err = errors.New("the server gives back no post")
		}
		err = b.check(ctx, err)
		return func() error {
			b.out.busy = false
			a := b.going(key)
			if a == nil {
				return nil
			}
			switch {
			case err == nil:
				return b.arrived(ctx, a, got)
			case errors.As(err, new(Stop)):
				a.Going = false // The answer waits for the next token.
				return errors.Join(err, b.save())
			case errors.As(err, new(doubt)) || masto.Code(err) == 429:
				a.Going = false
				b.log.Warn("the server does not take a post now", "message", a.N, "error", err)
				b.out.after = time.Now().Add(b.backoff(1))
			case refused(err):
				a.Going = false
				b.rejected(a, err, sayNoPost)
			default:
				b.out.since = time.Time{}
				b.log.Warn("the server did not say if it got a post", "message", a.N, "error", err)
			}
			return b.save()
		}
	})
	return nil
}

func (b *Bridge) going(key string) *answer {
	i := slices.IndexFunc(b.store.Outbox, func(a answer) bool { return a.Going && a.Key == key })
	if i < 0 {
		return nil
	}
	return &b.store.Outbox[i]
}

// head is what stands before the words of a part. The address of the owner is the only
// mention in a post, and without it the post reaches nobody.
func head(owner string, part, of int) string {
	if of < 2 {
		return "@" + owner + " "
	}
	return fmt.Sprintf("@%s (%d/%d)\\\n", owner, part, of)
}

// maxParts keeps an answer from filling the timeline of its owner.
const maxParts = 20

// parts cuts an answer. It is nil when there is nothing to send.
func (b *Bridge) parts(owner, words string) []string {
	parts := text.Split(words, b.me.limit-len(head(owner, maxParts, maxParts)), b.me.write)
	if len(parts) > maxParts {
		parts = append(parts[:maxParts-1], strings.TrimSpace(cutNote))
	}
	return parts
}

// compose makes the post of the next part. It is the only place that makes one.
func (b *Bridge) compose(a answer) masto.Post {
	return masto.Post{Text: head(a.Owner, a.Next+1, len(a.Parts)) + b.me.write(a.Parts[a.Next]),
		ReplyTo: a.Post, Visibility: masto.Direct, ContentType: markdown, Key: a.Key}
}

// arrived checks a post that the server has, and goes on with the next part.
func (b *Bridge) arrived(ctx context.Context, a *answer, got masto.Status) error {
	s := b.store
	if err := masto.Check(got, b.me.id, s.Owners[a.Owner].ID); err != nil {
		return b.halt(ctx, a, got, err)
	}
	b.out.rejects, b.out.since = 0, time.Time{}
	s.Posted = append(s.Posted[max(0, len(s.Posted)-maxPosted+1):], got.ID)
	a.Next, a.Key, a.Going = a.Next+1, "", false
	b.saved(slog.LevelInfo, "sent", "message", a.N, "part", a.Next, "of", len(a.Parts))
	if a.Next >= len(a.Parts) {
		b.remove(a)
	}
	return b.save()
}

func (b *Bridge) remove(a *answer) {
	for i := range b.store.Outbox {
		if &b.store.Outbox[i] == a {
			b.store.Outbox = slices.Delete(b.store.Outbox, i, i+1)
			return
		}
	}
}

// rejected tries again some times, and then gives the answer up.
func (b *Bridge) rejected(a *answer, err error, say string) {
	b.log.Warn("the server refused a post or a look for it", "message", a.N, "error", err)
	b.out.after = time.Now().Add(b.backoff(b.out.rejects))
	if b.out.rejects++; b.out.rejects >= maxRejects {
		b.giveUp(a, say)
	}
}

// giveUp drops an answer, and tells the owner in its place. There is no word about a
// word of the bridge.
func (b *Bridge) giveUp(a *answer, say string) {
	b.out.rejects, b.out.since = 0, time.Time{}
	b.saved(slog.LevelError, "an answer is dropped, and not sent again; it is in the chat in orca", "message", a.N, "note", a.Note)
	if a.Note {
		b.remove(a)
		return
	}
	*a = answer{N: a.N, Owner: a.Owner, Post: a.Post, Text: say, At: wall(time.Now()), Note: true}
}

// look asks for the thread of the owner's post, for a post whose fate is not known. Only
// looks that found nothing for some time lead to a second try. An error never does.
func (b *Bridge) look(ctx context.Context, a answer) {
	key := a.Key
	b.out.busy = true
	b.start(func() func() error {
		under, err := b.server.Replies(ctx, a.Post)
		err = b.check(ctx, err)
		return func() error {
			b.out.busy = false
			a := b.going(key)
			if a == nil || ctx.Err() != nil {
				return nil
			}
			now := time.Now()
			if err != nil {
				b.out.since = time.Time{}
				switch {
				case errors.As(err, new(Stop)):
					return err
				case refused(err) && !errors.As(err, new(doubt)) && masto.Code(err) != 429:
					b.rejected(a, err, sayPart)
				default:
					b.log.Debug("a look for a post failed", "message", a.N, "error", err)
					b.out.after = now.Add(b.backoff(1))
				}
				return b.save()
			}
			same, other := b.found(*a, under)
			waited := !b.out.since.IsZero() && now.Sub(b.out.since) >= b.lookWait
			switch {
			case same != nil:
				b.saved(slog.LevelInfo, "the post is there, so it is not sent again", "message", a.N)
				return b.arrived(ctx, a, *same)
			case !waited:
				if b.out.since.IsZero() {
					b.out.since = now
				}
				b.out.after = now.Add(b.lookWait / 4)
				return nil
			case len(other) > 0:
				// The bot has a post there that the bridge does not know. It can be this
				// one, in a form that the server changed.
				b.store.Posted = append(b.store.Posted, other...)
				b.giveUp(a, sayPart)
			default:
				b.saved(slog.LevelInfo, "the post is not there, so it is sent again", "message", a.N)
				a.Going, b.out.since = false, time.Time{}
			}
			return b.save()
		}
	})
}

// found gives the post of the present part, and the ids of the other posts of the bot in
// this thread that the bridge does not know.
func (b *Bridge) found(a answer, under []masto.Status) (same *masto.Status, other []string) {
	want := bare(b.compose(a).Text)
	for i, s := range under {
		if s.Account.ID != b.me.id || s.ReplyTo != a.Post || slices.Contains(b.store.Posted, s.ID) {
			continue
		}
		if got, err := text.Plain(s.Content, "", ""); err == nil && bare(got) == want {
			return &under[i], nil
		}
		other = append(other, s.ID)
	}
	return nil, other
}

// bare is a text as it can be compared, before and after a server. The mention at its
// start, the spaces and the signs of markdown can change on the way.
func bare(s string) string {
	if i := strings.IndexFunc(s, unicode.IsSpace); i > 0 && s[0] == '@' {
		s = s[i:]
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune("\\<>`", r) {
			return -1
		}
		return r
	}, strings.ReplaceAll(s, "%40", "@"))
}

// halt is for a post that went out wrong. The state says so before the delete, so that no
// crash and no restart makes the bridge go on.
func (b *Bridge) halt(ctx context.Context, a *answer, got masto.Status, why error) error {
	b.saved(slog.LevelError, "AN ANSWER WENT OUT WRONG. the bridge takes it back and stops", "message", a.N, "error", why)
	b.store.Halt = &halt{At: wall(time.Now()), Why: why.Error(), Post: got.ID}
	b.store.Posted = append(b.store.Posted, got.ID)
	b.giveUp(a, sayHalted)
	// Also without a save, the post must go away and the bridge must stop.
	return Stop{errors.Join(b.save(), b.halted(ctx))}
}

// halted is the end of a bridge with a wrong post. It takes the post back when that is not
// done yet, and nothing else goes out.
func (b *Bridge) halted(ctx context.Context) error {
	h := b.store.Halt
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTime)
	defer cancel()
	for try := 0; !h.Deleted && try < deleteTries; try++ {
		if try > 0 {
			time.Sleep(b.backoff(try - 1))
		}
		err := b.server.Delete(ctx, h.Post)
		code := masto.Code(err)
		if h.Deleted = err == nil || code == 404 || code == 410; !h.Deleted {
			b.log.Error("the wrong post cannot be deleted", "error", err)
			continue
		}
		b.saved(slog.LevelInfo, "the wrong post is deleted")
	}
	return Stop{errors.Join(errors.New(h.String()), b.save())}
}

// expireAnswers drops what waited too long, and reports if there was any.
func (b *Bridge) expireAnswers(now time.Time) bool {
	s := b.store
	n := len(s.Outbox)
	if b.out.busy {
		return false
	}
	s.Outbox = slices.DeleteFunc(s.Outbox, func(a answer) bool { return now.Round(0).Sub(a.At) > answerAge })
	if len(s.Outbox) == n {
		return false
	}
	b.saved(slog.LevelError, "answers waited too long and are dropped; they are in the chat in orca", "count", n-len(s.Outbox))
	return true
}

// trimAnswers drops the oldest of what waits when it is too much for the state file: first
// the words of the bridge, then answers. The one on its way stays, because the bridge must
// know what became of it.
func (b *Bridge) trimAnswers() {
	s, dropped := b.store, 0
	for _, notes := range []bool{true, false} {
		for i := 0; i < len(s.Outbox) && s.tooMuch(); {
			if a := s.Outbox[i]; a.Going || a.Note != notes {
				i++
				continue
			}
			s.Outbox = slices.Delete(s.Outbox, i, i+1)
			dropped++
		}
	}
	if dropped > 0 {
		b.saved(slog.LevelError, "too many answers wait, and the oldest are dropped; they are in the chat in orca", "count", dropped)
	}
}

func (s *state) tooMuch() bool {
	size := 0
	for _, a := range s.Outbox {
		size += len(a.Text)
		for _, p := range a.Parts {
			size += len(p)
		}
	}
	return len(s.Outbox) > maxOutbox || size > maxOutboxBytes
}
