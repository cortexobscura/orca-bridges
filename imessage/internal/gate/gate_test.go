package gate_test

import (
	"slices"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb"
	"github.com/cortexobscura/orca-bridges/imessage/internal/gate"
)

// good is a row that passes, and all that must be known for it.
func good() (chatdb.Row, gate.Known) {
	r := chatdb.Row{
		ID: 11, GUID: "guid-11", FromMe: "0", Service: "iMessage", Sender: "owner@example.org", SenderService: "iMessage",
		Receiver: "bot@example.org", Date: 101, Chats: "1", Chat: "iMessage;-;owner@example.org", Style: "45",
		Others: "owner@example.org\n", Text: "hello", Readable: true,
	}
	for i := range r.Plain {
		r.Plain[i] = "0"
	}
	return r, gate.Known{
		Pairing: gate.Pairing{Owner: "owner@example.org", Bot: "bot@example.org", Chat: r.Chat, Row: 10, Date: 100},
		Same:    gate.Settle, Age: gate.Settle, Answers: []string{"answer 1", `answer 2 "x"`},
	}
}

func TestGoodRowPasses(t *testing.T) {
	r, k := good()
	if no := gate.Check(r, k); !no.Passed() || no.Waits() {
		t.Fatal(no)
	}
	// Other forms of the same addresses, and a chat that has the owner two times.
	r.Sender, r.Receiver, r.Others = "Owner@example.org", "E:bot@example.org", "owner@example.org\nowner@example.org\n"
	if no := gate.Check(r, k); !no.Passed() {
		t.Fatal(no)
	}
}

// TestEachRule changes one thing of a good row at a time, so only one rule can
// refuse it.
func TestEachRule(t *testing.T) {
	type change = func(*chatdb.Row, *gate.Known)
	for _, c := range []struct {
		name   string
		want   gate.Reason
		change change
	}{
		{"changed a moment ago", gate.Unsettled, func(_ *chatdb.Row, k *gate.Known) { k.Same = gate.Settle - 1 }},
		{"from the bot", gate.NotReceived, func(r *chatdb.Row, _ *gate.Known) { r.FromMe = "1" }},
		{"from nobody known", gate.NotReceived, func(r *chatdb.Row, _ *gate.Known) { r.FromMe = "" }},
		{"an unknown direction", gate.NotReceived, func(r *chatdb.Row, _ *gate.Known) { r.FromMe = "2" }},
		{"sms", gate.NotIMessage, func(r *chatdb.Row, _ *gate.Known) { r.Service = "SMS" }},
		{"rcs", gate.NotIMessage, func(r *chatdb.Row, _ *gate.Known) { r.Service = "RCS" }},
		{"another service", gate.NotIMessage, func(r *chatdb.Row, _ *gate.Known) { r.Service = "iMessageLite" }},
		{"imessage in small letters", gate.NotIMessage, func(r *chatdb.Row, _ *gate.Known) { r.Service = "imessage" }},
		{"no service", gate.NotIMessage, func(r *chatdb.Row, _ *gate.Known) { r.Service = "" }},
		{"a sender of sms", gate.NotIMessage, func(r *chatdb.Row, _ *gate.Known) { r.SenderService = "SMS" }},
		{"a stranger", gate.OtherSender, func(r *chatdb.Row, _ *gate.Known) { r.Sender = "stranger@example.org" }},
		{"no sender", gate.OtherSender, func(r *chatdb.Row, _ *gate.Known) { r.Sender = "" }},
		{"a sender that looks alike", gate.OtherSender, func(r *chatdb.Row, _ *gate.Known) { r.Sender = "оwner@example.org" }},
		{"a longer sender", gate.OtherSender, func(r *chatdb.Row, _ *gate.Known) { r.Sender = "owner@example.org.example.net" }},
		{"no owner and no sender", gate.OtherSender, func(r *chatdb.Row, k *gate.Known) { r.Sender, k.Pairing.Owner = "", "" }},
		{"to another address", gate.OtherReceiver, func(r *chatdb.Row, _ *gate.Known) { r.Receiver = "other@example.org" }},
		{"to nobody", gate.OtherReceiver, func(r *chatdb.Row, _ *gate.Known) { r.Receiver = "" }},
		{"no bot and to nobody", gate.OtherReceiver, func(r *chatdb.Row, k *gate.Known) { r.Receiver, k.Pairing.Bot = "", "" }},
		{"no text", gate.NotReadable, func(r *chatdb.Row, _ *gate.Known) { r.Readable = false }},
		{"the row of the pairing", gate.Old, func(r *chatdb.Row, _ *gate.Known) { r.ID = 10 }},
		{"written before the pairing", gate.Old, func(r *chatdb.Row, _ *gate.Known) { r.Date = 100 }},
		{"no date", gate.Old, func(r *chatdb.Row, _ *gate.Known) { r.Date = 0 }},
		{"a guid that was there", gate.Seen, func(_ *chatdb.Row, k *gate.Known) { k.Seen = true }},
		{"no guid", gate.Seen, func(r *chatdb.Row, _ *gate.Known) { r.GUID = "" }},
		{"an answer of the bot", gate.OwnText, func(r *chatdb.Row, _ *gate.Known) { r.Text = "answer 1" }},
		{"an answer with other quotes", gate.OwnText, func(r *chatdb.Row, _ *gate.Known) { r.Text = "\ufffd answer 2 “x”\n" }},
		{"a text with another sign of the bot", gate.OwnText, func(_ *chatdb.Row, k *gate.Known) { k.Own = true }},
		{"in no chat yet", gate.NoChat, func(r *chatdb.Row, _ *gate.Known) { r.Chats, r.Chat = "0", "" }},
		{"in no chat for long", gate.OtherChat, func(r *chatdb.Row, k *gate.Known) { r.Chats, r.Chat, k.Age = "0", "", gate.JoinTime }},
		{"in no chat, and no paired one", gate.OtherChat, func(r *chatdb.Row, k *gate.Known) { r.Chat, k.Pairing.Chat = "", "" }},
		{"in another chat", gate.OtherChat, func(r *chatdb.Row, _ *gate.Known) { r.Chat = "iMessage;-;stranger@example.org" }},
		{"in the chat with another prefix", gate.OtherChat, func(r *chatdb.Row, _ *gate.Known) { r.Chat = "SMS;-;owner@example.org" }},
		{"in two chats", gate.OtherChat, func(r *chatdb.Row, _ *gate.Known) { r.Chats = "2" }},
		{"in a group", gate.NotAlone, func(r *chatdb.Row, _ *gate.Known) { r.Style = "43" }},
		{"with a third person", gate.NotAlone, func(r *chatdb.Row, _ *gate.Known) { r.Others += "stranger@example.org\n" }},
		{"with a person who has no address", gate.NotAlone, func(r *chatdb.Row, _ *gate.Known) { r.Others += "\n" }},
		{"with nobody", gate.NotAlone, func(r *chatdb.Row, _ *gate.Known) { r.Others = "" }},
	} {
		r, k := good()
		c.change(&r, &k)
		no := gate.Check(r, k)
		if no.Reason != c.want || no.Passed() {
			t.Errorf("%s: got %q, want %q", c.name, no, c.want)
		}
		if waits := c.want == gate.Unsettled || c.want == gate.NoChat; no.Waits() != waits {
			t.Errorf("%s: waits is %v", c.name, no.Waits())
		}
	}
}

// TestEachColumn has a reaction, an edit, a file and so on, one at a time, and a
// value that nobody knows.
func TestEachColumn(t *testing.T) {
	for i, column := range chatdb.Plain {
		for _, value := range []string{"1", "2000", "", "?", "-1"} {
			r, k := good()
			r.Plain[i] = value
			if no := gate.Check(r, k); no.Reason != gate.NotPlain || no.Column != column {
				t.Errorf("%s = %q: got %q", column, value, no)
			}
		}
	}
	for _, column := range []string{"associated_message_type", "item_type", "group_action_type", "date_edited", "date_retracted", "cache_has_attachments", "is_spam", "was_downgraded"} {
		if !slices.Contains(chatdb.Plain[:], column) {
			t.Errorf("nobody looks at %s", column)
		}
	}
}

func TestAddress(t *testing.T) {
	for raw, want := range map[string]string{
		"owner@example.org": "owner@example.org", "Owner+Bot@Example.ORG": "owner+bot@example.org",
		"E:owner@example.org": "owner@example.org", "mailto:owner@example.org": "owner@example.org",
		"+15555550100": "+15555550100", "P:+15555550100": "+15555550100", "tel:+15555550100": "+15555550100",
		"": "", "owner": "", "15555550100": "", "+1 555 555 0100": "", "+0155555501": "", "owner@example.org ": "",
		"owner@example.org\n": "", "a@b@example.org": "", "E:E:owner@example.org": "", "urn:biz:1234": "",
		"\u212Aim@example.org":         "", // the sign for Kelvin is a k in lower case
		"iMessage;-;owner@example.org": "",
	} {
		if got := gate.Address(raw); got != want {
			t.Errorf("%q: got %q, want %q", raw, got, want)
		}
	}
}

func TestSameText(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"a", "a", true}, {`"a" 'b'`, "“a” ‘b’", true}, {"a\nb", "a\r\nb", true}, {"a…", "a...", true}, {" a\n", "\u200ba", true},
		{"answer 1", "answer 11", false}, {"a b", "ab", false}, {"a", "A", false}, {"👋", "👋🏽", false},
	} {
		if gate.SameText(c.a, c.b) != c.same {
			t.Errorf("%q and %q", c.a, c.b)
		}
	}
}

func TestLimits(t *testing.T) {
	if gate.Settle < time.Second || gate.JoinTime < time.Minute {
		t.Error("too short")
	}
}
