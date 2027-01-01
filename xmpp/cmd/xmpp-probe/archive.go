package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/lab"
)

type steps = func(context.Context, *home) error

// collect reads an inbox and keeps the texts of the orders.
func collect(got *[]string, bot string, owner string) func(chat.Item) error {
	return func(i chat.Item) error {
		mail, why := chat.Read(i.Message, bot, []string{owner})
		if why == chat.Order {
			*got = append(*got, mail.Text)
		}
		return nil
	}
}

func away(domain string) steps {
	return func(ctx context.Context, h *home) error {
		bot, owner, err := h.people(ctx, domain)
		if err != nil {
			return err
		}
		mallory, err := h.person(ctx, "mallory", domain)
		if err != nil {
			return err
		}
		if err = bot.Archive(ctx); err != nil {
			return err
		}
		bot.Close()
		var want []string
		for i := range 14 {
			want = append(want, fmt.Sprint("number ", i))
			if err = errors.Join(owner.Send(ctx, bot.address, chat.ID(), want[i]), mallory.Send(ctx, bot.address, chat.ID(), "a stranger")); err != nil {
				return err
			}
		}
		before := len(bot.got())
		if err = bot.back(ctx); err != nil {
			return err
		}
		live := 0
		for _, n := range bot.got()[before:] {
			if n.Name.Local == "message" {
				live++
			}
		}
		h.note("28 messages came while the bot was away. %d of them come again at the login", live)
		// pages of 4, and a stop in the middle.
		inbox := chat.Inbox{With: owner.address}
		var got []string
		keep := collect(&got, bot.address, owner.address)
		stop := errors.New("stop")
		err = inbox.Read(ctx, bot.Session, 4, time.Now(), func(i chat.Item) error {
			if len(got) == 6 {
				return stop
			}
			return keep(i)
		})
		if !errors.Is(err, stop) {
			return fmt.Errorf("the first read does not stop: %w", err)
		}
		for range 2 {
			if err = inbox.Read(ctx, bot.Session, 4, time.Now(), keep); err != nil {
				return err
			}
		}
		return expect(slices.Equal(got, want), "the bot handles %q", got)
	}
}

// busy reads while two devices of the owner write, and while the connection of the bot is
// cut again and again.
func busy(domain string) steps {
	return func(ctx context.Context, h *home) error {
		bot, owner, err := h.people(ctx, domain)
		if err != nil {
			return err
		}
		phone, err := h.login(ctx, owner.address, "phone", nil)
		if err != nil {
			return err
		}
		const each = 25
		var (
			group sync.WaitGroup
			fail  = make(chan error, 2)
			quiet = make(chan struct{})
		)
		for _, p := range []*person{owner, phone} {
			group.Go(func() {
				for i := range each {
					if err := p.Send(ctx, bot.address, chat.ID(), fmt.Sprintf("%s %d", p.Full, i)); err != nil {
						fail <- err
						return
					}
					_ = lab.Pause(ctx, 20*time.Millisecond)
				}
			})
		}
		go func() { group.Wait(); close(quiet) }()
		inbox := chat.Inbox{With: owner.address}
		var got []string
		keep := collect(&got, bot.address, owner.address)
		cuts, cut, last := 0, time.Now(), false
		for !last {
			select {
			case <-quiet:
				last = true
			case <-bot.bell:
			}
			if time.Since(cut) > 80*time.Millisecond {
				cut = time.Now()
				if !last {
					cuts++
				}
				bot.Cut()
				if err = bot.back(ctx); err != nil {
					return err
				}
			}
			if err = inbox.Read(ctx, bot.Session, 7, time.Now(), keep); err != nil {
				return err
			}
		}
		select {
		case err = <-fail:
			return err
		default:
		}
		// what the server took just before the last read can be in the archive a moment later.
		late := 2*each - len(got)
		for range 10 {
			if len(got) >= 2*each {
				break
			}
			if err = lab.Pause(ctx, 200*time.Millisecond); err != nil {
				return err
			}
			if err = inbox.Read(ctx, bot.Session, 7, time.Now(), keep); err != nil {
				return err
			}
		}
		h.note("%d cuts while %d messages came. %d were not there at the last read, and %d are missing 2 seconds later", cuts, 2*each, late, 2*each-len(got))
		lost, err := h.missing(ctx, bot, []*person{owner, phone}, got)
		if err != nil {
			return err
		}
		once := map[string]int{}
		for _, t := range got {
			once[t]++
		}
		// a slow server leaves the time for fewer cuts. 3 to 6 is normal.
		return expect(len(got) == len(once) && len(got)+lost == 2*each && lost == 0 && cuts >= 1,
			"%d messages are handled, %d different ones, %d were never in the archive, with %d cuts", len(got), len(once), lost, cuts)
	}
}

func ids(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	const sid = "urn:xmpp:sid:0"
	for _, one := range []struct{ name, inner string }{
		{"nothing", ""},
		{"an id of the owner for the archive of the bot", "<stanza-id xmlns='" + sid + "' by='" + bot.address + "' id='1'/>"},
		{"an id by the server", "<stanza-id xmlns='" + sid + "' by='" + first + "' id='1'/>"},
		{"an id in capitals", "<stanza-id xmlns='" + sid + "' by='BOT@CHAT.TEST' id='1'/><stanza-id xmlns='" + sid + "' by='" + bot.Full + "' id='1'/>"},
		{"an id by another domain", "<stanza-id xmlns='" + sid + "' by='x@example.org' id='1'/>"},
		{"a wish not to keep it", "<no-store xmlns='urn:xmpp:hints'/><stanza-id xmlns='" + sid + "' by='" + bot.address + "' id='1'/>"},
	} {
		id := chat.ID()
		if err = owner.Raw(fmt.Sprintf("<message type='chat' to='%s' id='%s'><body>hi</body>%s</message>", bot.address, id, one.inner)); err != nil {
			return err
		}
		n, err := bot.message(ctx, id)
		if err != nil {
			return err
		}
		var own, others []string
		for _, c := range n.Nodes {
			if c.Name.Space == sid && c.Name.Local == "stanza-id" {
				if c.Attr["by"] == bot.address {
					own = append(own, c.Attr["id"])
				} else {
					others = append(others, c.Attr["by"])
				}
			}
		}
		all, err := bot.All(ctx, chat.Query{With: owner.address, Max: 20})
		if err != nil {
			return err
		}
		i := slices.IndexFunc(all, func(i chat.Item) bool { return i.Message.Attr["id"] == id })
		h.note("%s: %d ids of the own archive, others by %q, in the archive: %v", one.name, len(own), others, i >= 0)
		switch {
		case one.name == "a wish not to keep it":
			forged := h.prosody() && len(own) == 1 && own[0] == "1"
			err = expect((len(own) == 0 || forged) && i < 0, "%s: the ids are %q", one.name, own)
		case i < 0:
			err = fmt.Errorf("%s: it is not in the archive", one.name)
		case h.prosody():
			// a forged one stays, in front of the one of the server.
			err = expect(slices.Contains(own, all[i].ID) && own[len(own)-1] == all[i].ID, "%s: the ids are %q, and %s in the archive", one.name, own, all[i].ID)
		default:
			err = expect(len(own) == 1 && own[0] == all[i].ID && own[0] != "1", "%s: the ids are %q, and %s in the archive", one.name, own, all[i].ID)
		}
		if err != nil {
			return err
		}
	}
	// the same id of the sender, two times: these are two messages for the server.
	for range 2 {
		if err = owner.Send(ctx, bot.address, "the-same", "hi"); err != nil {
			return err
		}
	}
	all, err := bot.All(ctx, chat.Query{With: owner.address, Max: 20})
	if err != nil {
		return err
	}
	all = slices.DeleteFunc(all, func(i chat.Item) bool { return i.Message.Attr["id"] != "the-same" })
	return expect(len(all) == 2 && all[0].ID != all[1].ID, "two messages with one id of the sender are %d in the archive", len(all))
}

func noArchive(ctx context.Context, h *home) error {
	bot, err := h.person(ctx, "bot", bare)
	if err != nil {
		return err
	}
	err = bot.Archive(ctx)
	h.note("no mod_mam: %v", err)
	if err = expect(err != nil, "a server with no archive is taken"); err != nil {
		return err
	}
	bot, err = h.person(ctx, "bot", first)
	if err != nil {
		return err
	}
	if err = bot.Archive(ctx); err != nil {
		return err
	}
	for _, p := range []string{"<prefs xmlns='urn:xmpp:mam:2' default='roster'/>", "<prefs xmlns='urn:xmpp:mam:2' default='always'><never><jid>owner@chat.test</jid></never></prefs>"} {
		if _, err = bot.Ask(ctx, "", "set", p); err != nil {
			return err
		}
		err = bot.Archive(ctx)
		h.note("%s: %v", p, err)
		if err = expect(err != nil, "an archive that is off is taken"); err != nil {
			return err
		}
	}
	return nil
}

func notOnline(ctx context.Context, h *home) error {
	owner, err := h.person(ctx, "owner", first)
	if err != nil {
		return err
	}
	address, err := h.Account(ctx, "bot", first)
	if err != nil {
		return err
	}
	bot, err := h.login(ctx, address, "one", nil)
	if err != nil {
		return err
	}
	id := chat.ID()
	if err = errors.Join(owner.Send(ctx, bot.address, id, "hello"), bot.Ping(ctx)); err != nil {
		return err
	}
	all, err := bot.All(ctx, chat.Query{With: owner.address, Max: 5})
	if err != nil {
		return err
	}
	if err = expect(bot.count(id) == 0 && len(all) == 1, "%d came, %d in the archive", bot.count(id), len(all)); err != nil {
		return err
	}
	if err = bot.ready(ctx, 0); err != nil {
		return err
	}
	_, err = bot.message(ctx, id)
	h.note("it comes when the bot goes online: %v", err == nil)
	id = chat.ID()
	if err = owner.Send(ctx, bot.address, id, "hello"); err != nil {
		return err
	}
	_, err = bot.message(ctx, id)
	return err
}

// missing looks for each message that the bot did not handle. One that is in the archive of
// the bot is an error of the bot. One that is not there is lost in the server.
func (h *home) missing(ctx context.Context, bot *person, from []*person, got []string) (lost int, err error) {
	all, err := bot.All(ctx, chat.Query{With: from[0].address, Max: 50})
	if err != nil {
		return 0, err
	}
	sent, err := from[0].All(ctx, chat.Query{With: bot.address, Max: 50})
	if err != nil {
		return 0, err
	}
	for _, i := range sent {
		id, words := i.Message.Attr["id"], i.Message.Child("jabber:client", "body").Text
		if slices.Contains(got, words) {
			continue
		}
		if slices.ContainsFunc(all, func(i chat.Item) bool { return i.Message.Attr["id"] == id }) {
			return 0, fmt.Errorf("the archive has %q, and the bot did not handle it", words)
		}
		back := 0
		for _, p := range from {
			back += p.count(id)
		}
		lost++
		h.note("not in the archive of the bot: it came live %d times, and came back to the sender %d times", bot.count(id), back)
	}
	return lost, nil
}

// twins lets several devices of the owner write at the same moment. The id of ejabberd is
// its clock in microseconds, so two messages can have the same one.
func twins(ctx context.Context, h *home) error {
	owner, err := h.person(ctx, "fast-owner", first)
	if err != nil {
		return err
	}
	devices := []*person{owner}
	for i := range 7 {
		p, err := h.login(ctx, owner.address, fmt.Sprint("device ", i), nil)
		if err != nil {
			return err
		}
		devices = append(devices, p)
	}
	const each = 100
	for try := 1; try <= 8; try++ {
		bot, err := h.person(ctx, "fast-bot", first)
		if err != nil {
			return err
		}
		var group sync.WaitGroup
		for i, p := range devices {
			group.Go(func() {
				for j := range each {
					_ = p.Raw(text(bot.address, chat.ID(), fmt.Sprint(i, " ", j)))
				}
				_ = p.Ping(ctx)
			})
		}
		group.Wait()
		if err = bot.nothing(ctx, owner, "", func(*chat.Node) bool { return false }); err != nil {
			return err
		}
		ids, got, once := map[string]bool{}, []string{}, map[string]bool{}
		keep := collect(&got, bot.address, owner.address)
		inbox := chat.Inbox{With: owner.address}
		if err = inbox.Read(ctx, bot.Session, 50, time.Now(), func(i chat.Item) error { ids[i.ID] = true; return keep(i) }); err != nil {
			return err
		}
		for _, t := range got {
			once[t] = true
		}
		// one more is the last message of nothing.
		all := each*len(devices) + 1
		if err = expect(len(got) == all && len(once) == all, "the bot handles %d, %d different ones, of %d", len(got), len(once), all); err != nil {
			return err
		}
		if len(ids) < all {
			h.note("%d messages at the same time have %d ids in the archive, and the bot handles each one time", all, len(ids))
			return nil
		}
	}
	return errors.New("no two messages got the same id, so this shows nothing")
}

// clock: the bot learns the time of the server from a message to itself. What an owner wrote
// before has an older time, and what comes after has a newer one. First sees only this
// message, and Empty sees all of them.
func clock(domain string) steps {
	return func(ctx context.Context, h *home) error {
		owner, err := h.person(ctx, "owner", domain)
		if err != nil {
			return err
		}
		address, err := h.Account(ctx, "bot", domain)
		if err != nil {
			return err
		}
		// with prosody this also turns the archive on, for the first message.
		bot, err := h.login(ctx, address, "one", nil)
		if err != nil {
			return err
		}
		empty, err := bot.Empty(ctx)
		if err = errors.Join(err, expect(empty, "a new archive is not empty")); err != nil {
			return err
		}
		if err = owner.Send(ctx, address, "before", "before"); err != nil {
			return err
		}
		if h.whole() {
			if err = lab.Pause(ctx, time.Second); err != nil {
				return err
			}
		}
		// it is not online yet, as in the bridge.
		if bot, err = h.login(ctx, address, "one", nil); err != nil {
			return err
		}
		oldest, err := bot.First(ctx)
		if err = errors.Join(err, expect(oldest.IsZero(), "the message of the owner counts as the first of the bot")); err != nil {
			return err
		}
		empty, err = bot.Empty(ctx)
		if err = errors.Join(err, expect(!empty, "the archive with a message is empty")); err != nil {
			return err
		}
		if _, err = bot.Guard(ctx, []string{owner.address, bot.address}); err != nil {
			return err
		}
		now, err := bot.Clock(ctx)
		if err != nil {
			return err
		}
		oldest, err = bot.First(ctx)
		if err = errors.Join(err, expect(oldest.Equal(now), "the first message of the bot is from %v, and not from %v", oldest, now)); err != nil {
			return err
		}
		if h.whole() {
			if err = lab.Pause(ctx, time.Second); err != nil {
				return err
			}
		}
		if err = errors.Join(owner.Send(ctx, address, "after", "after"), bot.ready(ctx, 0)); err != nil {
			return err
		}
		all, err := bot.All(ctx, chat.Query{With: owner.address, Max: 20})
		if err != nil {
			return err
		}
		if err = expect(len(all) == 2, "the archive has %d", len(all)); err != nil {
			return err
		}
		h.note("the one before is %v older, and the one after %v newer. the clock of the server is %v behind the one of the bot",
			now.Sub(all[0].Time), all[1].Time.Sub(now), time.Since(now).Round(time.Millisecond))
		for _, n := range bot.got() {
			if n.Name.Local == "message" && n.Attr["from"] == bot.Full {
				if _, why := chat.Read(n, bot.address, []string{owner.address}); why != chat.Own {
					return fmt.Errorf("the gate says %q for the message to itself", why)
				}
			}
		}
		return expect(all[0].Time.Before(now) && all[1].Time.After(now), "the times are %v, %v and %v", all[0].Time, now, all[1].Time)
	}
}
