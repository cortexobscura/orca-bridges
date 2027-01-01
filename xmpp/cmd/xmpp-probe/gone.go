package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/lab"
)

// What is different when an archive is off, or does not go back far enough. ejabberd keeps
// all in its example config, so these are for prosody.

// archiveOff has an account on a server that keeps nothing until the account asks for it. On
// open.test, the first look of the account turns it on.
func archiveOff(ctx context.Context, h *home) error {
	h.asIs = true
	for _, domain := range []string{first, open} {
		owner, err := h.person(ctx, "owner", domain)
		if err != nil {
			return err
		}
		address, err := h.Account(ctx, "bot", domain)
		if err != nil {
			return err
		}
		if err = owner.Send(ctx, address, "before", "before"); err != nil {
			return err
		}
		bot, err := h.login(ctx, address, "one", nil)
		if err != nil {
			return err
		}
		is := bot.Archive(ctx)
		h.note("%s: the first look says: %v", domain, is)
		if domain == first {
			err = errors.Join(expect(errors.Is(is, chat.ErrArchiveOff), "it is not off"), bot.Enable(ctx))
		} else {
			err = is
		}
		if err != nil {
			return err
		}
		// the same account after a new login, and only this one.
		bot.Close()
		if err = errors.Join(bot.again(ctx), bot.Archive(ctx)); err != nil {
			return err
		}
		if domain == first {
			if err = expect(errors.Is(owner.Archive(ctx), chat.ErrArchiveOff), "the archive of the owner changed too"); err != nil {
				return err
			}
		}
		oldest, err := bot.First(ctx)
		if err = errors.Join(err, expect(oldest.IsZero(), "the archive has something from %v", oldest)); err != nil {
			return err
		}
		if err = errors.Join(bot.ready(ctx, 0), owner.Send(ctx, address, "after", "after")); err != nil {
			return err
		}
		if _, err = bot.message(ctx, "after"); err != nil {
			return err
		}
		all, err := bot.All(ctx, chat.Query{With: owner.address, Max: 20})
		if err != nil {
			return err
		}
		h.note("%s: what came before comes live %d times, and the archive has %d of 2", domain, bot.count("before"), len(all))
		if err = expect(len(all) == 1 && all[0].Message.Attr["id"] == "after", "the archive has %d", len(all)); err != nil {
			return err
		}
	}
	return nil
}

// expired has a bot whose place is older than all that the server still has.
func expired(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	inbox := chat.Inbox{With: owner.address}
	var got []string
	read := func() error {
		got = nil
		return inbox.Read(ctx, bot.Session, 2, collect(&got, bot.address, owner.address))
	}
	for i := range 5 {
		if err = owner.Send(ctx, bot.address, chat.ID(), fmt.Sprint("old ", i)); err != nil {
			return err
		}
	}
	if err = errors.Join(read(), expect(len(got) == 5, "%q", got)); err != nil {
		return err
	}
	old, err := bot.All(ctx, chat.Query{With: owner.address, Max: 20})
	if err != nil {
		return err
	}
	if err = lab.Pause(ctx, 2100*time.Millisecond); err != nil {
		return err
	}
	name, _, _ := strings.Cut(bot.address, "@")
	if _, err = h.Call(ctx, "expire", map[string]any{"user": name, "host": first, "age": 1}); err != nil {
		return err
	}
	oldest, err := bot.First(ctx)
	if err = errors.Join(err, expect(oldest.IsZero(), "the archive still has something")); err != nil {
		return err
	}
	for i := range 5 {
		if err = owner.Send(ctx, bot.address, chat.ID(), fmt.Sprint("new ", i)); err != nil {
			return err
		}
	}
	if err = errors.Join(read(), expect(len(got) == 5 && strings.HasPrefix(got[0], "new 0") && strings.HasPrefix(got[4], "new 4"), "after it: %q", got)); err != nil {
		return err
	}
	if err = errors.Join(read(), expect(len(got) == 0, "two times: %q", got)); err != nil {
		return err
	}
	// the bridge never saves an id, and this is why.
	_, _, err = bot.Page(ctx, chat.Query{With: owner.address, After: old[4].ID, Max: 5})
	h.note("a page after an id that is gone: %v", err)
	return expect(err != nil, "the server takes an id that is gone")
}

// full writes more than the archive can hold. The oldest go.
func full(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, small)
	if err != nil {
		return err
	}
	mallory, err := h.person(ctx, "mallory", small)
	if err != nil {
		return err
	}
	if err = owner.Send(ctx, bot.address, "first", "first"); err != nil {
		return err
	}
	begin, err := bot.First(ctx)
	if err != nil {
		return err
	}
	for range 150 {
		if err = mallory.Raw(text(bot.address, chat.ID(), "x")); err != nil {
			return err
		}
	}
	if err = mallory.Ping(ctx); err != nil {
		return err
	}
	all, err := bot.All(ctx, chat.Query{With: owner.address, Max: 20})
	if err != nil {
		return err
	}
	end, err := bot.First(ctx)
	h.note("after 150 messages of a stranger, an archive with room for 100 has %d of the 1 of the owner", len(all))
	return errors.Join(err, expect(len(all) == 0 && (h.whole() || end.After(begin)), "the archive keeps more than its limit, or does not show it"))
}
