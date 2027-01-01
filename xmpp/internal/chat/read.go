package chat

import (
	"errors"
	"regexp"
	"strings"
)

// A Mail is a message of an owner that is an order.
type Mail struct {
	From string // the address with no resource
	ID   string // the one that the app of the owner gave it
	Text string
}

// A Reason says why a message is no order. The empty one means that it is an order.
type Reason string

const (
	Order      Reason = ""
	Kind       Reason = "not a chat" // groupchat, headline, error
	Own        Reason = "own"        // the bot wrote it
	Stranger   Reason = "stranger"   // not in the list of owners
	Wrapped    Reason = "wrapped"    // a carbon, or a forwarded message
	Correction Reason = "correction" // it changes a message that was sent before
	Retraction Reason = "retraction" // it takes back a message, with words of the app in it
	Reaction   Reason = "reaction"   // an emoji on a message
	Encrypted  Reason = "encrypted"  // the bot cannot read it, and can say so
	Keys       Reason = "keys"       // omemo, with no message in it. no answer
	File       Reason = "file"       // the text is only the address of a file
	Empty      Reason = "no text"    // typing, a receipt, a marker
	NoMessage  Reason = "no message" // presence and the like
)

const (
	omemo    = "eu.siacs.conversations.axolotl"
	omemoNew = "urn:xmpp:omemo:2"
)

// Read is the gate: it says if a message is an order, and why not. from comes from the
// server, so nobody can forge it. The address must be the same, byte for byte, as the one
// of an owner that went through Owner. It opens no carbon and no forwarded message.
func Read(n *Node, self string, owners []string) (Mail, Reason) {
	if n == nil || n.Name.Space != client || n.Name.Local != "message" {
		return Mail{}, NoMessage
	}
	m := Mail{From: bare(n.Attr["from"]), ID: n.Attr["id"]}
	if m.From == "" || m.From == self {
		m.From = self
		return m, Own
	}
	known := false
	for _, o := range owners {
		known = known || o == m.From
	}
	if !known {
		return m, Stranger
	}
	if t := n.Attr["type"]; t == "groupchat" || t == "headline" || t == "error" {
		return m, Kind
	}
	body := n.Child(client, "body")
	crypt := n.Child(omemo, "encrypted")
	if crypt == nil {
		crypt = n.Child(omemoNew, "encrypted")
	}
	switch {
	case n.Has("urn:xmpp:carbons:2") || n.Has(forward) || n.Has(mam):
		return m, Wrapped
	case n.Child("urn:xmpp:message-correct:0", "replace") != nil:
		return m, Correction
	case n.Has("urn:xmpp:message-retract:1") || n.Has("urn:xmpp:message-retract:0") || n.Has("urn:xmpp:fasten:0"):
		return m, Retraction
	case n.Child("urn:xmpp:reactions:0", "reactions") != nil:
		return m, Reaction
	case n.Child("urn:xmpp:eme:0", "encryption") != nil,
		crypt != nil && (crypt.Child(crypt.Name.Space, "payload") != nil || body != nil):
		return m, Encrypted
	case crypt != nil:
		return m, Keys
	case n.Child("jabber:x:oob", "x") != nil:
		return m, File
	case body == nil || strings.TrimSpace(body.Text) == "":
		return m, Empty
	}
	m.Text = body.Text
	return m, Order
}

// bare gives an address with no resource.
func bare(address string) string {
	b, _, _ := strings.Cut(address, "/")
	return b
}

var plain = regexp.MustCompile(`^[a-z0-9._+=~-]+$`)

// Owner checks the address of an owner in the config. It must be on the server of the bot,
// and have only small letters, numbers and a few signs. All rules for the normal form of an
// address leave such a one as it is. They do not agree on others: two accounts of ejabberd
// can be one and the same for a program that follows the newer rules.
func Owner(address, domain string) error {
	name, at, ok := strings.Cut(address, "@")
	if !ok || at != domain {
		return errors.New("an owner needs an address on the server of the bot, with no resource")
	}
	if !plain.MatchString(name) {
		return errors.New("the address of an owner can have only small letters, numbers and . _ - + = ~")
	}
	return nil
}

// Request says if this is the wish of an owner to have the bot as a contact.
func Request(n *Node, owners []string) bool {
	if n == nil || n.Name.Space != client || n.Name.Local != "presence" || n.Attr["type"] != "subscribe" {
		return false
	}
	from := bare(n.Attr["from"])
	for _, o := range owners {
		if o == from {
			return true
		}
	}
	return false
}

// Accept lets an owner see the bot online, and asks for the same.
func (s *Session) Accept(owner string) error {
	to := Escape(owner)
	return s.Raw("<presence type='subscribed' to='" + to + "'/><presence type='subscribe' to='" + to + "'/>")
}
