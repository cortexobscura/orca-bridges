package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/lab"
)

func pinged(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	start, later := time.Now(), 0
	for range 20 {
		id := chat.ID()
		if err = bot.Send(ctx, owner.address, id, "an answer"); err != nil {
			return err
		}
		there, err := bot.Sent(ctx, owner.address, id, start)
		// on a busy computer, mnesia did not show it to the first look one time. the bridge
		// looks five times too.
		for n := 1; n < 5 && err == nil && !there; n++ {
			later++
			if err = lab.Pause(ctx, 500*time.Millisecond); err == nil {
				there, err = bot.Sent(ctx, owner.address, id, start)
			}
		}
		if err = errors.Join(err, expect(there, "the archive does not have it after the ping")); err != nil {
			return err
		}
	}
	h.note("20 messages, and %d looks found nothing at first", later)
	there, err := bot.Sent(ctx, owner.address, "never-sent", start)
	return errors.Join(err, expect(!there, "the archive has what was never sent"))
}

// onlyOnce says that the owner has a message exactly one time, also in the archive.
func (p *person) onlyOnce(ctx context.Context, from *person, id string) error {
	if _, err := p.message(ctx, id); err != nil {
		return err
	}
	if err := p.nothing(ctx, from, "", func(*chat.Node) bool { return false }); err != nil {
		return err
	}
	all, err := p.All(ctx, chat.Query{With: from.address, Max: 50})
	if err != nil {
		return err
	}
	n := 0
	for _, i := range all {
		if i.Message.Attr["id"] == id {
			n++
		}
	}
	return expect(p.count(id) == 1 && n == 1, "the owner got it %d times, and has it %d times in the archive", p.count(id), n)
}

// deliver sends a message and repairs it after a broken connection, as the bridge must.
func (p *person) deliver(ctx context.Context, to, id, words string) (again bool, err error) {
	start := time.Now()
	if err = p.Send(ctx, to, id, words); err == nil {
		return false, nil
	}
	if err = p.back(ctx); err != nil {
		return false, err
	}
	// the server can still be at work on the old connection for a moment.
	for range 5 {
		there, err := p.Sent(ctx, to, id, start)
		if err != nil || there {
			return false, err
		}
		if err = lab.Pause(ctx, 400*time.Millisecond); err != nil {
			return false, err
		}
	}
	return true, p.Send(ctx, to, id, words)
}

// broken cuts the connection at many places of a message, and after it.
func broken(domain string) steps {
	return func(ctx context.Context, h *home) error {
		owner, err := h.person(ctx, "owner", domain)
		if err != nil {
			return err
		}
		address, err := h.Account(ctx, "bot", domain)
		if err != nil {
			return err
		}
		proxy, err := lab.NewProxy(ctx, h.at(lab.DirectTLS))
		if err != nil {
			return err
		}
		defer proxy.Close()
		bot, err := h.login(ctx, address, "one", func(o *chat.Options) { o.Host = proxy.Address })
		if err != nil {
			return err
		}
		if err = bot.ready(ctx, 0); err != nil {
			return err
		}
		lost, arrived := 0, 0
		// the message is one tls record of about 350 bytes, and the ping is the next one. at 0,
		// both go through, and only the answer is lost.
		for _, n := range []int{1, 100, 250, 0, 400, 420, 450, 480, 0} {
			id := chat.ID()
			if n == 0 {
				proxy.Deaf(true)
				go func() { time.Sleep(200 * time.Millisecond); proxy.Deaf(false); proxy.Cut() }()
			} else {
				proxy.CutAfter(n)
			}
			again, err := bot.deliver(ctx, owner.address, id, strings.Repeat("an answer ", 10))
			proxy.CutAfter(-1)
			if err != nil {
				return fmt.Errorf("cut after %d: %w", n, err)
			}
			if again {
				lost++
			} else {
				arrived++
			}
			if err = errors.Join(bot.Ping(ctx), owner.onlyOnce(ctx, bot, id)); err != nil {
				return fmt.Errorf("cut after %d: %w", n, err)
			}
		}
		h.note("%d were not there and sent again, %d were there", lost, arrived)
		return expect(lost > 0 && arrived > 0, "the cuts are not at the right places: %d lost, %d arrived", lost, arrived)
	}
}

// slow makes the server wait because of its limit for the speed, so that a part of what the
// bot sent is still unread when the connection is cut. One bot comes back at once with the
// same resource, and the other one does not.
func slow(ctx context.Context, h *home) error {
	var group sync.WaitGroup
	var back, not error
	group.Go(func() { back = unread(ctx, h, true) })
	group.Go(func() { not = unread(ctx, h, false) })
	group.Wait()
	return errors.Join(back, not)
}

func unread(ctx context.Context, h *home, back bool) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	start := time.Now()
	big := 40000
	if h.prosody() {
		big = 130000 // it takes more at once
	}
	if err = bot.Raw(text(owner.address, "big", strings.Repeat("a", big))); err != nil {
		return err
	}
	id := chat.ID()
	if err = bot.Raw(text(owner.address, id, "an answer")); err != nil {
		return err
	}
	bot.Cut()
	var login time.Time
	if back {
		if err = bot.again(ctx); err != nil {
			return err
		}
		login = time.Now() // the server has the clock of the same computer
	}
	// without the cut, the server has all of it after 9 seconds.
	if err = lab.Pause(ctx, 14*time.Second); err != nil {
		return err
	}
	if !back {
		if err = bot.back(ctx); err != nil {
			return err
		}
	}
	there, err := bot.Sent(ctx, owner.address, id, start)
	if err != nil {
		return err
	}
	h.note("the message behind %d bytes, after a cut. the bot is back at once: %v. it arrived: %v", big, back, there)
	if back && there {
		items, err := bot.All(ctx, chat.Query{With: owner.address, Max: 50})
		if err != nil {
			return err
		}
		// prosody can take all of it before the login. then it is there for the first look.
		at := items[len(items)-1].Time
		h.note("it arrived %.3fs before the end of the new login", login.Sub(at).Seconds())
		return expect(h.prosody() && at.Before(login), "a message arrives after the new login")
	}
	return nil
}

func ownerAway(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	owner.Close()
	// one more than the server keeps in its offline store.
	const all = 101
	sent := map[string]bool{}
	for range all {
		id := chat.ID()
		sent[id] = true
		if err = bot.Raw(text(owner.address, id, "x")); err != nil {
			return err
		}
	}
	if err = bot.Ping(ctx); err != nil {
		return err
	}
	refused := 0
	for _, n := range bot.got() {
		if n.Name.Local == "message" && n.Attr["type"] == "error" {
			refused++
			if _, why := chat.Read(n, bot.address, []string{owner.address}); why != chat.Kind {
				return fmt.Errorf("the gate says %q for a message that came back", why)
			}
		}
	}
	before := len(owner.got())
	if err = owner.back(ctx); err != nil {
		return err
	}
	live := 0
	for _, n := range owner.got()[before:] {
		if sent[n.Attr["id"]] {
			live++
		}
	}
	items, err := owner.All(ctx, chat.Query{With: bot.address, Max: 50})
	if err != nil {
		return err
	}
	h.note("%d answers to an owner who is away: %d come back as an error, %d come at the login, %d are in the archive of the owner", all, refused, live, len(items))
	return expect(len(items) == all, "the archive of the owner has %d of %d", len(items), all)
}

var samples = []string{
	"two lines\n\n  and a space at the start",
	"<b>&amp; ]]> \"quotes\" 'and' more </body></message>",
	"ünï 漢字 👩‍👩‍👧 \u202e",
	"a tab\tand a return\r\nthe end",
	" spaces around ",
}

func texts(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	for _, s := range append(samples, "a zero \x00 and an escape \x1b[31m") {
		id := chat.ID()
		if err = bot.Send(ctx, owner.address, id, s); err != nil {
			return err
		}
		n, err := owner.message(ctx, id)
		if err != nil {
			return err
		}
		want := strings.Map(func(r rune) rune {
			if r == 0 || r == 0x1b {
				return '\ufffd'
			}
			return r
		}, s)
		// the server sends a return as it is, and xml reads that as a line break.
		want = strings.ReplaceAll(want, "\r\n", "\n")
		mail, _ := chat.Read(n, owner.address, []string{bot.address})
		if err = expect(mail.Text == want, "%q comes as %q", s, mail.Text); err != nil {
			return err
		}
	}
	return nil
}
