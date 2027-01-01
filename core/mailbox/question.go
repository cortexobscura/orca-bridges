package mailbox

import (
	"slices"
	"time"
)

const (
	// AnswerWait is how long a question stays open. Then it is late, and the next
	// one can go. A bridge can have a setting for it.
	AnswerWait = 10 * time.Minute
	// LateAge is how long the answer to a late question still counts, from the
	// time of the send. MaxLate is how many questions can be late. Which one goes
	// first when there are more, and what is said about it, is the bridge's choice.
	LateAge = 24 * time.Hour
	MaxLate = 20
)

// Question is the part of a question that is about Orca. A bridge embeds it in
// its own type, and saves it in its state file. So a new name in the JSON, or a
// new field, makes a file that the version before cannot read.
type Question struct {
	// Sent is when the send started, and then when Orca had it. It is zero before
	// the first send.
	Sent time.Time `json:"sent,omitzero"`
	// ID and Chat are Orca's. In an open question without them, the result of the
	// send is unknown.
	ID   string `json:"question_id,omitempty"`
	Chat string `json:"chat_id,omitempty"`
	// Mailbox is the terminal that sent it, so the answer goes there.
	Mailbox string `json:"mailbox,omitempty"`
	// Ended is true after a turn of the bot that ended with no answer. A later
	// answer still counts.
	Ended bool `json:"ended,omitempty"`
	// Noted is the print of a text that the bot left in its chat, and that went out
	// in place of a reply by mail, see bottext.Print. Such a question has Ended too.
	// It is late, and only the first reply by mail can still follow. It waits for
	// nothing, so it goes first when too many questions are late.
	Noted string `json:"noted,omitempty"`
}

// InOrca reports whether Orca has the question.
func (q Question) InOrca() bool { return q.ID != "" }

// Has reports whether Orca got the question with this id. No question has the id
// "".
func (q Question) Has(id string) bool { return id != "" && q.ID == id }

// Record is a bridge's own type of a question. It has these methods when it
// embeds Question. A bridge that asks a question more than one time has a Has of
// its own, which also knows the ids of the earlier times.
type Record interface {
	InOrca() bool
	Has(id string) bool
}

// Sent returns the questions that Orca has and that still need an answer: the
// open one, which can be nil, and the late ones.
func Sent[Q Record](open *Q, late []Q) []Q {
	var qs []Q
	if open != nil && (*open).InOrca() {
		qs = append(qs, *open)
	}
	return append(qs, late...)
}

// Find returns the question with this Orca id, open or late, or nil. It is the
// one in the state and no copy.
func Find[Q Record](id string, open *Q, late []Q) *Q {
	if open != nil && (*open).Has(id) {
		return open
	}
	if i := slices.IndexFunc(late, func(q Q) bool { return q.Has(id) }); i >= 0 {
		return &late[i]
	}
	return nil
}

// Settle removes a question that needs nothing more from Orca.
func Settle[Q Record](id string, open **Q, late *[]Q) {
	if *open != nil && (**open).Has(id) {
		*open = nil
	}
	*late = slices.DeleteFunc(*late, func(q Q) bool { return q.Has(id) })
}
