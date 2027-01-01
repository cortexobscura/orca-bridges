package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Clock asks for the time of the server. There is no question for it that each server
// answers, so the bot sends an empty message to itself and looks at its time in the
// archive. This also shows that the archive keeps messages.
func (s *Session) Clock(ctx context.Context) (time.Time, error) {
	id := ID()
	if err := s.Raw("<message type='chat' to='" + Escape(s.Self) + "' id='" + id + "'><store xmlns='urn:xmpp:hints'/></message>"); err != nil {
		return time.Time{}, err
	}
	if err := s.Ping(ctx); err != nil {
		return time.Time{}, err
	}
	items, _, err := s.Page(ctx, Query{With: s.Self, Max: 10, Last: true})
	if err != nil {
		return time.Time{}, err
	}
	mine := func(i Item) bool { return i.Message.Attr["id"] == id && !i.Time.IsZero() }
	n := slices.IndexFunc(items, mine)
	if n < 0 {
		// After the clock of the server went back, it stands before older ones.
		if items, err = s.All(ctx, Query{With: s.Self, Max: 50}); err != nil {
			return time.Time{}, err
		}
		n = slices.IndexFunc(items, mine)
	}
	if n >= 0 {
		return items[n].Time, nil
	}
	return time.Time{}, errors.New("the archive does not have a message that the bot sent to itself")
}

const (
	privacy  = "jabber:iq:privacy"
	listName = "kali-xmpp"
)

// Guard makes the server drop all that comes from others than these addresses, with a
// privacy list. It changes only its own list. When the server or the account does not let
// it do that, warning says so, and the session is as good as before: Read is the gate. An
// error means that nobody knows.
func (s *Session) Guard(ctx context.Context, allowed []string) (warning string, err error) {
	ask := func(kind, inner string) (*Node, error) {
		return s.Ask(ctx, "", kind, "<query xmlns='"+privacy+"'>"+inner+"</query>")
	}
	// refused makes a warning of a no by the server.
	refused := func(what string, err error) (string, error) {
		if Denied(err) {
			return what + ": " + err.Error() + ". only the bridge itself keeps strangers away from the bot", nil
		}
		return "", err
	}
	n, err := ask("get", "")
	if err != nil {
		return refused("the server has no privacy lists", err)
	}
	all := n.Child(privacy, "query")
	known := false
	if all != nil {
		known = slices.ContainsFunc(all.Nodes, func(c *Node) bool { return c.Name.Local == "list" && c.Attr["name"] == listName })
	}
	same := false
	if known {
		if n, err = ask("get", "<list name='"+listName+"'/>"); err != nil {
			return refused("the privacy list cannot be read", err)
		}
		now, own := members(n.Child(privacy, "query").Child(privacy, "list"))
		if !own {
			return "the account has a privacy list with the name " + listName + " that is not from this bridge, so it stays as it is. only the bridge itself keeps strangers away from the bot", nil
		}
		same = slices.Equal(now, allowed)
	}
	if !same {
		var b strings.Builder
		for i, a := range allowed {
			fmt.Fprintf(&b, "<item type='jid' value='%s' action='allow' order='%d'/>", Escape(a), i+1)
		}
		if _, err = ask("set", fmt.Sprintf("<list name='%s'>%s<item action='deny' order='%d'/></list>", listName, b.String(), len(allowed)+1)); err != nil {
			return refused("the server does not take the privacy list", err)
		}
	}
	if _, err = ask("set", "<active name='"+listName+"'/>"); err != nil {
		return refused("the server does not use the privacy list", err)
	}
	// The default list also works while the bot is away.
	switch d := all.Child(privacy, "default"); {
	case d == nil || d.Attr["name"] == "":
		if _, err = ask("set", "<default name='"+listName+"'/>"); err != nil {
			return refused("the privacy list works only while the bot is online", err)
		}
	case d.Attr["name"] != listName:
		return "the account has a default privacy list that is not from this bridge, so it stays. the one of the bridge works only while the bot is online", nil
	}
	return "", nil
}

// members gives who a list lets through, in its order. own says if it has the form that
// Guard writes: bare addresses, and then a no for all others.
func members(list *Node) (allowed []string, own bool) {
	if list == nil || len(list.Nodes) < 2 {
		return nil, false
	}
	items := slices.Clone(list.Nodes)
	number := func(n *Node) (order int) { _, _ = fmt.Sscan(n.Attr["order"], &order); return order }
	slices.SortStableFunc(items, func(a, b *Node) int { return number(a) - number(b) })
	for i, n := range items {
		if n.Name.Local != "item" || len(n.Nodes) > 0 {
			return nil, false
		}
		if i == len(items)-1 {
			return allowed, n.Attr["action"] == "deny" && (n.Attr["type"] == "" || n.Attr["type"] == "none")
		}
		v := n.Attr["value"]
		if n.Attr["type"] != "jid" || n.Attr["action"] != "allow" || !strings.Contains(v, "@") || strings.Contains(v, "/") {
			return nil, false
		}
		allowed = append(allowed, v)
	}
	return nil, false
}
