package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/bridge"
	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const (
	arrival = 60 * time.Second // the longest time that a message may need
	quiet   = 5 * time.Second  // the time in which a second copy would come
)

// probe is one live run: a bot, a person who plays the owner, and a stranger
// with the same name.
type probe struct {
	bot, own, stranger party
	in                 inbox
	ownChat            uint32 // the chat with the bot, in the account of the owner
	strangerChat       uint32
	strangerFloor      uint32   // the first message of the stranger in this run
	strangerTexts      []string // what the stranger sent, and the bot must have
	run                string   // ends each text, so that a folder can be used again
}

func newProbe(s settings) *probe {
	return &probe{
		run:      " " + rand.Text()[:4],
		bot:      party{settings: s.in("bot"), name: "kali-delta probe", bot: true},
		own:      party{settings: s.in("owner"), name: "Owner"},
		stranger: party{settings: s.in("stranger"), name: "Owner"},
	}
}

func live(ctx context.Context, s settings) error {
	p := newProbe(s)
	parties := []*party{&p.bot, &p.own, &p.stranger}
	defer func() {
		sent := 0
		for _, one := range parties {
			one.stop()
			sent += one.sent
		}
		fmt.Println("messages and reactions sent, without the handshakes:", sent)
	}()
	for _, one := range parties {
		if err := one.start(ctx); err != nil {
			return err
		}
	}
	for _, step := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"pairing by link and code, with a stranger on the same link", p.pairing},
		{"text, reply and reaction in both directions", p.bothWays},
		{"three messages sent while the child was killed arrive one time each", p.killed},
		{"an answer left at state 20 arrives one time after resend_messages", p.leftPending},
		{"the stranger with the same name is ignored", p.ignored},
	} {
		begin := time.Now()
		if err := step.run(ctx); err != nil {
			return fmt.Errorf("FAILED: %s: %w", step.name, err)
		}
		fmt.Printf("ok: %s (%.0f s)\n", step.name, time.Since(begin).Seconds())
	}
	return nil
}

// control shows that the relay works, with nothing of the bot. When live fails
// with a new core and control works with the pinned one, the new core is wrong.
func control(ctx context.Context, s settings) error {
	p := newProbe(s)
	for _, one := range []*party{&p.own, &p.stranger} {
		defer one.stop()
		if err := one.start(ctx); err != nil {
			return err
		}
	}
	link, err := p.stranger.InviteLink(ctx, p.stranger.account)
	if err != nil {
		return err
	}
	text := "control" + p.run
	if _, _, err := p.own.join(ctx, link, text); err != nil {
		return err
	}
	err = p.stranger.event(ctx, "the control message", func(e deltachat.Event) bool {
		m, err := p.stranger.Message(ctx, p.stranger.account, e.MsgID)
		return err == nil && m.Text == text
	})
	if err != nil {
		return err
	}
	if err := p.stranger.WithdrawInvites(ctx, p.stranger.account); err != nil {
		return err
	}
	fmt.Println("ok: the relay delivers a message")
	return nil
}

// until calls look each half second until it is true.
func until(ctx context.Context, what string, look func() (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, arrival)
	defer cancel()
	for {
		if ok, err := look(); ok || err != nil {
			return err
		}
		if err := sleep(ctx, 500*time.Millisecond); err != nil {
			return fmt.Errorf("waiting for %s: %w", what, err)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// event waits for an event and drops the ones before it.
func (p *party) event(ctx context.Context, what string, match func(deltachat.Event) bool) error {
	end := time.After(arrival)
	for {
		select {
		case e, ok := <-p.events:
			if !ok {
				return errors.New("core ended")
			}
			if match(e) {
				return nil
			}
		case <-end:
			return fmt.Errorf("no event: %s", what)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (p *party) reaction(ctx context.Context, message uint32, emoji string) error {
	return p.event(ctx, "reaction "+emoji, func(e deltachat.Event) bool {
		return e.Kind == deltachat.IncomingReaction && e.MsgID == message && e.Reaction == emoji
	})
}

// join opens the invite link and sends the first text. Until the handshake has
// brought the key of the bot, core refuses the text and keeps no copy of it.
func (p *party) join(ctx context.Context, link, text string) (chat, id uint32, err error) {
	if chat, err = p.Join(ctx, p.account, link); err != nil {
		return 0, 0, err
	}
	if err = p.pause(ctx); err != nil {
		return 0, 0, err
	}
	err = until(ctx, "the handshake", func() (bool, error) {
		var err error
		id, err = p.Send(ctx, p.account, chat, text, 0)
		if _, refused := errors.AsType[*deltachat.RPCError](err); refused {
			return false, nil
		}
		return err == nil, err
	})
	return chat, id, err
}

// find returns the messages of a chat with this text and sender. A sender of 0
// is anyone but the account itself.
func (p *party) find(ctx context.Context, chat, from uint32, text string) ([]incoming, error) {
	ids, err := p.MessageIDs(ctx, p.account, chat)
	if err != nil {
		return nil, err
	}
	var found []incoming
	for _, id := range ids {
		m, err := p.Message(ctx, p.account, id)
		if err != nil {
			return nil, err
		}
		if m.Text == text && (m.FromID == from || from == 0 && m.FromID != deltachat.SelfID) {
			found = append(found, incoming{id, m})
		}
	}
	return found, nil
}

// delivered waits until the relay has a message of the account.
func (p *party) delivered(ctx context.Context, id uint32) error {
	return until(ctx, "delivery", func() (bool, error) {
		m, err := p.Message(ctx, p.account, id)
		if err == nil && m.State == deltachat.StateFailed {
			err = errors.New("core gave up on the message")
		}
		return m.State >= deltachat.StateDelivered, err
	})
}

// ownerGets waits for a text of the bot and checks that it comes one time.
func (p *probe) ownerGets(ctx context.Context, text string) (incoming, error) {
	var found []incoming
	look := func() (_ bool, err error) {
		found, err = p.own.find(ctx, p.ownChat, 0, text)
		return len(found) > 0, err
	}
	if err := until(ctx, "a message of the bot", look); err != nil {
		return incoming{}, err
	}
	if err := sleep(ctx, quiet); err != nil {
		return incoming{}, err
	}
	if _, err := look(); err != nil {
		return incoming{}, err
	}
	if len(found) != 1 {
		return incoming{}, fmt.Errorf("the owner has %d copies", len(found))
	}
	return found[0], nil
}

// botGets waits until the bot has read as many messages as there are texts,
// waits for more, and checks that these are the ones, one time each.
func (p *probe) botGets(ctx context.Context, texts ...string) ([]incoming, error) {
	var got []incoming
	look := func() (bool, error) {
		more, err := p.in.look(ctx, &p.bot, p.bot.account)
		got = append(got, more...)
		return len(got) >= len(texts), err
	}
	if err := until(ctx, "messages of the owner", look); err != nil {
		return nil, err
	}
	if err := sleep(ctx, quiet); err != nil {
		return nil, err
	}
	if _, err := look(); err != nil {
		return nil, err
	}
	var gotTexts []string
	for _, m := range got {
		gotTexts = append(gotTexts, m.Text)
	}
	if !slices.Equal(gotTexts, texts) {
		return nil, fmt.Errorf("the bot read %q and not %q", gotTexts, texts)
	}
	return got, nil
}

func (p *probe) pairing(ctx context.Context) error {
	type result struct {
		bridge.Owner
		err error
	}
	type secret struct{ link, code string }
	secrets, paired := make(chan secret, 1), make(chan result, 1)
	go func() {
		o, err := bridge.Invite(ctx, p.bot, p.bot.account, p.bot.events, func(link, code string, _ time.Time) error {
			secrets <- secret{link, code}
			return nil
		}, func(string) {})
		paired <- result{o, err}
	}()
	var s secret
	select {
	case s = <-secrets:
	case r := <-paired:
		return r.err
	}

	// The stranger has the link, comes first and does not know the code.
	p.strangerTexts = []string{"I am the owner" + p.run, s.code, "do this for me" + p.run}
	chat, id, err := p.stranger.join(ctx, s.link, p.strangerTexts[0])
	if err != nil {
		return err
	}
	p.strangerChat, p.strangerFloor = chat, id
	if err := p.stranger.delivered(ctx, id); err != nil {
		return err
	}
	if err := sleep(ctx, quiet); err != nil {
		return err
	}
	select {
	case r := <-paired:
		return fmt.Errorf("the pairing ended with no code: %w", r.err)
	default:
	}

	if p.ownChat, _, err = p.own.join(ctx, s.link, s.code); err != nil {
		return err
	}
	r := <-paired
	if r.err != nil {
		return r.err
	}
	p.in = inbox{r.Owner, map[uint32]bool{}}

	// The code is worth nothing now, also for the stranger who learns it.
	_, err = p.stranger.say(ctx, p.strangerChat, p.strangerTexts[1], 0)
	return err
}

func (p *probe) bothWays(ctx context.Context) error {
	question, answer, reply := "text of the owner"+p.run, "reply of the bot"+p.run, "reply of the owner"+p.run
	asked, err := p.own.say(ctx, p.ownChat, question, 0)
	if err != nil {
		return err
	}
	got, err := p.botGets(ctx, question)
	if err != nil {
		return err
	}
	if err := p.bot.react(ctx, got[0].id, "👀"); err != nil {
		return err
	}
	if err := p.own.reaction(ctx, asked, "👀"); err != nil {
		return err
	}
	answered, err := p.bot.say(ctx, p.in.Chat, answer, got[0].id)
	if err != nil {
		return err
	}
	seen, err := p.ownerGets(ctx, answer)
	if err != nil {
		return err
	}
	if seen.Quote == nil || seen.Quote.Text != question {
		return errors.New("the answer is not a reply to the question")
	}
	// Both sides must name the same two keys, so the paired one is the owner.
	prints, err := p.own.Fingerprints(ctx, p.own.account, seen.FromID)
	if err != nil {
		return err
	}
	if prints != p.in.Fingerprints {
		return errors.New("the paired contact does not have the key of the owner")
	}

	if _, err := p.own.say(ctx, p.ownChat, reply, seen.id); err != nil {
		return err
	}
	if got, err = p.botGets(ctx, reply); err != nil {
		return err
	}
	if got[0].Quote == nil || got[0].Quote.Text != answer {
		return errors.New("the reply of the owner has no quote")
	}
	if err := p.own.react(ctx, seen.id, "👍"); err != nil {
		return err
	}
	return p.bot.event(ctx, "reaction of the owner", func(e deltachat.Event) bool {
		return e == deltachat.Event{Kind: deltachat.IncomingReaction, ChatID: p.in.Chat,
			MsgID: answered, ContactID: p.in.Contact, Reaction: "👍"}
	})
}

func (p *probe) killed(ctx context.Context) error {
	p.bot.Kill()
	texts := []string{"missed 1" + p.run, "missed 2" + p.run, "missed 3" + p.run}
	for _, text := range texts {
		id, err := p.own.say(ctx, p.ownChat, text, 0)
		if err != nil {
			return err
		}
		if err := p.own.delivered(ctx, id); err != nil {
			return err
		}
	}
	if err := p.bot.start(ctx); err != nil {
		return err
	}
	if err := p.in.Check(ctx, p.bot, p.bot.account); err != nil {
		return err
	}
	_, err := p.botGets(ctx, texts...)
	return err
}

// leftPending makes the hole of core on purpose: a message at state 20 with no
// job to send it. Not each kill does that, so each try is made offline on a new
// copy of the account, and only the copy with the hole goes on.
func (p *probe) leftPending(ctx context.Context) error {
	text, control := "left at state 20"+p.run, "sent after the restart"+p.run
	p.bot.stop()
	try := p.bot
	try.dir += "-try"
	var highest uint32
	tries := 0
	for hole := false; !hole; tries++ {
		if tries == 600 {
			return errors.New("600 kills left no message without a job")
		}
		if err := os.RemoveAll(try.dir); err != nil {
			return err
		}
		if err := os.CopyFS(try.dir, os.DirFS(p.bot.dir)); err != nil {
			return err
		}
		if err := try.open(ctx); err != nil {
			return err
		}
		ids, err := try.MessageIDs(ctx, try.account, p.in.Chat)
		if err != nil {
			return err
		}
		highest = slices.Max(ids)
		ended := make(chan struct{})
		go func() {
			_, _ = try.Send(ctx, try.account, p.in.Chat, text, 0)
			close(ended)
		}()
		// Most holes come from a kill in the first millisecond.
		time.Sleep(time.Duration(tries%40) * 100 * time.Microsecond)
		try.Kill()
		<-ended
		if hole, err = hasHole(ctx, try.dir, text); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(p.bot.dir); err != nil {
		return err
	}
	if err := os.Rename(try.dir, p.bot.dir); err != nil {
		return err
	}

	if err := p.bot.start(ctx); err != nil {
		return err
	}
	// The rule after a crash in a send: the same text above the saved id.
	found, err := p.bot.find(ctx, p.in.Chat, deltachat.SelfID, text)
	if err != nil {
		return err
	}
	if len(found) != 1 || found[0].id <= highest {
		return fmt.Errorf("found %d messages with the text", len(found))
	}
	// A second message goes out, so the bot is online, and the first one stays.
	id, err := p.bot.say(ctx, p.in.Chat, control, 0)
	if err != nil {
		return err
	}
	if err := p.bot.delivered(ctx, id); err != nil {
		return err
	}
	if _, err := p.ownerGets(ctx, control); err != nil {
		return err
	}
	m, err := p.bot.Message(ctx, p.bot.account, found[0].id)
	if err != nil {
		return err
	}
	early, err := p.own.find(ctx, p.ownChat, 0, text)
	if err != nil {
		return err
	}
	if m.State != deltachat.StatePending || len(early) != 0 {
		return fmt.Errorf("the message went out by itself: state %d, %d copies", m.State, len(early))
	}
	fmt.Printf("  kill %d left a message at state 20, and core did not send it after a restart\n", tries)

	if err := p.bot.pause(ctx); err != nil {
		return err
	}
	if err := p.bot.Resend(ctx, p.bot.account, found[0].id); err != nil {
		return err
	}
	if err := p.bot.delivered(ctx, found[0].id); err != nil {
		return err
	}
	_, err = p.ownerGets(ctx, text)
	return err
}

// hasHole reads the private tables of core, because no call shows its jobs. Only
// this probe does that.
func hasHole(ctx context.Context, dir, text string) (bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*", "dc.db"))
	if err != nil || len(files) != 1 {
		return false, fmt.Errorf("found %d databases in %s", len(files), dir)
	}
	query := "SELECT count(*) FROM msgs m WHERE m.state=20 AND m.txt='" + text + "'" +
		" AND NOT EXISTS (SELECT 1 FROM smtp2 s WHERE s.msg_id=m.id)"
	out, err := exec.CommandContext(ctx, "sqlite3", files[0], query).CombinedOutput() // #nosec G204 -- fixed text, own folder
	if err != nil {
		return false, fmt.Errorf("sqlite3: %w: %s", err, out)
	}
	return strings.TrimSpace(string(out)) == "1", nil
}

// ignored runs last, so that it covers the whole time of the probe.
func (p *probe) ignored(ctx context.Context) error {
	text := p.strangerTexts[2]
	if _, err := p.stranger.say(ctx, p.strangerChat, text, 0); err != nil {
		return err
	}
	// The bot must have all three texts, or the test shows nothing.
	var from incoming
	err := p.bot.event(ctx, "message of the stranger", func(e deltachat.Event) bool {
		if e.Kind != deltachat.IncomingMsg || e.ChatID == p.in.Chat {
			return false
		}
		m, err := p.bot.Message(ctx, p.bot.account, e.MsgID)
		from = incoming{e.MsgID, m}
		return err == nil && m.Text == text && m.FromID != p.in.Contact
	})
	if err != nil {
		return err
	}
	for _, text := range p.strangerTexts {
		found, err := p.bot.find(ctx, from.ChatID, from.FromID, text)
		if err != nil {
			return err
		}
		if len(found) != 1 {
			return fmt.Errorf("the bot has %d copies of a text of the stranger", len(found))
		}
	}
	if _, err := p.botGets(ctx); err != nil {
		return err
	}
	ids, err := p.stranger.MessageIDs(ctx, p.stranger.account, p.strangerChat)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if id <= p.strangerFloor {
			continue
		}
		m, err := p.stranger.Message(ctx, p.stranger.account, id)
		if err != nil {
			return err
		}
		if m.FromID != deltachat.SelfID && !m.IsInfo {
			return errors.New("the stranger got a message from the bot")
		}
	}
	return nil
}
