package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/text"
)

// The start at the server: who the bot is, and who its owners are.

// me is the bot, as its server knows it.
type me struct {
	id, name, host string
	// limit is the most characters of a post.
	limit int
	// write makes a text safe for this server.
	write func(string) string
}

// markdown is the only type of a post that the bridge sends.
const markdown = "text/markdown"

// minLimit leaves room for the address of an owner and some words.
const minLimit = 400

// noToken says that an error can mean a token that ended. Servers use all three.
func noToken(err error) bool {
	code := masto.Code(err)
	return code == 401 || code == 403 || code == 404
}

// refused says that the server understood a request and did not do it. With another
// error, nobody knows.
func refused(err error) bool {
	code := masto.Code(err)
	return code >= 300 && code < 500 && code != 408
}

// doubt is a refusal while the server does not say if the token still counts.
type doubt struct{ error }

func (d doubt) Unwrap() error { return d.error }

// check looks behind an error that can mean a token that ended: it asks for the own
// account. When that is refused too, the error is a Stop.
func (b *Bridge) check(ctx context.Context, err error) error {
	if !noToken(err) {
		return err
	}
	self, again := b.server.Self(ctx)
	switch {
	case again == nil && self.ID == b.me.id:
		return err
	case again == nil:
		return Stop{errors.New("the token belongs to another account now")}
	case noToken(again):
		return Stop{tokenEnded(again)}
	}
	return doubt{err}
}

func tokenEnded(err error) error {
	return fmt.Errorf("the server does not accept the token. make a new one, put it into token_file, and start the bridge: %w", err)
}

// enter does the start, and tries again when the server cannot be reached. It ends with
// a Stop when a person must change something, and with nil when ctx ends.
func (b *Bridge) enter(ctx context.Context) error {
	for fails := 0; ; fails++ {
		err := b.meet(ctx)
		if err == nil || ctx.Err() != nil {
			return nil
		}
		if errors.As(err, new(Stop)) {
			return err
		}
		b.gone(err)
		if err := b.save(); err != nil {
			return err
		}
		wait := max(b.backoff(fails), time.Until(b.server.Until()))
		b.log.Error("the bridge cannot start yet, and takes no posts", "error", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// meet asks the server for all that the gate needs. Only when all of it is there, it goes
// into the state in one write. So the gate opens for all owners or for nobody.
func (b *Bridge) meet(ctx context.Context) error {
	step := func(what string, err error) error {
		if err = fmt.Errorf("%s: %w", what, err); refused(err) && masto.Code(err) != 429 {
			return Stop{err}
		}
		return err
	}
	self, err := b.server.Self(ctx)
	if noToken(err) {
		return Stop{tokenEnded(err)}
	}
	if err != nil {
		return step("the own account", err)
	}
	about, err := b.server.Instance(ctx)
	if err != nil {
		return step("the settings of the server", err)
	}
	s := b.store
	switch address := masto.Address(self, about.Domain); {
	case self.ID == "" || address != b.cfg.Account:
		return Stop{fmt.Errorf("the token belongs to %q, and not to the account of the configuration", address)}
	case s.ID != "" && s.ID != self.ID:
		return Stop{errors.New("the account of the bot is not the one of the state file; use another state_file")}
	}
	now := me{id: self.ID, name: self.Username, limit: about.Configuration.Statuses.MaxCharacters, write: text.Markdown}
	if u, err := url.Parse(self.URL); err == nil {
		now.host = u.Hostname()
	}
	if now.limit < minLimit {
		return Stop{fmt.Errorf("the server allows only %d characters in a post, and the bridge needs %d", now.limit, minLimit)}
	}
	var warnings []string
	switch types := about.Configuration.Statuses.Types; {
	case len(types) == 0:
		now.write = text.Guarded
		warnings = append(warnings, "the server does not say if it reads markdown. an answer can show signs that do not belong to it")
	case !slices.Contains(types, markdown):
		return Stop{errors.New("the server does not take posts in markdown, and the bridge needs that to name nobody in an answer")}
	}

	owners := map[string]owner{}
	for _, address := range b.cfg.Owners {
		found, err := b.server.Lookup(ctx, address, about.Domain)
		known, old := s.Owners[address]
		switch {
		case errors.Is(err, masto.ErrNoAccount) && !old:
			// A wrong name. For one that was there before, its server can be away.
			return Stop{fmt.Errorf("owner_accounts: %w", err)}
		case err != nil:
			return step("the search for the owner "+address, err)
		case found.ID == self.ID:
			return Stop{fmt.Errorf("owner_accounts: %s is the account of the bot", address)}
		case old && known.ID != found.ID:
			return Stop{fmt.Errorf("owner_accounts: %s is another account than before. somebody else can have the address now. if it is still you, take it out of owner_accounts, start the bridge, stop it, and put it in again", address)}
		case !old:
			known = owner{ID: found.ID}
		}
		if found.Moved != nil {
			warnings = append(warnings, address+" has moved to another account. the new one is no owner until owner_accounts has it")
		}
		owners[address] = known
	}
	// What somebody wrote before they were an owner is no question.
	newest := ""
	if !s.Placed || slices.ContainsFunc(b.cfg.Owners, func(o string) bool { _, old := s.Owners[o]; return !old }) {
		if newest, err = b.server.Newest(ctx, pageSize); err != nil {
			return step("the notifications", err)
		}
	}
	if !s.Placed {
		s.Placed, s.Inbox.Mark = true, newest
	}
	for address, o := range owners {
		if _, old := s.Owners[address]; !old {
			o.From = newest
			owners[address] = o
		}
	}
	b.me = now
	s.ID, s.Owners = self.ID, owners
	for _, w := range warnings {
		b.log.Warn(w)
	}
	s.Link = link{Online: true, Since: wall(time.Now()), Warnings: warnings}
	return b.save()
}

// gone is for a server that does not answer as it should. It reports if that is new.
func (b *Bridge) gone(why error) bool {
	l := &b.store.Link
	fault := strings.ToValidUTF8(why.Error(), "")
	if !l.Online && l.Fault == fault {
		return false
	}
	if l.Online || l.Since.IsZero() {
		l.Since = wall(time.Now())
	}
	l.Online, l.Fault = false, fault
	return true
}

// back is for a server that answers again. It reports if that is new.
func (b *Bridge) back() bool {
	l := &b.store.Link
	if l.Online {
		return false
	}
	l.Online, l.Fault, l.Since = true, "", wall(time.Now())
	b.saved(slog.LevelInfo, "the server answers again")
	return true
}

// offline is for the end of the bridge.
func (b *Bridge) offline(why error) error {
	if why == nil {
		why = errors.New("the bridge was stopped")
	}
	b.gone(why)
	return b.save()
}
