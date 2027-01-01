package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync/atomic"
	"time"

	"mellium.im/xmpp"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/lab"
)

const sm = "urn:xmpp:sm:3"

// resumption is the step that takes the place of the start of a session. mellium has no
// xep-0198, but lets a program add a step.
func resumption(id string, seen uint32, answer *chat.Node) *xmpp.StreamFeature {
	return &xmpp.StreamFeature{
		Name:       xml.Name{Space: sm, Local: "sm"},
		Necessary:  xmpp.Authn,
		Prohibited: xmpp.Ready,
		Parse: func(_ context.Context, d *xml.Decoder, start *xml.StartElement) (bool, any, error) {
			return true, nil, d.DecodeElement(&struct{}{}, start)
		},
		Negotiate: func(_ context.Context, s *xmpp.Session, _ any) (xmpp.SessionState, io.ReadWriter, error) {
			if _, err := fmt.Fprintf(s.Conn(), "<resume xmlns='%s' previd='%s' h='%d'/>", sm, id, seen); err != nil {
				return 0, nil, err
			}
			r := s.TokenReader()
			defer func() { _ = r.Close() }()
			t, err := r.Token()
			if err != nil {
				return 0, nil, err
			}
			start, ok := t.(xml.StartElement)
			if !ok {
				return 0, nil, errors.New("no answer to resume")
			}
			answer.Name, answer.Attr = start.Name, map[string]string{}
			for _, a := range start.Attr {
				answer.Attr[a.Name.Local] = a.Value
			}
			for open := 1; open > 0; {
				if t, err = r.Token(); err != nil {
					return 0, nil, err
				}
				switch t.(type) {
				case xml.StartElement:
					open++
				case xml.EndElement:
					open--
				}
			}
			if start.Name.Local != "resumed" {
				return 0, nil, errors.New("the server does not resume")
			}
			return xmpp.Ready, nil, nil
		},
	}
}

// managed logs in with stream management, through a proxy. count says how many stanzas
// came since.
func (h *home) managed(ctx context.Context, address string) (p *person, proxy *lab.Proxy, id string, count *atomic.Uint32, err error) {
	if proxy, err = lab.NewProxy(ctx, h.at(lab.DirectTLS)); err != nil {
		return
	}
	count = &atomic.Uint32{}
	if p, err = h.login(ctx, address, "one", func(o *chat.Options) {
		next := o.On
		o.Host = proxy.Address
		o.On = func(n *chat.Node) {
			if n.Name.Space == "jabber:client" {
				count.Add(1)
			}
			next(n)
		}
	}); err != nil {
		return
	}
	if err = p.Raw("<enable xmlns='" + sm + "' resume='true'/>"); err != nil {
		return
	}
	n, err := p.wait(ctx, "the start of stream management", func(n *chat.Node) bool { return n.Name.Space == sm && n.Name.Local == "enabled" })
	if err != nil {
		return
	}
	count.Store(0)
	h.note("the server keeps the session for %s seconds", n.Attr["max"])
	return p, proxy, n.Attr["id"], count, p.Online(0)
}

func resume(ctx context.Context, h *home) error {
	owner, err := h.person(ctx, "owner", first)
	if err != nil {
		return err
	}
	address, err := h.Account(ctx, "bot", first)
	if err != nil {
		return err
	}
	bot, proxy, id, count, err := h.managed(ctx, address)
	if err != nil {
		return err
	}
	defer proxy.Close()
	// out counts the stanzas of the bot: its presence, and the two here. no ping, because
	// the answers to the bot do not go through its counter.
	before, lost := chat.ID(), chat.ID()
	if err = owner.Send(ctx, bot.address, before, "before"); err != nil {
		return err
	}
	if _, err = bot.message(ctx, before); err != nil {
		return err
	}
	if err = bot.Raw(text(owner.address, "sent-1", "one")); err != nil {
		return err
	}
	if _, err = owner.message(ctx, "sent-1"); err != nil {
		return err
	}
	proxy.Freeze(true)
	// the line is dead, and nobody knows it.
	if err = bot.Raw(text(owner.address, "sent-2", "two")); err != nil {
		return err
	}
	if err = owner.Send(ctx, bot.address, lost, "while the line is dead"); err != nil {
		return err
	}
	if err = lab.Pause(ctx, 300*time.Millisecond); err != nil {
		return err
	}
	bot.Cut()
	proxy.Cut()
	proxy.Freeze(false)
	var answer chat.Node
	bot.options.Bind = resumption(id, count.Load(), &answer)
	if err = bot.again(ctx); err != nil {
		return err
	}
	if _, err = bot.message(ctx, lost); err != nil {
		return err
	}
	handled, err := strconv.Atoi(answer.Attr["h"])
	if err != nil {
		return err
	}
	h.note("the server has %d of the 3 stanzas of the bot, and sends again what the bot did not get", handled)
	if err = errors.Join(
		expect(handled == 2, "the server says %d", handled),
		expect(bot.count(before) == 1 && bot.count(lost) == 1, "the bot got %d and %d", bot.count(before), bot.count(lost)),
		// the third one is not there, so the bot sends it again.
		bot.Raw(text(owner.address, "sent-2", "two")),
	); err != nil {
		return err
	}
	if _, err = owner.message(ctx, "sent-2"); err != nil {
		return err
	}
	if err = expect(owner.count("sent-1") == 1 && owner.count("sent-2") == 1, "the owner got one of them more than one time"); err != nil {
		return err
	}
	// a resume with an id that is not there fails, and the program must start anew.
	bot.Cut()
	bot.options.Bind = resumption("AAAA", 0, &answer)
	err = bot.again(ctx)
	h.note("a wrong id: %s, %v", answer.Name.Local, err)
	return expect(err != nil && answer.Name.Local == "failed", "a wrong id is resumed")
}

// unconfirmed gets a message, does not confirm it, and logs in anew.
func unconfirmed(ctx context.Context, h *home) error {
	owner, err := h.person(ctx, "owner", first)
	if err != nil {
		return err
	}
	address, err := h.Account(ctx, "bot", first)
	if err != nil {
		return err
	}
	bot, proxy, _, _, err := h.managed(ctx, address)
	if err != nil {
		return err
	}
	defer proxy.Close()
	id := chat.ID()
	if err = owner.Send(ctx, bot.address, id, "hello"); err != nil {
		return err
	}
	if _, err = bot.message(ctx, id); err != nil {
		return err
	}
	proxy.Freeze(true)
	lost := chat.ID()
	if err = owner.Send(ctx, bot.address, lost, "while the line is dead"); err != nil {
		return err
	}
	bot.Cut()
	proxy.Cut()
	proxy.Freeze(false)
	if err = errors.Join(bot.back(ctx), lab.Pause(ctx, 2*time.Second)); err != nil {
		return err
	}
	all, err := bot.All(ctx, chat.Query{With: owner.address, Max: 10})
	if err != nil {
		return err
	}
	h.note("after a new login and no resume, the handled one came %d times, the lost one %d times, and the archive has %d", bot.count(id), bot.count(lost), len(all))
	return expect(len(all) == 2, "the archive has %d of 2", len(all))
}
