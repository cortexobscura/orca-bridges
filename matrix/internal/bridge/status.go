package bridge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

const askTime = 15 * time.Second

// Status says what is there, with no secret and no Matrix ID. It takes no lock and
// changes nothing, so it works while another kali-matrix has the folder. ready is
// false when something of the setup, the pairing or the settings for Orca is missing
// or wrong.
func (f *Folder) Status(ctx context.Context, out io.Writer) (ready bool, err error) {
	say := func(name, format string, args ...any) {
		if err == nil {
			_, err = fmt.Fprintf(out, "%-11s %s\n", name+":", fmt.Sprintf(format, args...))
		}
	}
	ready = true
	bad := func(name, format string, args ...any) {
		ready = false
		say(name, format, args...)
	}
	if what := f.config.missing(); what != "" {
		bad("orca", "%s", what)
	} else {
		say("orca", "the settings are there")
	}
	if h, lockErr := Running(f.dir); lockErr != nil {
		return false, lockErr
	} else if h.Held && !h.Runs() { // the service tells of the bridge itself
		say("now", "%v", h)
	}
	saved, found, loginErr := matrix.ReadSaved(f.dir)
	if loginErr != nil {
		return false, loginErr
	}
	s, stateErr := f.loadState()
	if stateErr != nil {
		return false, stateErr
	}
	switch {
	case !found:
		bad("login", "none. run kali-matrix setup")
	case saved.User != f.config.Bot || saved.Homeserver != f.config.Homeserver:
		bad("login", "%v", explain(matrix.ErrOther))
		return false, err
	case saved.MasterKey == "":
		bad("login", "not complete. run kali-matrix setup")
	default:
		say("login", "complete, as device %s", saved.Device)
		say("bot key", "%s", saved.MasterKey)
	}
	var keys *matrix.Keys
	if saved.LoggedIn {
		var keysErr error
		keys, keysErr = matrix.ReadKeys(ctx, f.dir)
		switch {
		case errors.Is(keysErr, matrix.ErrLostStore):
			bad("keys", "%v. run kali-matrix setup", keysErr)
		case errors.Is(keysErr, matrix.ErrChanging):
			bad("keys", "not known: %v. run status again", keysErr)
		case keysErr != nil:
			bad("keys", "crypto.db: %v. see \"when something is lost\" in README.md", keysErr)
		default:
			say("keys", "there, and the ones of this login")
		}
	}
	if saved.Old > 0 {
		bad("old", "%d device(s) of the bot whose keys are lost are not logged out. run kali-matrix setup", saved.Old)
	}
	p := s.Pairing
	switch {
	case p == nil:
		bad("owner", "not paired. run kali-matrix pair")
	case p.Owner != f.config.Owner:
		bad("owner", "paired with another owner than config.json says. correct \"owner\" there, or run kali-matrix pair for a new one")
	case found && saved.MasterKey != "" && p.BotKey != saved.MasterKey:
		bad("owner", "paired with older keys of the bot. run kali-matrix pair")
	case p.Word == "":
		bad("owner", "paired by an older version. run kali-matrix pair")
	case s.Full:
		bad("owner", "paired, but there were too many messages that nobody could read. run kali-matrix pair")
	default:
		say("owner", "paired at %s", p.At.Local().Format("2006-01-02 15:04"))
	}
	if len(s.Leave) > 0 {
		say("rooms", "%d to leave, from a pairing that is not complete. the next setup or pair does it", len(s.Leave))
	}
	s.report(say)
	if !saved.LoggedIn || err != nil {
		return false, err
	}

	var pair *matrix.Pairing
	if p != nil {
		pair = &p.Pairing
	}
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	r, askErr := matrix.Ask(ctx, f.dir, keys, pair)
	switch {
	case errors.Is(askErr, matrix.ErrToken):
		bad("homeserver", "it does not take the login of the bot any more. run kali-matrix setup")
		return false, err
	case askErr != nil:
		// the error could name a room.
		bad("homeserver", "no good answer, so the rest is not known")
		return false, err
	}
	say("homeserver", "it takes the login of the bot")
	if saved.MasterKey != "" && !(r.OwnKey && r.SignedDevice) {
		bad("bot key", "the homeserver shows other keys for the bot, or no signed device. run kali-matrix setup")
	}
	if r.Others > 0 {
		say("devices", "the account of the bot has %d more, which the bridge does not use", r.Others)
	}
	if p == nil {
		return ready, err
	}
	switch {
	case errors.Is(r.Owner, matrix.ErrNoKey):
		bad("owner key", "the homeserver has none")
	case r.Owner != nil:
		bad("owner key", "CHANGED since the pairing. if you have reset your identity yourself, run kali-matrix pair")
	case r.Signed == 0:
		bad("owner key", "the same as at the pairing, but you have no device that is signed with it. the bot can send nothing until you verify one")
	default:
		say("owner key", "the same as at the pairing, with %d signed device(s)", r.Signed)
	}
	switch {
	case !r.InRoom:
		bad("room", "the bot is not in it any more. run kali-matrix pair")
	case !r.Room.Encrypted:
		bad("room", "it is not encrypted")
	case r.Room.Replaced:
		bad("room", "it was replaced by a newer one. run kali-matrix pair, and then invite the bot into that one")
	case !slices.Contains(r.Room.Members, p.Owner):
		bad("room", "the owner is not in it any more. run kali-matrix pair")
	case !r.OnlyUs:
		bad("room", "it has %d members, and not only the owner and the bot", len(r.Room.Members))
	default:
		say("room", "encrypted, with the owner and the bot alone")
	}
	return ready, err
}

// report says what waits, and since when something is away. It has no text and no ID.
func (s *state) report(say func(name, format string, args ...any)) {
	at := func(t time.Time) string {
		if t.IsZero() {
			return "never"
		}
		return t.Local().Format("2006-01-02 15:04")
	}
	if s.Pairing == nil {
		return
	}
	say("last", "a message of the owner: %s, something sent to the owner: %s", at(s.LastMessage), at(s.LastSent))
	texts := 0
	for _, i := range s.Outbox {
		if !i.React {
			texts++
		}
	}
	if n := len(s.Queue) + len(s.Waiting); n+texts > 0 {
		say("waiting", "%d message(s) for the bot, %d text(s) for the owner", n, texts)
	}
	if s.Open != nil {
		say("question", "the bot has one since %s", at(s.Open.Sent))
	}
	noted := 0
	for _, q := range s.Late {
		if q.Noted != "" {
			noted++
		}
	}
	if n := len(s.Late) - noted; n > 0 {
		say("late", "%d question(s) with no answer yet", n)
	}
	if noted > 0 {
		say("reply", "one can still come to %d question(s), after a text from the chat of the bot", noted)
	}
	if s.Outage != nil {
		say("bot", "it cannot be reached since %s", at(s.Outage.Since))
	}
	if s.MailWarned {
		say("answers", "the bridge cannot read them. see its log")
	}
	if !s.Away.IsZero() {
		say("network", "the bridge has no answer from the homeserver since %s", at(s.Away))
	}
	if s.Quiet {
		say("silence", "the room was not for the owner and the bot alone. nothing goes in or out until that is over")
	}
}
