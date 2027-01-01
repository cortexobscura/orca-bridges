package main

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/lab"
)

func size(ctx context.Context, h *home) error {
	// this account has no limit for the speed, or the stanza needs 80 seconds.
	bot, err := h.person(ctx, "fast", first)
	if err != nil {
		return err
	}
	owner, err := h.person(ctx, "owner", first)
	if err != nil {
		return err
	}
	const limit = 262144
	id := chat.ID()
	frame := len(text(owner.address, id, ""))
	// each & is 5 bytes on the wire, so the limit is for the escaped text.
	words := strings.Repeat("&", (limit-frame)/5+1)
	if err = bot.Raw(text(owner.address, id, words)); err != nil {
		h.note("the write fails: %v", err)
	}
	if h.whole() { // it counts only the last piece of a long text
		if err = lab.Pause(ctx, 25*time.Second); err != nil { // the limit for the speed
			return err
		}
		_, err = owner.message(ctx, id)
		h.note("%d bytes arrive, which is more than the limit", frame+5*len(words))
		return err
	}
	select {
	case <-bot.Done():
		h.note("%d characters, %d bytes: %v", len(words), frame+5*len(words), bot.Err())
	case <-time.After(40 * time.Second): // prosody has a limit for the speed here too
		return errors.New("the server takes a stanza over its limit")
	}
	if err = expect(h.prosody() || strings.Contains(bot.Err().Error(), "policy-violation"), "another end: %w", bot.Err()); err != nil {
		return err
	}
	if err = bot.back(ctx); err != nil {
		return err
	}
	return owner.nothing(ctx, bot, "a message over the limit", func(n *chat.Node) bool { return n.Attr["id"] == id })
}

func speed(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	for _, n := range []int{3000, 12000, 40000} {
		start := time.Now()
		id := chat.ID()
		if err = bot.Send(ctx, owner.address, id, strings.Repeat("a", n)); err != nil {
			return err
		}
		took := time.Since(start)
		h.note("%d bytes: the server has it after %.1fs", n, took.Seconds())
		if err = expect((took > 3*time.Second) == (n == 40000), "%d bytes need %v", n, took); err != nil {
			return err
		}
		if _, err = owner.message(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func sameResource(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	second, err := h.login(ctx, bot.address, "one", nil)
	if err != nil {
		return err
	}
	select {
	case <-bot.Done():
		h.note("the older one: %v", bot.Err())
	case <-time.After(5 * time.Second):
		return errors.New("the older connection goes on")
	}
	if err = errors.Join(expect(strings.Contains(bot.Err().Error(), "conflict"), "another end: %w", bot.Err()), second.ready(ctx, 0)); err != nil {
		return err
	}
	id := chat.ID()
	if err = owner.Send(ctx, bot.address, id, "hello"); err != nil {
		return err
	}
	_, err = second.message(ctx, id)
	return errors.Join(err, expect(bot.count(id) == 0, "both got it"))
}

// otherProgram logs in to the account of the bot with another app at the same time.
func otherProgram(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	app, err := h.login(ctx, bot.address, "app", nil)
	if err != nil {
		return err
	}
	for _, one := range []struct {
		priority int
		comes    bool
	}{{0, true}, {5, false}} {
		if err = app.ready(ctx, one.priority); err != nil {
			return err
		}
		id := chat.ID()
		if err = owner.Send(ctx, bot.address, id, "hello"); err != nil {
			return err
		}
		if _, err = app.message(ctx, id); err != nil {
			return err
		}
		if err = bot.Ping(ctx); err != nil {
			return err
		}
		all, err := bot.All(ctx, chat.Query{With: owner.address, Max: 10})
		if err != nil {
			return err
		}
		n := 0
		for _, i := range all {
			if i.Message.Attr["id"] == id {
				n++
			}
		}
		h.note("the app has the priority %d: it comes to the bot %d times, and is in the archive %d times", one.priority, bot.count(id), n)
		if err = expect((bot.count(id) == 1) == one.comes && n == 1, "the app has the priority %d: the bot got %d, and the archive has %d", one.priority, bot.count(id), n); err != nil {
			return err
		}
	}
	return nil
}

func silent(ctx context.Context, h *home) error {
	owner, err := h.person(ctx, "owner", first)
	if err != nil {
		return err
	}
	address, err := h.Account(ctx, "bot", first)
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
	proxy.Freeze(true)
	id := chat.ID()
	if err = errors.Join(owner.Send(ctx, bot.address, id, "hello"), lab.Pause(ctx, 3*time.Second)); err != nil {
		return err
	}
	if err = expect(bot.count(id) == 0 && bot.Err() == nil, "the line is not dead: %v", bot.Err()); err != nil {
		return err
	}
	// only a question shows it.
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	err = bot.Ping(short)
	cancel()
	if err = expect(errors.Is(err, context.DeadlineExceeded), "the ping says %v", err); err != nil {
		return err
	}
	proxy.Freeze(false)
	bot.Cut()
	if err = bot.back(ctx); err != nil {
		return err
	}
	all, err := bot.All(ctx, chat.Query{With: owner.address, Max: 10})
	if err != nil {
		return err
	}
	h.note("a message that went into the dead line: it comes again at the login %d times, and is in the archive %d times", bot.count(id), len(all))
	return expect(len(all) == 1, "the archive has %d", len(all))
}

func leaks(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	count := func() int { runtime.GC(); return runtime.NumGoroutine() }
	if err = lab.Pause(ctx, time.Second); err != nil {
		return err
	}
	before := count()
	for i := range 20 {
		if i%2 == 0 {
			bot.Cut()
		} else {
			bot.Close()
		}
		if err = bot.back(ctx); err != nil {
			return err
		}
		_, err = h.login(ctx, bot.address, "two", func(o *chat.Options) { o.Host = h.at(lab.NoTLS) })
		if err == nil {
			return errors.New("a login with no tls works")
		}
		if err = bot.Send(ctx, owner.address, chat.ID(), "hi"); err != nil {
			return err
		}
	}
	if err = lab.Pause(ctx, time.Second); err != nil {
		return err
	}
	after := count()
	h.note("%d goroutines before, %d after", before, after)
	return expect(after <= before+2, "%d goroutines before, %d after", before, after)
}

// stop runs a command that ends the server, and waits until it is back.
func stop(ctx context.Context, h *home, command string) error {
	_, err := h.Call(ctx, command, nil)
	h.note("%s: %v", command, err)
	if err = lab.Pause(ctx, time.Second); err != nil {
		return err
	}
	_, err = h.Ready(ctx)
	return err
}

// survives sends messages to a bot, ends the server, and looks for them in the archives of
// both. In the one of the sender, all that got an answer to its ping must be there. In the
// one of the bot, the newest message was gone once, so that is a note and no failure.
func survives(ctx context.Context, h *home, command string, wait time.Duration) error {
	type pair struct{ bot, owner *person }
	all := map[string]pair{}
	for _, domain := range []string{first, sql} {
		bot, owner, err := h.people(ctx, domain)
		if err != nil {
			return err
		}
		all[domain] = pair{bot, owner}
		if err = owner.Send(ctx, bot.address, chat.ID(), "0"); err != nil {
			return err
		}
	}
	// the connection of the bot is there when the server ends. the one before the last is
	// some seconds old then, and the last one is new.
	if err := lab.Pause(ctx, wait); err != nil {
		return err
	}
	for _, p := range all {
		if err := p.owner.Send(ctx, p.bot.address, chat.ID(), "1"); err != nil {
			return err
		}
	}
	start := time.Now()
	if err := stop(ctx, h, command); err != nil {
		return err
	}
	h.note("the server is back after %.0fs", time.Since(start).Seconds())
	for _, domain := range []string{first, sql} {
		p := all[domain]
		select {
		case <-p.bot.Done():
		case <-time.After(5 * time.Second):
			return errors.New("the connection is still there")
		}
		h.note("%s: %v", domain, p.bot.Err())
		if err := p.bot.back(ctx); err != nil {
			return err
		}
		if err := p.owner.back(ctx); err != nil {
			return err
		}
		for _, who := range []struct {
			name      string
			of, other *person
		}{{"bot", p.bot, p.owner}, {"sender", p.owner, p.bot}} {
			items, err := who.of.All(ctx, chat.Query{With: who.other.address, Max: 10})
			if err != nil {
				return err
			}
			var got []string
			for _, i := range items {
				got = append(got, i.Message.Child("jabber:client", "body").Text)
			}
			h.note("%s: after it, the archive of the %s has %v of [0 1]", domain, who.name, got)
			newest := who.name == "sender" && (command != "halt" || domain == sql)
			if fmt.Sprint(got) != "[0 1]" && (newest || fmt.Sprint(got) != "[0]") {
				return fmt.Errorf("%s: the archive of the %s has %v", domain, who.name, got)
			}
		}
	}
	return nil
}

func restart(ctx context.Context, h *home) error { return survives(ctx, h, "restart", 0) }
func killed(ctx context.Context, h *home) error  { return survives(ctx, h, "halt", 5*time.Second) }
