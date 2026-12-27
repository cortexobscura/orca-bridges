package matrixtest

import (
	"context"

	"maunium.net/go/mautrix/id"
)

// Owner is the person at a real client, for the test of a program.
type Owner struct {
	p    *party
	room id.RoomID
	bot  id.UserID
}

// NewOwner makes an owner, and an account for a bot with its password.
func NewOwner(ctx context.Context, e Env) (o *Owner, bot, password string, err error) {
	p, err := e.person(ctx, "owner")
	if err != nil {
		return nil, "", "", err
	}
	account, err := e.account(ctx, "bot")
	if err != nil {
		return nil, "", "", err
	}
	return &Owner{p: p, bot: account.UserID}, account.UserID.String(), account.password, nil
}

// ID is the Matrix ID.
func (o *Owner) ID() string { return o.p.UserID.String() }

// MasterKey is what a client shows for a message of this owner.
func (o *Owner) MasterKey() string { return o.p.master() }

// Invite opens an encrypted chat with the bot.
func (o *Owner) Invite(ctx context.Context) (err error) {
	o.room, err = o.p.room(ctx, o.bot)
	return err
}

// Say writes to the bot.
func (o *Owner) Say(ctx context.Context, text string) error {
	_, err := o.p.tell(ctx, o.room, o.bot, text)
	return err
}

// Reads returns how often each text of the bot is in the chat.
func (o *Owner) Reads(ctx context.Context) (map[string]int, error) {
	texts, _, err := o.p.reads(ctx, o.room, o.bot)
	return texts, err
}

// Alone reports whether the bot has left the chat.
func (o *Owner) Alone(ctx context.Context) (bool, error) {
	state, err := o.p.State(ctx, o.room)
	if err != nil {
		return false, err
	}
	for kind, all := range state {
		if evt := all[o.bot.String()]; kind.Type == "m.room.member" && evt != nil {
			return evt.Content.Raw["membership"] == "leave", nil
		}
	}
	return true, nil
}
