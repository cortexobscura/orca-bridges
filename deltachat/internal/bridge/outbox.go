package bridge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const (
	// Core gives up after some minutes with errors of the relay. The bridge
	// makes it go on this often, for one day.
	againEach = 30 * time.Minute
	againFor  = 24 * time.Hour
	// The relay mostly has a message after this time.
	settleTime = 3 * time.Second
	// After this time with nothing taken, the relay is probably away.
	waitLong = 10 * time.Minute
	// Core can refuse a message so many times.
	maxRefusals = 5
)

// outbox is what the bridge remembers about the present core.
type outbox struct {
	after time.Time // the next call
	fails int
	// refused counts how often core refused the present message.
	refused int
	// kept has the messages that this core surely has a job for. A core that was
	// stopped can keep a message as waiting and never send it.
	kept map[uint32]bool
	// again has the messages that core must send again. They go before a new one,
	// and nothing goes before the first look of this core, which finds them. So
	// the owner gets the parts of an answer in their order.
	again []uint32
	ready bool
	// waits is since when core has a message and the relay takes none, and warned
	// is true when the log has that. A new core changes neither. looked is the
	// last look.
	waits  time.Time
	looked time.Time
	warned bool
}

// give hands one thing to core: a message to send again, or the next reaction or
// message. More of them can wait in core at the same time, because core keeps
// their order.
func (b *Bridge) give(ctx context.Context) {
	if len(b.outbox.again) > 0 {
		b.resend(ctx)
		return
	}
	n := slices.IndexFunc(b.state.Outbox, func(i item) bool { return i.ID == 0 })
	if n < 0 {
		return
	}
	b.giving = true
	if i := b.state.Outbox[n]; i.React {
		b.reactTo(ctx, i)
	} else {
		b.prepare(ctx, i)
	}
}

// sendAgain notes a message that core can have without a job for it.
func (b *Bridge) sendAgain(id uint32) {
	b.outbox.kept[id] = true
	b.outbox.again = append(b.outbox.again, id)
}

func (b *Bridge) resend(ctx context.Context) {
	b.giving = true
	id := b.outbox.again[0]
	b.outbox.again = b.outbox.again[1:]
	c, account := b.core, b.account
	b.start(func() func() error {
		err := c.Resend(ctx, account, id)
		return func() error {
			b.giving = false
			b.outbox.after = b.now().Add(pause)
			if err != nil {
				b.log.Warn("core did not send a message again", "message", id, "reason", reason(err))
				if b.core == c {
					delete(b.outbox.kept, id)
				}
			}
			return nil
		}
	})
}

// reactTo gives a reaction to core. A crash repeats it, which changes nothing.
func (b *Bridge) reactTo(ctx context.Context, i item) {
	c, account := b.core, b.account
	b.start(func() func() error {
		err := c.React(ctx, account, i.Reply, i.Text)
		return func() error {
			b.giving = false
			_, refused := errors.AsType[*deltachat.RPCError](err)
			if err != nil && !refused {
				b.giveLater(err)
				return nil
			}
			b.outbox.fails, b.outbox.refused, b.outbox.after = 0, 0, b.now().Add(pause)
			if refused && i.Text != received {
				// The answer of the bot must arrive in some form.
				now := b.state.item(i.Key)
				now.React, now.Reply = false, 0
			} else {
				b.state.remove(i.Key)
			}
			return b.commit()
		}
	})
}

func (b *Bridge) giveLater(err error) {
	wait := backoff(b.outbox.fails)
	b.outbox.fails++
	b.outbox.after = b.now().Add(wait)
	b.log.Warn("nothing was given to core", "reason", reason(err), "retry_in", wait)
}

// prepare makes a send safe to repeat. Core takes no id of ours, so the highest
// id of the chat is saved first. After a crash the message is there when one of
// our own above that id has the same text.
func (b *Bridge) prepare(ctx context.Context, i item) {
	c, account, chat := b.core, b.account, b.state.Owner.Chat
	// A message that never can be read must not stop all answers.
	skip := b.outbox.fails >= maxRefusals
	b.start(func() func() error {
		highest, id, err := findOwn(ctx, c, account, chat, i, skip)
		return func() error {
			if err != nil || b.core != c || ctx.Err() != nil {
				b.giving = false
				if err != nil {
					b.giveLater(err)
				}
				return nil
			}
			now := b.state.item(i.Key)
			if id != 0 {
				b.giving = false
				now.ID = id
				b.log.Info("core had a message already", "message", id)
				b.sendAgain(id)
				return b.commit()
			}
			now.Tried, now.Above = true, highest
			if err := b.commit(); err != nil {
				b.giving = false
				return err
			}
			b.send(ctx, *now)
			return nil
		}
	})
}

// findOwn returns the highest id of the chat and, after an earlier try, the id
// that the message got, or 0.
func findOwn(ctx context.Context, c Core, account, chat uint32, i item, skip bool) (highest, id uint32, err error) {
	ids, err := c.MessageIDs(ctx, account, chat)
	if err != nil || len(ids) == 0 {
		return 0, 0, err
	}
	for _, id := range ids {
		if !i.Tried || id <= i.Above {
			continue
		}
		m, err := c.Message(ctx, account, id)
		if _, refused := errors.AsType[*deltachat.RPCError](err); refused && skip {
			continue
		}
		if err != nil {
			return 0, 0, err
		}
		if m.FromID == deltachat.SelfID && sameText(m.Text, i.Text) {
			return 0, id, nil
		}
	}
	return slices.Max(ids), 0, nil
}

// sameText ignores characters that nobody sees, because core takes some of them
// out of a message that it sends.
func sameText(a, b string) bool {
	seen := func(s string) string {
		return strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Cf, r) {
				return -1
			}
			return r
		}, s))
	}
	return seen(a) == seen(b)
}

func (b *Bridge) send(ctx context.Context, i item) {
	c, account, chat := b.core, b.account, b.state.Owner.Chat
	b.start(func() func() error {
		id, err := c.Send(ctx, account, chat, i.Text, i.Reply)
		return func() error {
			b.giving = false
			now := b.state.item(i.Key)
			if err == nil {
				b.outbox.fails, b.outbox.refused, b.outbox.after = 0, 0, b.now().Add(pause)
				if b.core == c {
					b.outbox.kept[id] = true
				}
				now.ID = id
				// So the record says soon that the relay has it.
				if soon := b.now().Add(settleTime); b.inbox.after.After(soon) {
					b.inbox.after = soon
				}
				return b.commit()
			}
			_, refused := errors.AsType[*deltachat.RPCError](err)
			b.giveLater(err)
			if refused {
				b.outbox.refused++
			}
			switch {
			case !refused:
				// Core can still finish it, and then a second one would follow. So
				// this core ends, and the next one is asked for the message.
				if b.core == c && ctx.Err() == nil {
					c.Kill()
				}
				return nil
			case now.Reply != 0:
				now.Reply = 0 // perhaps the owner deleted that message
			case b.outbox.refused >= maxRefusals:
				b.outbox.fails, b.outbox.refused = 0, 0
				b.giveUp(i.Key, "core refused it")
			default:
				return nil
			}
			return b.commit()
		}
	})
}

func (b *Bridge) giveUp(key, why string) {
	b.log.Error("a message for the owner was not delivered", "reason", why)
	b.state.remove(key)
	b.state.GivenUp++
}

// delivered moves each message that core has forward by its state. It reports
// whether something changed.
func (b *Bridge) delivered(f found, asked []uint32, now time.Time) bool {
	changed, took := false, false
	for _, i := range slices.Clone(b.state.Outbox) {
		if i.ID == 0 || !slices.Contains(asked, i.ID) {
			continue
		}
		m, read := f.own[i.ID]
		is := b.state.item(i.Key)
		switch {
		case !slices.Contains(f.ids, i.ID):
			// A timer of the chat removed it, so it was given to core.
			b.state.remove(i.Key)
		case !read:
			continue
		case m.FromID != deltachat.SelfID || !sameText(m.Text, i.Text):
			// Core lost it in a power cut, and the id has a new owner.
			is.ID = 0
		case m.State >= deltachat.StateDelivered:
			b.state.remove(i.Key)
			b.state.LastDelivery, took = now, true
			b.log.Info("the relay has a message", "message", i.ID)
		case m.State == deltachat.StateFailed && i.Failed.IsZero():
			is.Failed, is.Again = now, now
			b.log.Warn("core gave up on a message, and gets it again later", "message", i.ID)
		case m.State == deltachat.StateFailed && now.Sub(i.Failed) >= againFor:
			b.giveUp(i.Key, "the relay did not take it for a day")
		case m.State == deltachat.StateFailed && now.Sub(i.Again) >= againEach:
			is.Again = now
			b.sendAgain(i.ID)
		case m.State != deltachat.StateFailed && !b.outbox.kept[i.ID]:
			b.sendAgain(i.ID)
			continue
		default:
			continue
		}
		changed = true
	}
	b.waiting(took, now)
	return changed
}

// waiting writes one warning when the relay takes nothing for a long time, and
// one line when it takes something again or nothing waits any more. Core says nothing about it by itself.
func (b *Bridge) waiting(took bool, now time.Time) {
	o := &b.outbox
	n := slices.IndexFunc(b.state.Outbox, func(i item) bool { return i.ID != 0 })
	// With no core, or in a sleep, nobody looked and the relay had no chance. The
	// clock can also go back.
	if gap := now.Sub(o.looked); gap < 0 || gap > 2*lookEach {
		o.waits = time.Time{}
	}
	o.looked = now
	if took || n < 0 {
		switch {
		case !o.warned:
		case took:
			b.log.Info("the relay takes messages again")
		default:
			// It can be given up, so this says nothing about the relay.
			b.log.Info("no message waits in core any more")
		}
		o.waits, o.warned = time.Time{}, false
	}
	if n < 0 {
		return
	}
	if o.waits.IsZero() {
		o.waits = now
	}
	if !o.warned && now.Sub(o.waits) >= waitLong {
		o.warned = true
		i := b.state.Outbox[n]
		b.log.Warn("a message for the owner waits in core, and the relay does not take it. look at the network and the relay",
			"message", i.ID, "since", i.At.Format(time.RFC3339))
	}
}
