// Package gate decides which message is an order of the paired owner. It reads
// nothing and changes nothing.
package gate

import (
	"strings"
	"time"
	"unicode"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb"
)

const (
	// Settle is how long a row must stay the same. A row that the bot sent can
	// first look like one that it got.
	Settle = 3 * time.Second
	// JoinTime is how long a row can be in no chat. Messages writes the row and
	// its place in a chat one after the other.
	JoinTime = time.Hour
	// oneToOne is the style of a chat with one other person. A group has 43.
	oneToOne = "45"
)

// Pairing is the one person that the bot listens to. The addresses are what
// Messages says. They are no keys, and prove less.
type Pairing struct {
	Owner string `json:"owner"`
	Bot   string `json:"bot"`
	Chat  string `json:"chat"`
	// Row and Date are the end of the pairing. All up to there is not for the bot.
	Row  int64 `json:"row"`
	Date int64 `json:"date"`
}

// Known is what the program knows about a row, apart from the row itself.
type Known struct {
	Pairing Pairing
	// Same is how long the row did not change, and Age since when it is there.
	Same, Age time.Duration
	// Seen is true when another row had the same guid.
	Seen bool
	// Answers are the recent texts of the bot. Own is true when the program knows
	// by another sign that the bot wrote the text: Messages can change a text in
	// more ways than a comparison forgives.
	Answers []string
	Own     bool
}

// Reason says why a row did not pass. It has no address and no text of a
// message, so it can go to a log.
type Reason string

// The reasons. The first two are no decision: the row must be looked at again.
const (
	Unsettled     Reason = "it can still change"
	NoChat        Reason = "it is in no chat yet"
	NotReceived   Reason = "this account sent it"
	NotIMessage   Reason = "its service is not iMessage"
	OtherSender   Reason = "it is not from the paired address"
	OtherReceiver Reason = "it was not sent to the address of the bot"
	OtherChat     Reason = "it is not in the paired chat"
	NotAlone      Reason = "its chat is not one with exactly one other person"
	NotPlain      Reason = "it is not a normal new text"
	NotReadable   Reason = "its text cannot be read"
	Old           Reason = "it is not newer than the pairing"
	Seen          Reason = "its guid was there before"
	OwnText       Reason = "its text is an answer of the bot"
)

// Refusal is why a row did not pass. The zero value means that it did.
type Refusal struct {
	Reason Reason
	// Column is the one that is not normal, for NotPlain.
	Column string
}

// Passed reports whether the row is an order of the owner.
func (r Refusal) Passed() bool { return r.Reason == "" }

// Waits reports whether the row must be looked at again.
func (r Refusal) Waits() bool { return r.Reason == Unsettled || r.Reason == NoChat }

func (r Refusal) String() string {
	if r.Column != "" {
		return string(r.Reason) + ": " + r.Column
	}
	return string(r.Reason)
}

// Check is the one way in. All rules must hold.
func Check(row chatdb.Row, k Known) Refusal {
	p := k.Pairing
	no := func(r Reason) Refusal { return Refusal{Reason: r} }
	switch {
	case k.Same < Settle:
		return no(Unsettled)
	case row.FromMe != "0":
		return no(NotReceived)
	case row.Service != "iMessage" || row.SenderService != "iMessage":
		return no(NotIMessage)
	case p.Owner == "" || Address(row.Sender) != p.Owner:
		return no(OtherSender)
	case p.Bot == "" || Address(row.Receiver) != p.Bot:
		return no(OtherReceiver)
	}
	for i, value := range row.Plain {
		if value != "0" {
			return Refusal{NotPlain, chatdb.Plain[i]}
		}
	}
	switch {
	case !row.Readable:
		return no(NotReadable)
	case row.ID <= p.Row || row.Date <= p.Date:
		return no(Old)
	case row.GUID == "" || k.Seen:
		return no(Seen)
	case k.Own || isAnswer(row.Text, k.Answers):
		return no(OwnText)
	case row.Chats == "0" && k.Age < JoinTime:
		return no(NoChat)
	case row.Chats != "1" || p.Chat == "" || row.Chat != p.Chat:
		return no(OtherChat)
	case row.Style != oneToOne || !onlyOwner(row.Others, p.Owner):
		return no(NotAlone)
	}
	return Refusal{}
}

// onlyOwner reports whether all entries of a chat are the owner. One person can
// be there for each service.
func onlyOwner(others, owner string) bool {
	n := 0
	for one := range strings.Lines(others) {
		if Address(strings.TrimSuffix(one, "\n")) != owner {
			return false
		}
		n++
	}
	return n > 0
}

func isAnswer(text string, answers []string) bool {
	for _, a := range answers {
		if SameText(text, a) {
			return true
		}
	}
	return false
}

// SameText compares two texts and ignores what Messages can change on the way:
// characters that nobody sees, the form of quotes and of line ends, and the
// space around the text.
func SameText(a, b string) bool { return bare(a) == bare(b) }

var forms = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "“", `"`, "”", `"`, "„", `"`,
	"‘", "'", "’", "'", "\u00a0", " ", "…", "...")

func bare(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || r == '\uFFFD' || r == 0 {
			return -1
		}
		return r
	}, forms.Replace(s)))
}
