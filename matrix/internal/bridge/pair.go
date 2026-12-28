package bridge

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

const (
	pairTime = 10 * time.Minute
	syncTime = 10 * time.Second
	// retryTime is the pause after an error of the network.
	retryTime = 2 * time.Second
)

var errLate = errors.New("the time for a pairing is over")

// Line returns the next line that the person at the terminal writes.
type Line func(context.Context) (string, error)

// until ends a context at a time of the wall clock, because the other clock can
// stand still while a machine sleeps.
func until(ctx context.Context, end time.Time) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for time.Now().Round(0).Before(end) {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
		cancel(errLate)
	}()
	return ctx, func() { cancel(nil) }
}

// Pair waits for a chat with the owner, and pairs the bot with the master key
// that the owner pastes from a verified client. A pairing from before stays until
// the new one is saved.
func (f *Folder) Pair(ctx context.Context, line Line, out io.Writer) error {
	unlock, err := f.lock("pair")
	if err != nil {
		return err
	}
	defer unlock()
	s, err := f.loadState()
	if err != nil {
		return err
	}
	saved, found, err := matrix.ReadSaved(f.dir)
	if err != nil {
		return err
	}
	if !found || saved.MasterKey == "" {
		return errSetup
	}
	if saved.User != f.config.Bot || saved.Homeserver != f.config.Homeserver {
		return explain(matrix.ErrOther)
	}
	c, err := matrix.Open(ctx, f.dir, f.options())
	if err != nil {
		return explain(err)
	}
	defer c.Close()

	p := &pairer{Folder: f, c: c, s: s, line: line, out: out}
	f.leaveRooms(ctx, c, &p.s, p.say, p.s.Leave...)
	end := time.Now().Round(0).Add(f.pairTime)
	limited, cancel := until(ctx, end)
	defer cancel()
	// what comes from here on belongs to the pairing that is there, until there is a
	// new one. so its bridge gets all of it again when this ends without one.
	c.Hold(f.fits(p.s.Pairing, c.MasterKey()))
	if p.s.Pairing != nil {
		p.say("there is a pairing already. it stays until a new one is complete.")
	}
	p.say("the master key of the bot, to compare in your client:\n\n  %s\n", c.MasterKey())
	p.say("now open a new direct, encrypted chat with the bot in your client, before %s.", end.Format("15:04"))
	err = p.wait(limited)
	if err != nil && limited.Err() != nil {
		err = fmt.Errorf("not paired: %w", context.Cause(limited))
	}
	return err
}

type pairer struct {
	*Folder
	c    *matrix.Client
	s    state
	line Line
	out  io.Writer
	said string // the last error of a sync
}

func (p *pairer) say(format string, args ...any) { _, _ = fmt.Fprintf(p.out, format+"\n", args...) }

// wait follows the invites of the owner, one after the other, until one of the
// rooms is right. It refuses each other invite.
func (p *pairer) wait(ctx context.Context) error {
	// the invites that nobody needs any more, and what a failed pairing joined.
	defer func() { p.leaveRooms(ctx, p.c, &p.s, p.say, p.s.Leave...) }()
	for {
		var rooms []string
		err := p.sync(ctx, func(b matrix.Batch) (err error) {
			rooms, err = p.invited(ctx, b.Invites)
			return err
		})
		if err != nil {
			return err
		}
		for _, room := range rooms {
			if done, err := p.try(ctx, room); done || err != nil {
				return err
			}
		}
	}
}

// sync takes one batch. It tries again until the homeserver gives a good answer,
// and ends with each other error, also one of take.
func (p *pairer) sync(ctx context.Context, take func(matrix.Batch) error) error {
	for {
		var failed error
		err := p.c.Next(ctx, syncTime, func(b matrix.Batch) error {
			failed = take(b)
			return failed
		})
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case failed != nil:
			return failed
		case errors.Is(err, matrix.ErrStore), err == nil:
			return err
		case errors.Is(err, matrix.ErrToken):
			return explain(err)
		}
		if p.said != err.Error() {
			p.said = err.Error()
			p.say("trying again: %v", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(retryTime):
		}
	}
}

// invited returns the rooms of the owner, each one time, and refuses the others.
// All of them are in the state before that. The homeserver does not tell of an
// invite again after the token of the batch, so a kill must not lose one.
func (p *pairer) invited(ctx context.Context, all []matrix.Invite) (rooms []string, err error) {
	var foreign []string
	for _, i := range all {
		if p.s.Pairing != nil && i.Room == p.s.Pairing.Room {
			// the pairing stays until a new one is there, so the bot does not leave.
			p.say("there is an invite to the room of the pairing from before. open a new chat with the bot.")
			continue
		}
		if i.From != p.config.Owner && len(p.s.Leave) >= maxLeave {
			continue // as in the bridge
		}
		list := &foreign
		if i.From == p.config.Owner {
			list = &rooms
		}
		if !slices.Contains(*list, i.Room) {
			*list = append(*list, i.Room)
		}
		p.s.mustLeave(i.Room)
	}
	if len(rooms)+len(foreign) == 0 {
		return nil, nil
	}
	if err = p.saveState(p.s); err != nil {
		return nil, err
	}
	p.step("rooms noted")
	// a room can have two invites in it. the one of the owner counts.
	foreign = slices.DeleteFunc(foreign, func(r string) bool { return slices.Contains(rooms, r) })
	// only when it is done. for a room that the bot could not leave, leaveRooms says so.
	if p.leaveRooms(ctx, p.c, &p.s, p.say, foreign...) > 0 {
		p.say("refused an invite of somebody else")
	}
	return rooms, nil
}

// try pairs in one room, which is in the state already. The bot leaves it again
// after anything but a pairing. With done false and no error, another room can
// still be the right one.
func (p *pairer) try(ctx context.Context, room string) (done bool, err error) {
	defer func() {
		if !done {
			p.leaveRooms(ctx, p.c, &p.s, p.say, room)
		}
	}()
	if err = p.c.Join(ctx, room); err != nil {
		p.say("the bot could not join a room: %v", err)
		return false, ctx.Err()
	}
	p.step("joined")
	if err = p.look(ctx, room); errors.Is(err, errRoom) {
		p.say("%v. the bot leaves it. open another chat with the bot.", err)
		return false, nil
	} else if err != nil {
		return false, err
	}
	p.say("the bot is in the room.")
	got, err := p.prove(ctx, room)
	if err != nil {
		return false, fmt.Errorf("not paired: %w", err)
	}
	p.step("proved")
	// somebody can have come while the owner looked for the key.
	if err = p.look(ctx, room); err != nil {
		return false, fmt.Errorf("not paired: %w", err)
	}
	if err = p.confirm(ctx, got); err != nil {
		return false, fmt.Errorf("not paired: %w", err)
	}
	p.greet(ctx, got)
	return true, nil
}

// confirm ends the pairing when the owner writes a word into the room that only the
// terminal shows. So the bot knows a place in the encryption that is surely after
// the start of the pairing, and the homeserver cannot bring an older text as a new
// one. The pairing is saved before the token, so a kill between the two only
// brings the word again, and that is old then.
func (p *pairer) confirm(ctx context.Context, got matrix.Pairing) error {
	if err := p.c.Use(got); err != nil {
		return err
	}
	word := p.word
	if word == "" {
		word = strings.ToLower(rand.Text()[:8])
	}
	p.say("\n"+asksWord+"\n\n  %s\n\nwhat you wrote before it does not go to the bot.", word)
	h := heard{word: word}
	for done := false; !done; {
		err := p.sync(ctx, func(b matrix.Batch) error {
			if _, err := p.invited(ctx, b.Invites); err != nil {
				return err
			}
			if err := h.take(ctx, p, b); err != nil || h.at == nil {
				return err
			}
			// somebody can have come in the meantime.
			if err := p.look(ctx, got.Room); err != nil {
				return err
			}
			if err := p.finish(ctx, got, &h); err != nil {
				return err
			}
			p.c.Hold(false)
			done = true
			return nil
		})
		// a pairing that is saved counts, also when the token after it was not saved.
		if err != nil && !done {
			return err
		}
	}
	return nil
}

// heard is what the owner wrote into the room since the bot asked for the word. The
// key of a message can come after the message, also the one of the word.
type heard struct {
	word    string
	at      *matrix.Message
	texts   []matrix.Message
	waiting []matrix.Refusal
	said    bool
}

func (h *heard) take(ctx context.Context, p *pairer, b matrix.Batch) error {
	list := b.Messages
	for _, r := range b.Refused {
		if r.Reason == matrix.NoKey {
			// the homeserver can make these up. the word can be written again.
			h.waiting = append(h.waiting[max(0, len(h.waiting)-maxWaiting+1):], r)
			if !h.said {
				h.said = true
				p.say("there is a message in the room whose key did not come yet. if it is not the word, write the word now. if it is, and nothing happens for a minute, write it again.")
			}
		}
	}
	for _, r := range slices.Clone(h.waiting) {
		there, err := p.c.HasKey(ctx, r.Session)
		if err != nil {
			return err
		}
		if !there {
			continue
		}
		got, err := p.c.Read(ctx, r.Event)
		if errors.Is(err, matrix.ErrStore) || ctx.Err() != nil {
			return err
		}
		if err != nil || got.Reason == matrix.NoKey {
			continue // the next batch tries again
		}
		h.waiting = slices.DeleteFunc(h.waiting, func(o matrix.Refusal) bool { return o.Event == r.Event })
		if got.Reason == "" {
			list = append(list, got.Message)
		}
	}
	for _, m := range list {
		if h.at == nil && strings.EqualFold(strings.TrimSpace(m.Text), h.word) {
			h.at = &m
			continue
		}
		h.texts = append(h.texts, m)
	}
	return nil
}

// after counts the texts that came after the word, and returns the last index of
// its session.
func (h *heard) after() (n int, last uint) {
	last = h.at.Index
	for _, m := range h.texts {
		if m.Session == h.at.Session && m.Index > h.at.Index {
			n, last = n+1, max(last, m.Index)
		}
	}
	return n, last
}

const asksWord = "one more step. write this word into the room, from the same client:"

// finish saves the pairing with its floor. Nothing of an older pairing stays: its
// messages are in another room, and the owner can have a new identity since then.
func (p *pairer) finish(ctx context.Context, got matrix.Pairing, h *heard) error {
	sessions, err := p.c.Sessions(ctx)
	if err != nil {
		return err
	}
	more, last := h.after() // the bot does not see these texts again
	got.Word = h.at.Event
	next := state{Leave: p.s.Leave}
	if old := p.s.Pairing; old != nil && old.Room != got.Room {
		next.mustLeave(old.Room)
	}
	next.stays(got.Room)
	next.Pairing = &pairing{Pairing: got, BotKey: p.c.MasterKey(), At: time.Now().UTC().Truncate(time.Second)}
	if err = next.floor(sessions, h.at.Session, last); err != nil {
		return err
	}
	if err = p.saveState(next); err != nil {
		return err
	}
	p.dropped()
	if more > 0 {
		p.say("%d text(s) that you wrote after the word came too early, and do not go to the bot. write them again.", more)
	}
	p.s = next
	p.step("paired")
	return nil
}

// dropped says what ends with the old pairing.
func (p *pairer) dropped() {
	if p.s.Pairing == nil {
		return
	}
	p.say("\nthe old chat is over. what you wrote there and the bot has not got goes nowhere. write again what you still need.")
	if n := len(p.s.Queue) + len(p.s.Waiting); n > 0 {
		p.say("%d message(s) of it waited for the bot.", n)
	}
	for _, i := range p.s.Outbox {
		if !i.React {
			p.say("the bridge still wanted to tell you there: %s", i.Text)
		}
	}
}

var errRoom = errors.New("the room is not encrypted, or somebody else than the owner and the bot is in it")

func (p *pairer) look(ctx context.Context, room string) error {
	r, err := p.c.Look(ctx, room)
	if err == nil && !p.c.OnlyUs(r) {
		err = errRoom
	}
	return err
}

const where = "in a client that is itself verified, look at the source of one of your own encrypted messages in this room.\n" +
	"copy the value of sender_identity.master_key, "

// prove gets the master key of the owner from the person at the terminal.
//
// The one of the last pairing with this identity of the bot needs no new paste,
// but it needs an answer. Only the owner knows if a thief has the private part of
// it. The homeserver could show it again after a reset, and a thief with the
// password can upload it again.
func (p *pairer) prove(ctx context.Context, room string) (matrix.Pairing, error) {
	known, err := p.c.Proved(ctx)
	if err != nil {
		return matrix.Pairing{}, err
	}
	ask := func() {
		if known == "" {
			p.say("\n" + where + "paste it here and press enter:")
			return
		}
		p.say("\nthe bot knows this master key of you from the last pairing:\n\n  %s\n\n"+
			"have you reset your identity, or lost a device, since then?\n"+
			"- if neither has happened, type no and press enter. the bot then takes this key again.\n"+
			"- if you have, or are not sure, do not type no. "+where+"and paste it here.", known)
	}
	for ask(); ; {
		text, err := p.line(ctx)
		if err != nil {
			return matrix.Pairing{}, err
		}
		text = strings.TrimSpace(text)
		if known != "" && text == "no" {
			got, err := p.c.Pair(ctx, room, known)
			if !errors.Is(err, matrix.ErrOtherKey) {
				return got, err
			}
			p.say("\nbut the homeserver shows ANOTHER master key for you. if you did not reset your identity yourself, stop here with ctrl-c.")
			known = ""
			ask()
			continue
		}
		got, err := p.c.Pair(ctx, room, text)
		if !errors.Is(err, matrix.ErrKeyForm) {
			return got, err
		}
		if known != "" {
			p.say("\nthat is neither no nor a whole master key.")
			ask()
		} else if text != "" {
			p.say("%v. paste it again:", err)
		}
	}
}

// greet writes into the room, so that the owner can compare the key of the bot.
func (p *pairer) greet(ctx context.Context, got matrix.Pairing) {
	p.say("\npaired. the bot takes this master key as yours:\n\n  %s\n", got.MasterKey)
	_, err := p.c.Put(ctx, "paired-"+rand.Text(), matrix.Out{Note: true, Text: ownMark +
		"paired. now look at the source of this message: its sender_identity.master_key must be the key that kali-matrix shows in the terminal."})
	if err != nil {
		p.say("the bot could not say so in the room: %v", err)
		return
	}
	p.say("now compare the other way: the bot has written into the room. in the source of its message,\n"+
		"sender_identity.master_key must be this one. if it is not, do not use this pairing:\n\n  %s\n", p.c.MasterKey())
}
