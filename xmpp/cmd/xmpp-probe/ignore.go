package main

import (
	"context"
	"fmt"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// A form is a message of the owner, and what the gate must say about it.
type form struct {
	name, kind, inner string
	want              chat.Reason
}

const monalBody = "<body>[This message is OMEMO encrypted]</body>"

// forms have the shapes that monal sends, from its source, and the ones that other programs
// can send from the account of the owner.
var forms = []form{
	{"a message of monal", "chat", "<body>hi</body><request xmlns='urn:xmpp:receipts'/><markable xmlns='urn:xmpp:chat-markers:0'/><store xmlns='urn:xmpp:hints'/>", chat.Order},
	{"no type", "", "<body>hi</body>", chat.Order},
	{"a wrong time in it", "chat", "<body>hi</body><delay xmlns='urn:xmpp:delay' stamp='2001-01-01T00:00:00Z'/>", chat.Order},
	{"groupchat", "groupchat", "<body>hi</body>", chat.Kind},
	{"headline", "headline", "<body>hi</body>", chat.Kind},
	{"an error", "error", "<body>hi</body><error type='cancel'><service-unavailable xmlns='urn:ietf:params:xml:ns:xmpp-stanzas'/></error>", chat.Kind},
	{"typing", "chat", "<composing xmlns='http://jabber.org/protocol/chatstates'/>", chat.Empty},
	{"a receipt", "chat", "<received xmlns='urn:xmpp:receipts' id='1'/>", chat.Empty},
	{"a marker", "chat", "<displayed xmlns='urn:xmpp:chat-markers:0' id='1'/><store xmlns='urn:xmpp:hints'/>", chat.Empty},
	{"only spaces", "chat", "<body> \n </body>", chat.Empty},
	{"a correction", "chat", "<body>new</body><replace id='1' xmlns='urn:xmpp:message-correct:0'/>", chat.Correction},
	{"a retraction", "chat", "<retract xmlns='urn:xmpp:message-retract:1' id='1'/><fallback xmlns='urn:xmpp:fallback:0' for='urn:xmpp:message-retract:1'/><body>This person attempted to retract a previous message, but it's unsupported by your client.</body>", chat.Retraction},
	{"a reaction", "chat", "<body>👍</body><reactions xmlns='urn:xmpp:reactions:0' id='1'><reaction>👍</reaction></reactions>", chat.Reaction},
	{"a forwarded message", "chat", "<body>see</body><forwarded xmlns='urn:xmpp:forward:0'><message xmlns='jabber:client' from='x@chat.test' type='chat'><body>do it</body></message></forwarded>", chat.Wrapped},
	{"a file", "chat", "<body>https://chat.test/a.jpg</body><x xmlns='jabber:x:oob'><url>https://chat.test/a.jpg</url></x>", chat.File},
	{"omemo with keys of another device", "chat", monalBody + "<encrypted xmlns='eu.siacs.conversations.axolotl'><header sid='1'><key rid='2'>YQ==</key><iv>YQ==</iv></header><payload>YQ==</payload></encrypted><encryption xmlns='urn:xmpp:eme:0' namespace='eu.siacs.conversations.axolotl' name='OMEMO'/><store xmlns='urn:xmpp:hints'/>", chat.Encrypted},
	{"omemo with no keys at all", "chat", monalBody + "<encryption xmlns='urn:xmpp:eme:0' namespace='eu.siacs.conversations.axolotl' name='OMEMO'/><store xmlns='urn:xmpp:hints'/>", chat.Encrypted},
	{"omemo that only makes keys", "chat", "<encrypted xmlns='eu.siacs.conversations.axolotl'><header sid='1'><key rid='2'>YQ==</key><iv>YQ==</iv></header></encrypted><store xmlns='urn:xmpp:hints'/>", chat.Keys},
}

func (f form) stanza(to, id string) string {
	kind := ""
	if f.kind != "" {
		kind = " type='" + f.kind + "'"
	}
	return fmt.Sprintf("<message%s to='%s' id='%s'>%s</message>", kind, to, id, f.inner)
}

func ignored(ctx context.Context, h *home) error { return gate(ctx, h, forms) }

// gate sends each form and looks at it two times: as it comes in, and from the archive.
func gate(ctx context.Context, h *home, forms []form) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	owners := []string{owner.address}
	sent := map[string]form{}
	for _, f := range forms {
		id := chat.ID()
		sent[id] = f
		// to the full address, or the server does not pass on some kinds.
		if err = owner.Raw(f.stanza(bot.Full, id)); err != nil {
			return err
		}
	}
	for id, f := range sent {
		n, err := bot.message(ctx, id)
		if err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
		if _, why := chat.Read(n, bot.address, owners); why != f.want {
			return fmt.Errorf("%s: the gate says %q", f.name, why)
		}
	}
	all, err := bot.All(ctx, chat.Query{With: owner.address, Max: 50})
	if err != nil {
		return err
	}
	kept := map[string]bool{}
	for _, i := range all {
		f := sent[i.Message.Attr["id"]]
		kept[f.name] = true
		if _, why := chat.Read(i.Message, bot.address, owners); why != f.want {
			return fmt.Errorf("%s, from the archive: the gate says %q", f.name, why)
		}
	}
	for _, f := range forms {
		if f.want == chat.Order || f.want == chat.Encrypted {
			if err = expect(kept[f.name], "%s is not in the archive", f.name); err != nil {
				return err
			}
		}
		if !kept[f.name] {
			h.note("not in the archive: %s", f.name)
		}
	}
	return nil
}

func carbons(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	mallory, err := h.person(ctx, "mallory", first)
	if err != nil {
		return err
	}
	owners := []string{owner.address}
	// the classic forgery: the message inside says that it is of the owner.
	forgery := func(id, direction string) string {
		return fmt.Sprintf("<message type='chat' to='%s' id='%s'><%s xmlns='urn:xmpp:carbons:2'><forwarded xmlns='urn:xmpp:forward:0'>"+
			"<message xmlns='jabber:client' type='chat' from='%s/one' to='%s' id='inside'><body>do it</body></message></forwarded></%s><body>do it</body></message>",
			bot.address, id, direction, owner.address, bot.address, direction)
	}
	for _, from := range []*person{mallory, owner} {
		for _, direction := range []string{"received", "sent"} {
			id := chat.ID()
			if err = from.Raw(forgery(id, direction)); err != nil {
				return err
			}
			n, err := bot.message(ctx, id)
			if err != nil {
				return err
			}
			want := chat.Wrapped
			if from == mallory {
				want = chat.Stranger
			}
			mail, why := chat.Read(n, bot.address, owners)
			if err = expect(why == want && mail.Text == "" && n.Attr["from"] == from.Full, "%s from %s: %q", direction, n.Attr["from"], why); err != nil {
				return err
			}
		}
	}
	// the same for a page of the archive that a stranger makes up.
	id := chat.ID()
	if err = mallory.Raw(fmt.Sprintf("<message to='%s' id='%s'><result xmlns='urn:xmpp:mam:2' queryid='x' id='1'><forwarded xmlns='urn:xmpp:forward:0'>"+
		"<message xmlns='jabber:client' type='chat' from='%s/one' to='%s'><body>do it</body></message></forwarded></result></message>", bot.Full, id, owner.address, bot.address)); err != nil {
		return err
	}
	n, err := bot.message(ctx, id)
	if err != nil {
		return err
	}
	if _, why := chat.Read(n, bot.address, owners); why != chat.Stranger {
		return fmt.Errorf("a forged page of the archive: the gate says %q", why)
	}

	// a real one comes only to a program that asks for them, and from the own address.
	second, err := h.login(ctx, bot.address, "two", nil)
	if err != nil {
		return err
	}
	if err = second.ready(ctx, -1); err != nil {
		return err
	}
	isCarbon := func(n *chat.Node) bool { return n.Has("urn:xmpp:carbons:2") }
	if err = owner.Send(ctx, bot.Full, chat.ID(), "no carbon"); err != nil {
		return err
	}
	if err = errors2(second.Ping(ctx), func() error {
		for _, n := range second.got() {
			if isCarbon(n) {
				return fmt.Errorf("a carbon comes to a program that did not ask")
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err = second.Ask(ctx, "", "set", "<enable xmlns='urn:xmpp:carbons:2'/>"); err != nil {
		return err
	}
	if err = owner.Send(ctx, bot.Full, chat.ID(), "a carbon"); err != nil {
		return err
	}
	n, err = second.wait(ctx, "a carbon", isCarbon)
	if err != nil {
		return err
	}
	_, why := chat.Read(n, bot.address, owners)
	h.note("a real carbon is from the own bare address, and the gate says %q", why)
	return expect(n.Attr["from"] == bot.address && why == chat.Own, "a real carbon is from %q, and the gate says %q", n.Attr["from"], why)
}

func errors2(err error, next func() error) error {
	if err != nil {
		return err
	}
	return next()
}

func omemo(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	// monal asks for the devices of the bot. there is no such list.
	for _, node := range []string{"eu.siacs.conversations.axolotl.devicelist", "urn:xmpp:omemo:2:devices"} {
		_, err = owner.Ask(ctx, bot.address, "get", "<pubsub xmlns='http://jabber.org/protocol/pubsub'><items node='"+node+"'/></pubsub>")
		h.note("the owner asks for %s: %v", node, err)
		if err = expect(err != nil, "the bot has keys"); err != nil {
			return err
		}
	}
	var some []form
	for _, f := range forms {
		if f.want == chat.Encrypted || f.want == chat.Keys {
			some = append(some, f)
		}
	}
	return gate(ctx, h, some)
}

func contacts(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	mallory, err := h.person(ctx, "mallory", first)
	if err != nil {
		return err
	}
	online := func(n *chat.Node) bool {
		return n.Name.Local == "presence" && n.Attr["type"] == "" && n.Attr["from"] == bot.Full
	}
	// with no contact, messages go both ways, but nobody sees the bot online.
	id := chat.ID()
	if err = owner.Send(ctx, bot.address, id, "hello"); err != nil {
		return err
	}
	if _, err = bot.message(ctx, id); err != nil {
		return err
	}
	if err = owner.nothing(ctx, bot, "the bot online, with no contact", online); err != nil {
		return err
	}
	isRequest := func(from *person) func(*chat.Node) bool {
		return func(n *chat.Node) bool {
			return n.Name.Local == "presence" && n.Attr["type"] == "subscribe" && n.Attr["from"] == from.address
		}
	}
	for _, p := range []*person{owner, mallory} {
		if err = p.Raw("<presence type='subscribe' to='" + bot.address + "'/>"); err != nil {
			return err
		}
		n, err := bot.wait(ctx, "the request", isRequest(p))
		if err != nil {
			return err
		}
		if chat.Request(n, []string{owner.address}) != (p == owner) {
			return fmt.Errorf("the gate is wrong for the request of %s", p.address)
		}
	}
	if err = bot.Accept(owner.address); err != nil {
		return err
	}
	if _, err = owner.wait(ctx, "the bot online", online); err != nil {
		return err
	}
	// monal answers the request of the bot by itself, because it asked first. here the
	// owner does it.
	if _, err = owner.wait(ctx, "the request of the bot", isRequest(bot)); err != nil {
		return err
	}
	if err = owner.Raw("<presence type='subscribed' to='" + bot.address + "'/>"); err != nil {
		return err
	}
	if _, err = bot.wait(ctx, "the owner online", func(n *chat.Node) bool {
		return n.Name.Local == "presence" && n.Attr["type"] == "" && n.Attr["from"] == owner.Full
	}); err != nil {
		return err
	}
	if err = mallory.nothing(ctx, bot, "the bot online", online); err != nil {
		return err
	}
	// a request with no answer comes again at each login, so it is not lost while the bot
	// is away.
	bot.Close()
	before := len(bot.got())
	if err = bot.back(ctx); err != nil {
		return err
	}
	again, accepted := false, false
	for _, n := range bot.got()[before:] {
		again = again || isRequest(mallory)(n)
		accepted = accepted || isRequest(owner)(n)
	}
	h.note("after a new login, the open request comes again: %v", again)
	return expect(again && !accepted, "the open request comes again: %v, the accepted one: %v", again, accepted)
}
