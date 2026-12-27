package bridge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

const askTime = 15 * time.Second

// Status says what is there, with no secret and no Matrix ID. It takes no lock,
// opens no key store and changes nothing, so it works while another kali-matrix
// has the folder. ready is false when something is missing or wrong.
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
		say("orca", "not ready for the bridge: %s", what)
	} else {
		say("orca", "the settings are there")
	}
	if h, lockErr := Running(f.dir); lockErr != nil {
		return false, lockErr
	} else if h.Held {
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
		bad("login", "%v than config.json says", matrix.ErrOther)
		return false, err
	case saved.MasterKey == "":
		bad("login", "not complete. run kali-matrix setup")
	default:
		say("login", "complete, as device %s", saved.Device)
		say("bot key", "%s", saved.MasterKey)
	}
	if saved.Old > 0 {
		bad("old", "%d device(s) of the bot whose keys are lost are not logged out. run kali-matrix setup", saved.Old)
	}
	p := s.Pairing
	switch {
	case p == nil:
		bad("owner", "not paired. run kali-matrix pair")
	case p.Owner != f.config.Owner:
		bad("owner", "paired with another owner than config.json says. run kali-matrix pair")
	case found && saved.MasterKey != "" && p.BotKey != saved.MasterKey:
		bad("owner", "paired with older keys of the bot. run kali-matrix pair")
	default:
		say("owner", "paired at %s", p.At.Local().Format("2006-01-02 15:04"))
	}
	if len(s.Leave) > 0 {
		say("rooms", "%d to leave, from a pairing that is not complete. the next setup or pair does it", len(s.Leave))
	}
	if !saved.LoggedIn || err != nil {
		return false, err
	}

	var pair *matrix.Pairing
	if p != nil {
		pair = &p.Pairing
	}
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	r, askErr := matrix.Ask(ctx, f.dir, pair)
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
	default:
		say("owner key", "the same as at the pairing")
	}
	switch {
	case !r.InRoom:
		bad("room", "the bot is not in it any more. run kali-matrix pair")
	case !r.Room.Encrypted:
		bad("room", "it is not encrypted")
	case !r.OnlyUs:
		bad("room", "it has %d members, and not only the owner and the bot", len(r.Room.Members))
	default:
		say("room", "encrypted, with the owner and the bot alone")
	}
	return ready, err
}
