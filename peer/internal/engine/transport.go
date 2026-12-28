package engine

import (
	"context"
	"errors"
)

// Transport is the encrypted group of the four, as this side sees it. It says which
// key sent a message, if the group changed, and if a message went out. The engine
// relies on all of this:
//
//   - It only has messages that are encrypted and signed.
//   - When Members or Messages returns, it has all changes that Send would obey: Send
//     never writes for a member that a call before it could not show. So the look at
//     Members right before each send and each job is what protects the group.
//   - A change of the group mostly leaves a note, but not always: who made it can delete
//     the note for everyone, and a note can be lost. Notes and Past are only more signs.
//     A guest who comes and goes between two looks, with no note and not for the first
//     time in 60 days, is not seen.
//   - A new message has a higher id than all before it. With a lower one, it can be lost
//     with no stop, also when it is a note.
//   - An error that is not ErrGone or ErrUnreadable means that the connection is broken.
//     The engine must be opened again then, with a new connection.
type Transport interface {
	// Members returns the key of each member of now, also the own one. A member with
	// no known key has "".
	Members(ctx context.Context) ([]string, error)
	// Past returns the keys of those who were members some time ago, and are not now. It
	// can forget the old ones, and says nothing about how often somebody was there.
	Past(ctx context.Context) ([]string, error)
	// Messages returns the ids over after of all messages in the group, also the own
	// ones and the notes about changes.
	Messages(ctx context.Context, after uint64) ([]uint64, error)
	// Message returns one message, or ErrGone, or ErrUnreadable. An own message is
	// Ready from the start, and has exactly the text that Send got: the engine finds it
	// by that after a crash, and sends it again when it does not.
	Message(ctx context.Context, id uint64) (Message, error)
	// Send takes a text for the members that the transport knows now, and returns the
	// id of the message. After an error, nobody knows if the message is there. The
	// engine must be opened again then, and Messages must know it.
	Send(ctx context.Context, text string) (uint64, error)
	// Resend sends an own message again, for the members of now. The others can get
	// it two times.
	Resend(ctx context.Context, id uint64) error
}

// ErrGone says that a message is not there any more.
var ErrGone = errors.New("the message is gone")

// ErrUnreadable says that this one message cannot be loaded, now and later, and that
// the connection is fine. The message can be a note about a change, so the engine stops
// until a yes, and then goes on after it.
var ErrUnreadable = errors.New("the message cannot be loaded")

// Message is a message in the group.
type Message struct {
	// Key is the paired key that sent it, or "" when that is not sure. The transport
	// knows it from the encryption, and never from the text.
	Key  string
	Text string
	// Change is a note about a change of the group: a member, a timer, a name.
	Change bool
	// Ready is false while a part of the message is missing.
	Ready bool
	// Altered is a message that was edited or forwarded.
	Altered bool
	// Out says for an own message if the relay has it.
	Out Out
}

// Out is how far an own message came.
type Out int

// The states of an own message.
const (
	Waiting   Out = iota // the transport still tries it. the engine sends it again only after a start
	Delivered            // the relay has it
	Failed               // the transport does not try it any more
)
