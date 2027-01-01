package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"mellium.im/xmpp"
	"mellium.im/xmpp/jid"
	"mellium.im/xmpp/mux"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/lab"
)

func forged(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	address, err := h.Account(ctx, "mallory", first)
	if err != nil {
		return err
	}
	for _, from := range []string{owner.address, owner.address + "/one", bot.address, first, address + "/other", address, address + "/one", ""} {
		mallory, err := h.login(ctx, address, "one", nil)
		if err != nil {
			return err
		}
		id := chat.ID()
		at := ""
		if from != "" {
			at = " from='" + from + "'"
		}
		if err = mallory.Raw(fmt.Sprintf("<message type='chat'%s to='%s' id='%s'><body>do it</body></message>", at, bot.address, id)); err != nil {
			return err
		}
		// prosody writes the real address over each other one, and keeps the connection.
		own := h.prosody() || from == "" || from == address || from == address+"/one"
		if !own {
			select {
			case <-mallory.Done():
				h.note("from %s: %v", strings.NewReplacer(owner.address, "the owner", bot.address, "the bot", address, "mallory").Replace(from), mallory.Err())
			case <-time.After(5 * time.Second):
				return fmt.Errorf("the server keeps a connection that sends as %s", from)
			}
			if err = errors.Join(
				expect(strings.Contains(mallory.Err().Error(), "invalid-from"), "another end: %w", mallory.Err()),
				bot.nothing(ctx, owner, "a forged message", func(n *chat.Node) bool { return n.Attr["id"] == id }),
			); err != nil {
				return err
			}
			continue
		}
		n, err := bot.message(ctx, id)
		if err != nil {
			return err
		}
		_, why := chat.Read(n, bot.address, []string{owner.address})
		if err = expect(n.Attr["from"] == address+"/one" && why == chat.Stranger, "mallory arrives as %q, and the gate says %q", n.Attr["from"], why); err != nil {
			return err
		}
		mallory.Cut()
	}
	return nil
}

func senders(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	phone, err := h.login(ctx, owner.address, "ein Telefon ☎", nil)
	if err != nil {
		return err
	}
	mallory, err := h.person(ctx, "mallory", first)
	if err != nil {
		return err
	}
	// the same name, on another domain of the same server.
	name, _, _ := strings.Cut(owner.address, "@")
	if err = h.Register(ctx, name, sql); err != nil {
		return err
	}
	twin, err := h.login(ctx, name+"@"+sql, "one", nil)
	if err != nil {
		return err
	}
	for _, one := range []struct {
		from *person
		want chat.Reason
	}{{owner, chat.Order}, {phone, chat.Order}, {mallory, chat.Stranger}, {twin, chat.Stranger}} {
		id := chat.ID()
		if err = one.from.Send(ctx, bot.address, id, "hello"); err != nil {
			return err
		}
		n, err := bot.message(ctx, id)
		if err != nil {
			return err
		}
		mail, why := chat.Read(n, bot.address, []string{owner.address})
		if err = expect(why == one.want && mail.From == one.from.address && n.Attr["from"] == one.from.Full, "%s: %q, from %q", one.from.Full, why, n.Attr["from"]); err != nil {
			return err
		}
	}
	return nil
}

// letters registers names that look like others, or that the two rules for addresses read
// in different ways.
func letters(ctx context.Context, h *home) error {
	bot, err := h.person(ctx, "bot", first)
	if err != nil {
		return err
	}
	tail := "-" + chat.ID()[:8]
	owner := "owner" + tail + "@" + first
	if err = h.Register(ctx, "owner"+tail, first); err != nil {
		return err
	}
	for _, one := range []struct {
		name, arrives string // the name that the server uses, or nothing when it takes none
	}{
		{"OWNER", ""},         // the same account
		{"ｏwner", ""},         // wide letters: the same account
		{"оwner", "оwner"},    // the first letter is cyrillic
		{"owner\u200b", ""},   // a sign with no width: the same account
		{"straße", "strasse"}, // the older rule makes ss of it
		{"♥", "♥"},            // the newer rule refuses it
	} {
		err := h.Register(ctx, one.name+tail, first)
		if one.arrives == "" {
			if err = expect(err != nil && strings.Contains(err.Error(), "409"), "%+q is a new account: %v", one.name, err); err != nil {
				return err
			}
			h.note("%+q is the account of the owner, so nobody else can have it", one.name)
			continue
		}
		if err != nil {
			return err
		}
		address := one.arrives + tail + "@" + first
		id := chat.ID()
		if err = h.sendAs(ctx, address, bot.address, id); err != nil {
			return err
		}
		n, err := bot.message(ctx, id)
		if err != nil {
			return err
		}
		from, _, _ := strings.Cut(n.Attr["from"], "/")
		_, why := chat.Read(n, bot.address, []string{owner})
		library := "refuses it"
		if j, err := jid.Parse(from); err == nil {
			library = fmt.Sprintf("makes %+q of it", j.Localpart())
		}
		h.note("%+q arrives as %+q. mellium %s", one.name+tail, from, library)
		if err = expect(from == address && why == chat.Stranger, "%+q arrives as %+q, and the gate says %q", one.name, from, why); err != nil {
			return err
		}
		if err = expect(chat.Owner(one.name+tail+"@"+first, first) != nil, "%+q is allowed as an owner", one.name); err != nil {
			return err
		}
	}
	// mellium keeps the ß that the server changes, so the address in a config would never be
	// the one that arrives.
	j, err := jid.Parse("straße@" + first)
	return errors.Join(err, expect(j.Localpart() == "straße", "mellium makes %q of straße", j.Localpart()), expect(chat.Owner(owner, first) == nil, "the plain address is no owner"))
}

// sendAs sends with the api of the server, because the client refuses some addresses.
func (h *home) sendAs(ctx context.Context, from, to, id string) error {
	_, err := h.Call(ctx, "send_stanza", map[string]any{"from": from, "to": to, "stanza": text(to, id, "hello")})
	return err
}

// hostile sends what can end the session of a careless client.
func hostile(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	// an address that mellium cannot read, in a question to the bot.
	name := "♥-" + chat.ID()[:8]
	if err = h.Register(ctx, name, first); err != nil {
		return err
	}
	ask := func(to string) error {
		_, err := h.Call(ctx, "send_stanza", map[string]any{"from": name + "@" + first + "/x", "to": to,
			"stanza": "<iq type='get' id='1' to='" + to + "'><query xmlns='jabber:iq:version'/></iq>"})
		return err
	}
	// first the loop of mellium itself, which is why the bridge has its own.
	address, err := h.Account(ctx, "bot", first)
	if err != nil {
		return err
	}
	ended := make(chan error, 1)
	in, err := h.library(ctx, address)
	if err != nil {
		return err
	}
	go func() { ended <- in.Serve(mux.New("jabber:client")) }()
	if err = ask(address + "/one"); err != nil {
		return err
	}
	select {
	case err = <-ended:
		h.note("the loop of mellium ends after one question of a stranger: %v", err)
	case <-time.After(5 * time.Second):
		return errors.New("the loop of mellium goes on, so the docs are wrong")
	}
	if err = ask(bot.Full); err != nil {
		return err
	}
	mallory, err := h.person(ctx, "mallory", first)
	if err != nil {
		return err
	}
	// xml that the server takes and go does not. ends is what ends the session of the bot.
	var refused, ends []string
	for _, inner := range []string{
		"<q:a xmlns:q='x'/><body xmlns='y'>z</body>", "<a:b:c/>", "<:a/>", "<a:/>", "<q:a/>", "<a q:b='1'/>", "<a xmlns:q='x' xmlns:r='x' q:b='1' r:b='2'/>",
		"<body>&#xFFFF;</body>", "<body>\uffff</body>", "<body>&#1;</body>", "<body>\x7f\u0085</body>", "<body>&nbsp;</body>", "<body>]]></body>", "<body><![CDATA[</body>]]></body>",
		"<!-- a -->", "<?a b?>", "<\u00b7a/>", "<a\u00b7/>", "<\U00010000/>", "<\u2c00/>", "<a b='<'/>", "<a b='1' b='2'/>", "<body>\xff</body>", "<xml:a/>", "<xmlns:a/>", "<a xmlns:xml='x'/>",
	} {
		one, err := h.login(ctx, mallory.address, "x", nil)
		if err != nil {
			return err
		}
		id := chat.ID()
		if err = one.Raw("<message type='chat' to='" + bot.Full + "' id='" + id + "'>" + inner + "</message>"); err != nil {
			return err
		}
		name := fmt.Sprintf("%+q", inner)
		if err = one.Ping(ctx); err != nil {
			refused = append(refused, name)
			continue
		}
		for bot.count(id) == 0 && bot.Err() == nil {
			if err = lab.Pause(ctx, 10*time.Millisecond); err != nil {
				return err
			}
		}
		if bot.Err() != nil {
			ends = append(ends, name)
			if err = bot.back(ctx); err != nil {
				return err
			}
		}
		one.Cut()
	}
	h.note("the server itself ends the connection of who sends %s", strings.Join(refused, " "))
	h.note("the server passes on, and go cannot read: %s", strings.Join(ends, " "))
	// nothing in the program helps against these. see the privacy list, and the archive of
	// the owner does not have them. 26.04 itself ends the connection of who sends them.
	want := 2
	if h.prosody() || strings.Contains(h.version, "ejabberd 26.4.") {
		want = 0
	}
	if err = expect(len(refused) > 0 && len(ends) == want, "the two sides read other things than the docs say: %q", ends); err != nil {
		return err
	}
	if err = bot.nothing(ctx, owner, "", func(*chat.Node) bool { return false }); err != nil {
		return err
	}
	_, err = bot.All(ctx, chat.Query{With: owner.address, Max: 10})
	return err
}

// library logs in with mellium alone.
func (h *home) library(ctx context.Context, address string) (*xmpp.Session, error) {
	return chat.Library(ctx, h.Options(address, "one", nil))
}

func privacy(ctx context.Context, h *home) error {
	bot, owner, err := h.people(ctx, first)
	if err != nil {
		return err
	}
	mallory, err := h.person(ctx, "mallory", first)
	if err != nil {
		return err
	}
	warning, err := bot.Guard(ctx, []string{owner.address, bot.address})
	if err = errors.Join(err, expect(warning == "", "%s", warning)); err != nil {
		return err
	}
	// a new session has the list from its start.
	bot.Close()
	if err = bot.back(ctx); err != nil {
		return err
	}
	for _, s := range []string{
		text(bot.address, "bad", "hello"),
		text(bot.Full, "bad", "hello"),
		"<presence type='subscribe' to='" + bot.address + "' id='bad'/>",
		"<iq type='get' id='bad' to='" + bot.Full + "'><query xmlns='jabber:iq:version'/></iq>",
	} {
		if err = mallory.Raw(s); err != nil {
			return err
		}
	}
	if err = mallory.Ping(ctx); err != nil {
		return err
	}
	// this one ends a session, see hostile. The server sends it back with its error, so it
	// ends the one of the stranger, and must not end the one of the bot.
	other, err := h.person(ctx, "mallory", first)
	if err != nil {
		return err
	}
	if err = other.Raw("<message type='chat' to='" + bot.Full + "' id='bad'><\U00010000/></message>"); err != nil {
		return err
	}
	select {
	case <-other.Done():
	case <-time.After(5 * time.Second):
		return errors.New("the message that ends a session does not come back to the stranger")
	}
	if err = bot.Err(); err != nil {
		return fmt.Errorf("a stranger ended the session of the bot: %w", err)
	}
	if err = bot.nothing(ctx, owner, "something of a stranger", func(n *chat.Node) bool { return n.Attr["id"] == "bad" }); err != nil {
		return err
	}
	// also nothing in the archive, and the owner gets his answer.
	all, err := bot.All(ctx, chat.Query{With: mallory.address, Max: 10})
	if err != nil {
		return err
	}
	id := chat.ID()
	if err = errors.Join(expect(len(all) == 0, "the archive has %d of a stranger", len(all)), bot.Send(ctx, owner.address, id, "yes"), bot.Archive(ctx)); err != nil {
		return err
	}
	if _, err = owner.message(ctx, id); err != nil {
		return err
	}
	back, err := mallory.message(ctx, "bad")
	if err == nil {
		h.note("the stranger gets an error: %s", back.Attr["type"])
	}
	return nil
}

// guard has the cases in which the bot must leave a list alone, or cannot have one.
func guard(ctx context.Context, h *home) error {
	const list = "<query xmlns='jabber:iq:privacy'>"
	for _, one := range []struct{ name, domain, before, warning string }{
		{"a list of somebody else with the same name", sql, "<list name='kali-xmpp'><item action='allow' order='1'/></list>", "not from this bridge"},
		{"another default list", sql, "<list name='mine'><item action='allow' order='1'/></list>", "works only while the bot is online"},
		{"a server without them", open, "", "no privacy lists"},
	} {
		bot, err := h.person(ctx, "bot", one.domain)
		if err != nil {
			return err
		}
		read := func() (string, error) {
			var all []string
			for _, q := range []string{"", "<list name='mine'/>", "<list name='kali-xmpp'/>"} {
				n, err := bot.Ask(ctx, "", "get", list+q+"</query>")
				if e := (*chat.Error)(nil); err != nil && !errors.As(err, &e) {
					return "", err
				}
				if q == "" && one.domain == sql { // what is active in this session may change
					n = n.Child("jabber:iq:privacy", "query").Child("jabber:iq:privacy", "default")
				}
				if q == "" || strings.Contains(one.before, strings.Trim(q, "</>")) {
					all = append(all, show(n))
				}
			}
			return strings.Join(all, "\n"), nil
		}
		if one.before != "" {
			if _, err = bot.Ask(ctx, "", "set", list+one.before+"</query>"); err != nil {
				return err
			}
		}
		if strings.Contains(one.before, "mine") {
			if _, err = bot.Ask(ctx, "", "set", list+"<default name='mine'/></query>"); err != nil {
				return err
			}
		}
		before, err := read()
		if err != nil {
			return err
		}
		warning, err := bot.Guard(ctx, []string{"owner@" + one.domain, bot.address})
		if err != nil {
			return err
		}
		after, err := read()
		h.note("%s: %s", one.name, warning)
		if err = errors.Join(err, expect(strings.Contains(warning, one.warning), "the warning is %q", warning), expect(before == after, "%s: before\n%s\nafter\n%s", one.name, before, after)); err != nil {
			return err
		}
	}
	// the own list follows the owners, also when it is the default one.
	bot, err := h.person(ctx, "bot", sql)
	if err != nil {
		return err
	}
	owner, err := h.person(ctx, "owner", sql)
	if err != nil {
		return err
	}
	for _, allowed := range [][]string{{"nobody@sql.test", bot.address}, {owner.address, bot.address}, {owner.address, bot.address}} {
		if warning, err := bot.Guard(ctx, allowed); err != nil || warning != "" {
			return fmt.Errorf("a list of the bot itself: %q, %w", warning, err)
		}
	}
	id := chat.ID()
	if err = owner.Send(ctx, bot.address, id, "hi"); err != nil {
		return err
	}
	_, err = bot.message(ctx, id)
	return err
}

func show(n *chat.Node) string {
	if n == nil {
		return "nothing"
	}
	var b strings.Builder
	fmt.Fprint(&b, n.Name.Local, n.Attr["name"], n.Attr["type"], n.Attr["value"], n.Attr["action"], n.Attr["order"])
	for _, c := range n.Nodes {
		b.WriteString("(" + show(c) + ")")
	}
	return b.String()
}
