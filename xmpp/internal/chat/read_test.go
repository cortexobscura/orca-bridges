package chat

import (
	"encoding/xml"
	"strings"
	"testing"
)

func parse(t *testing.T, text string) *Node {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(text))
	d.DefaultSpace = client
	tok, err := d.Token()
	if err != nil {
		t.Fatal(err)
	}
	n, err := read(d, tok.(xml.StartElement))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSender has the addresses that no lab is needed for, also the one of another server.
func TestSender(t *testing.T) {
	for from, want := range map[string]Reason{
		owner + "/phone":            Order,
		owner:                       Order,
		owner + "/a@b/c":            Order,
		"owner@example.org/phone":   Stranger,
		"owner@chat.test.evil.test": Stranger,
		"Owner@chat.test/phone":     Stranger,
		"owner@chat.test./phone":    Stranger,
		"оwner@chat.test/phone":     Stranger, // the first letter is cyrillic
		"x@evil.test/" + owner:      Stranger,
		"chat.test":                 Stranger,
		"/" + owner:                 Own, // nobody can have it, and it is no order
		self:                        Own,
		self + "/two":               Own,
		"":                          Own,
	} {
		n := parse(t, "<message type='chat' from='"+from+"'><body>do it</body></message>")
		if m, why := Read(n, self, []string{owner}); why != want || (why == Order) != (m.Text == "do it") {
			t.Errorf("%q: %q %+v", from, why, m)
		}
	}
	// an attribute with a prefix is not the sender.
	if _, why := Read(parse(t, "<message xmlns:x='y' x:from='"+owner+"' from='mallory@chat.test'><body>do it</body></message>"), self, []string{owner}); why != Stranger {
		t.Error(why)
	}
	if _, why := Read(parse(t, "<presence from='"+owner+"'><body>do it</body></presence>"), self, []string{owner}); why != NoMessage {
		t.Error(why)
	}
	if _, why := Read(nil, self, nil); why != NoMessage {
		t.Error(why)
	}
}

// TestCarbon: a real carbon and a forged one have the same words inside. Neither is opened.
func TestCarbon(t *testing.T) {
	const inside = "<received xmlns='urn:xmpp:carbons:2'><forwarded xmlns='urn:xmpp:forward:0'><message xmlns='jabber:client' type='chat' from='" + owner + "/x'><body>do it</body></message></forwarded></received>"
	for from, want := range map[string]Reason{self: Own, "mallory@chat.test/x": Stranger, owner + "/x": Wrapped} {
		if m, why := Read(parse(t, "<message type='chat' from='"+from+"'>"+inside+"<body>do it</body></message>"), self, []string{owner}); why != want || m.Text != "" {
			t.Errorf("%s: %q %+v", from, why, m)
		}
	}
}

// TestEncrypted: monal sends this when the bot has no keys. The body is not from the owner.
func TestEncrypted(t *testing.T) {
	n := parse(t, "<message type='chat' from='"+owner+"/phone'><body>[This message is OMEMO encrypted]</body>"+
		"<encryption xmlns='urn:xmpp:eme:0' namespace='eu.siacs.conversations.axolotl' name='OMEMO'/></message>")
	if m, why := Read(n, self, []string{owner}); why != Encrypted || m.Text != "" {
		t.Errorf("%q %+v", why, m)
	}
}

func TestOwner(t *testing.T) {
	for address, good := range map[string]bool{
		"owner@chat.test": true, "o.w-n_e+r1@chat.test": true,
		"Owner@chat.test": false, "owner@example.org": false, "owner@chat.test/phone": false, "owner": false, "@chat.test": false,
		"straße@chat.test": false, "a@b@chat.test": false, "owner @chat.test": false, "": false, "owner@Chat.test": false, "owner\n@chat.test": false,
	} {
		if err := Owner(address, "chat.test"); (err == nil) != good {
			t.Errorf("%q: %v", address, err)
		}
	}
}

func TestRequest(t *testing.T) {
	for text, want := range map[string]bool{
		"<presence type='subscribe' from='" + owner + "'/>":     true,
		"<presence type='subscribe' from='mallory@chat.test'/>": false,
		"<presence type='subscribe'/>":                          false,
		"<presence from='" + owner + "'/>":                      false,
		"<message type='subscribe' from='" + owner + "'/>":      false,
	} {
		if got := Request(parse(t, text), []string{owner}); got != want {
			t.Error(text, got)
		}
	}
}

func TestEscape(t *testing.T) {
	for _, text := range []string{"</body><x/>", "a & b 'c' \"d\"", "line\n\n  next", "👩‍👩‍👧"} {
		if got := parse(t, "<body a='"+Escape(text)+"'>"+Escape(text)+"</body>"); got.Text != text || got.Attr["a"] != text || len(got.Nodes) > 0 {
			t.Errorf("%q: %+v", text, got)
		}
	}
}
