package bridge

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
	"github.com/cortexobscura/orca-bridges/peer/internal/delta"
	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
	"github.com/cortexobscura/orca-bridges/peer/internal/hint"
	"github.com/cortexobscura/orca-bridges/peer/internal/message"
)

const (
	groupName = "orca-peer"
	pairLook  = time.Second
	joinWait  = 10 * time.Second // for a join that began before a restart
	noteWait  = 3 * time.Second
)

// How says what the owner wants from Pair.
type How struct {
	Join  bool // join the group of the other side
	Fresh bool // forget the pairing that is there, and begin a new one
}

// Pair pairs the bot with the one of somebody else, in steps that are saved. After a
// restart it goes on where it was. It is also the way back after a block: the owner looks
// at the code again, and says yes again.
//
// Until the yes, no engine runs, so no job runs and nothing goes out for one.
func (f *Folder) Pair(ctx context.Context, t Terminal, how How) error {
	unlock, err := f.lock()
	if err != nil {
		return err
	}
	defer unlock()
	p, err := f.load()
	if err != nil {
		return err
	}
	if p.Owner == "" {
		return errNoOwner
	}
	if err := f.noRound(); err != nil {
		return err
	}
	was := f.blocked()
	if p.complete() && was.ID == "" && !how.Fresh {
		f.say("the bot is paired already. the code is %s", code(p.keys(), f.rounds))
		return nil
	}
	if p.complete() && how.Fresh {
		answer, err := t.Ask(ctx, "\nthis forgets the peer, and what waits for it. write yes to do that: ")
		if err != nil || !isYes(answer) {
			return errors.Join(err, errors.New("nothing was changed"))
		}
	}
	l, err := f.open(ctx, was.ID)
	if err != nil {
		return err
	}
	defer l.end()
	if err := f.prepare(ctx, l, &p, how); err != nil {
		return err
	}
	f.say("connecting to the relay")
	if err := l.online(ctx, func() { f.say("there is no connection to the relay yet") }); err != nil {
		return f.pairEnd(ctx, was, err)
	}
	if !p.complete() {
		if p.Role == makes {
			err = f.make(ctx, l, t, &p)
		} else {
			err = f.join(ctx, l, t, &p)
		}
		if err != nil {
			return f.pairEnd(ctx, was, err)
		}
	}
	return f.pairEnd(ctx, was, f.confirm(ctx, l, t, p, was))
}

// pairEnd says why a pairing ended, when only core or the program did.
func (f *Folder) pairEnd(ctx context.Context, was block, err error) error {
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return hint.Error("the pairing was stopped. run %s to go on", "pair")
	case f.blocked().ID != was.ID:
		return errBlocked
	}
	return err
}

// prepare works before core is online. It takes back what core still has for the peer of
// before, so that a block also counts for a message that waits for the network.
func (f *Folder) prepare(ctx context.Context, l *link, p *pairing, how How) error {
	if p.complete() {
		if err := l.takeBack(ctx, *p); err != nil {
			return err
		}
	}
	if how.Fresh {
		if p.Role == makes && p.Chat != 0 && !p.Closed {
			err := l.WithdrawGroup(ctx, l.account, p.Chat)
			// With no such group, there is no link to it.
			if _, gone := errors.AsType[*deltachat.RPCError](err); err != nil && !gone {
				return err
			}
		}
		*p = p.again()
		f.log.Info("the pairing begins again")
	}
	role := makes
	if how.Join {
		role = joins
	}
	switch {
	case p.complete():
		return nil
	case p.Role == "":
		p.Role = role
	case how.Join && p.Role == makes:
		return hint.Error("this side has begun to make a group. to join one, run %s", "pair -new -join")
	}
	return f.save(*p)
}

// takeBack deletes the own texts that the relay does not have yet. Core is not online, so
// nobody can take a message away that cannot be read, and it can be one of ours. So it is
// deleted too: here only, and the owner looks at the group and the code again anyway.
func (l *link) takeBack(ctx context.Context, p pairing) error {
	g, err := delta.Open(ctx, l, l.account, p.Chat, p.Self, nil)
	if err != nil {
		return err
	}
	ids, err := g.Messages(ctx, 0)
	if errors.Is(err, delta.ErrNoGroup) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, id := range ids {
		m, err := g.Message(ctx, id)
		unreadable := errors.Is(err, engine.ErrUnreadable)
		switch {
		case errors.Is(err, engine.ErrGone):
			continue
		case err != nil && !unreadable:
			return err
		case !unreadable && (m.Key != p.Self || m.Change || m.Out == engine.Delivered):
			continue
		}
		if err := l.Delete(ctx, l.account, uint32(id)); err != nil { // #nosec G115 -- it is from the list of core
			if unreadable {
				err = fmt.Errorf("%w: message %d: %w", errDamaged, id, err)
			}
			return err
		}
	}
	return nil
}

// errDamaged is the one case with no way back in this folder.
var errDamaged = errors.New("core can neither read nor delete a message. it can be an old one for the peer, so the bot does not go online any more. " +
	"make a new bot in another folder, with setup and another -dir, and pair it")

// make makes the group with its owner, and shows the link until the other bot is in.
func (f *Folder) make(ctx context.Context, l *link, t Terminal, p *pairing) (err error) {
	if p.Chat == 0 {
		// A crash before the save leaves a group that nobody else ever sees.
		if p.Chat, err = l.CreateGroup(ctx, l.account, groupName); err != nil {
			return err
		}
		f.point("made")
		if err := f.save(*p); err != nil {
			return err
		}
	}
	f.point("saved the group")
	if err := l.AddMember(ctx, l.account, p.Chat, p.Contact); err != nil {
		return err
	}
	f.point("added the owner")
	if !p.Closed {
		if err := f.invite(ctx, l, t, p); err != nil {
			return err
		}
	}
	f.say("a bot joined with the link, and the link does not work any more. waiting for its owner.\n"+
		"when the other side does not have the group, somebody else used the link: press ctrl-c, and run %s", hint.Command("pair", "-new"))
	members, err := l.wait(ctx, p.Chat, func(members []uint32) bool { return len(members) >= 4 })
	if err != nil {
		return err
	}
	return f.findPeer(ctx, l, p, members)
}

// invite shows the link, and withdraws it as soon as somebody is in. WithdrawGroup can run
// again after a crash, so the link never opens a second time.
func (f *Folder) invite(ctx context.Context, l *link, t Terminal, p *pairing) (err error) {
	members, err := l.Members(ctx, l.account, p.Chat)
	if err != nil {
		return err
	}
	if len(members) < 3 {
		text, err := l.GroupLink(ctx, l.account, p.Chat)
		if err != nil {
			return err
		}
		f.point("made the link")
		defer func() {
			if err != nil {
				// Also after a ctrl-c. After a kill, the next start goes on with the link.
				err = errors.Join(err, l.WithdrawGroup(context.WithoutCancel(ctx), l.account, p.Chat))
			}
			err = deltachat.Hide(err, text)
		}()
		if err = t.Show(fmt.Sprintf("\ninvite link of the group:\n%s\n\n"+
			"send it to the other owner over a way that you trust, and leave this program open.\n"+
			"it works for one bot.\n", text)); err != nil {
			return err
		}
		f.log.Info("the link of the group was shown")
		if _, err = l.wait(ctx, p.Chat, func(members []uint32) bool { return len(members) >= 3 }); err != nil {
			return err
		}
	}
	f.point("somebody joined")
	if err := l.WithdrawGroup(ctx, l.account, p.Chat); err != nil {
		return err
	}
	f.point("withdrew the link")
	p.Closed = true
	f.log.Info("the link of the group was withdrawn")
	return f.save(*p)
}

// wait looks at the members until they are enough.
func (l *link) wait(ctx context.Context, chat uint32, enough func([]uint32) bool) ([]uint32, error) {
	for {
		members, err := l.Members(ctx, l.account, chat)
		if err != nil || enough(members) {
			return members, err
		}
		if _, err := l.next(ctx, pairLook); err != nil {
			return nil, err
		}
	}
}

var errMembers = hint.Error("the group does not have exactly the two bots and their owners. "+
	"look at it in your app. when somebody else is in it, both sides begin again with %s", "pair -new")

// findPeer finds the other bot: the one that this account itself added, because it knew
// the secret of the link. If this is wrong for any reason, the codes are not the same.
func (f *Folder) findPeer(ctx context.Context, l *link, p *pairing, members []uint32) error {
	ids, err := l.MessageIDs(ctx, l.account, p.Chat)
	if err != nil {
		return err
	}
	var joined []uint32
	for _, id := range ids {
		m, err := l.Message(ctx, l.account, id)
		if err != nil && !delta.AboutOne(err) {
			return err
		}
		if err == nil && m.IsInfo && m.Kind == deltachat.MemberAdded && m.FromID == deltachat.SelfID && m.About != p.Contact &&
			slices.Contains(members, m.About) && !slices.Contains(joined, m.About) {
			joined = append(joined, m.About)
		}
	}
	if len(joined) != 1 {
		return errMembers
	}
	g, err := delta.Open(ctx, l, l.account, p.Chat, p.Self, nil)
	if err != nil {
		return err
	}
	if p.Peer, err = g.Key(ctx, joined[0]); err != nil {
		return err
	}
	return f.save(*p)
}

// join joins the group of the other side with its link, and adds the own owner.
func (f *Folder) join(ctx context.Context, l *link, t Terminal, p *pairing) error {
	in := func(members []uint32) bool { return slices.Contains(members, deltachat.SelfID) }
	waited := time.Time{} // no wait before the first link
	if p.Chat != 0 {
		waited = time.Now()
	}
	for {
		var members []uint32
		var err error
		if p.Chat != 0 {
			members, err = l.wait(ctx, p.Chat, func(members []uint32) bool { return in(members) || time.Since(waited) > joinWait })
		}
		if err != nil {
			return err
		}
		if in(members) {
			break
		}
		if p.Chat != 0 {
			f.say("the group did not answer yet. the other program must be open")
		}
		if err := f.ask(ctx, l, t, p); err != nil {
			return err
		}
		waited = time.Now()
	}
	if err := l.AddMember(ctx, l.account, p.Chat, p.Contact); err != nil {
		return err
	}
	f.point("added the owner")
	f.say("the bot is in the group. waiting for all four")
	_, err := l.wait(ctx, p.Chat, func(members []uint32) bool { return len(members) >= 4 })
	return err
}

// ask takes the link from the owner and opens it. The link is not saved, because it is a
// secret. To open it again does no harm.
func (f *Folder) ask(ctx context.Context, l *link, t Terminal, p *pairing) error {
	while, cancel := l.while(ctx)
	defer cancel()
	text, err := t.Ask(while, "\npaste the invite link of the other owner, or press enter to look again: ")
	if err != nil {
		return err
	}
	if text = strings.TrimSpace(text); text == "" {
		return nil
	}
	key, err := linkKey(text)
	if err != nil {
		f.say("%v", err)
		return nil
	}
	if key == p.Self {
		f.say("this is the link of your own bot")
		return nil
	}
	f.point("has the link")
	chat, err := l.Join(ctx, l.account, text)
	if err != nil {
		return deltachat.Hide(err, text)
	}
	f.point("opened the link")
	p.Chat, p.Peer = chat, key
	f.log.Info("the link of the other side was opened")
	return f.save(*p)
}

// see reads the four keys of now, and fails when they are not the ones that belong here.
func (f *Folder) see(ctx context.Context, l *link, p pairing) (engine.Keys, *delta.Group, error) {
	g, err := delta.Open(ctx, l, l.account, p.Chat, p.Self, nil)
	if err != nil {
		return engine.Keys{}, nil, err
	}
	members, err := g.Members(ctx)
	if err != nil {
		return engine.Keys{}, nil, err
	}
	other := ""
	for _, key := range members {
		if key != p.Self && key != p.Owner && key != p.Peer {
			other = key
		}
	}
	want := []string{p.Self, p.Owner, p.Peer, other}
	slices.Sort(want)
	slices.Sort(members)
	if other == "" || want[0] == "" || len(slices.Compact(slices.Clone(want))) != 4 || !slices.Equal(want, members) ||
		p.complete() && other != p.PeerOwner {
		return engine.Keys{}, nil, errMembers
	}
	p.PeerOwner = other
	return p.keys(), g, nil
}

// confirm shows the code. The yes counts only for the four keys in it, and only when they
// are still the four in the group.
func (f *Folder) confirm(ctx context.Context, l *link, t Terminal, p pairing, was block) error {
	// The last notes about the join can come some moments after the members. One that comes
	// after the yes is a stop.
	f.point("four")
	if err := l.quiet(ctx, p.Chat); err != nil {
		return err
	}
	keys, _, err := f.see(ctx, l, p)
	if err != nil {
		return err
	}
	shown := code(keys, f.rounds)
	if err := t.Show("\nboth owners see a code now:\n\n    " + shown + "\n\n" +
		"read it to each other, all of it, over the phone or side by side. not in this group.\n"); err != nil {
		return err
	}
	f.point("showed the code")
	number, err := anyGroup()
	if err != nil {
		return err
	}
	answer, err := f.answer(ctx, l, t, number)
	if err != nil {
		return err
	}
	switch {
	case strings.EqualFold(strings.TrimSpace(answer), "no"):
		if err := f.save(p.again()); err != nil {
			return err
		}
		f.log.Warn("the owner said no to the code")
		return errors.New("the bot forgot this pairing. somebody can be between you, or one of you has a pairing from before. " +
			"begin again on both sides, with a new link over another way")
	case strings.Join(strings.Fields(answer), "") != strings.Fields(shown)[number-1]:
		// A yes is not enough: it can be written before the code is there.
		return hint.Error("that is not this group of the code, so nothing was changed. run %s to see the code again", "pair")
	}
	now, g, err := f.see(ctx, l, p)
	if err != nil {
		return err
	}
	if now != keys {
		return errMembers
	}
	past, err := g.Past(ctx)
	if err != nil {
		return err
	}
	from, err := l.last(ctx, p)
	if err != nil {
		return err
	}
	p.ID = message.NewID()
	if err := engine.Begin(f.dir, p.ID, from, past); err != nil {
		return err
	}
	f.point("began")
	p.PeerOwner, p.Paired = keys.People[1], time.Now().UTC()
	if err := f.save(p); err != nil {
		return err
	}
	f.point("paired")
	if err := f.unblock(was); err != nil {
		return err
	}
	f.log.Info("paired", "code", shown)
	f.say("paired. next: write your job list, and then %s", hint.Command("run"))
	return nil
}

// anyGroup says which group of the code the owner writes, from 1 on. Who knows the code
// before, such as a peer from before, cannot know this.
func anyGroup() (int, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(codeGroups))
	if err != nil {
		return 0, err
	}
	return int(n.Int64()) + 1, nil
}

func isYes(answer string) bool { return strings.EqualFold(strings.TrimSpace(answer), "yes") }

// answer asks for one group of the code, and does not wait for it any more when core ends.
func (f *Folder) answer(ctx context.Context, l *link, t Terminal, number int) (string, error) {
	ctx, cancel := l.while(ctx)
	defer cancel()
	return t.Ask(ctx, fmt.Sprintf("when it is the same, write group %d of the %d, as the other owner reads it to you.\nwhen it is not, write no: ", number, codeGroups))
}

// while returns a context that also ends with core.
func (l *link) while(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		select {
		case <-l.Done():
			cancel(errEnded)
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(nil) }
}

// last is the last message before the pairing. In a new group these are only the notes: an
// order after them is from the peer that the owner just said yes to. After a block it is
// all that came until now.
func (l *link) last(ctx context.Context, p pairing) (uint64, error) {
	ids, err := l.MessageIDs(ctx, l.account, p.Chat)
	if err != nil {
		return 0, err
	}
	last := uint32(0)
	for _, id := range ids {
		if !p.complete() {
			m, err := l.Message(ctx, l.account, id)
			if err != nil && !delta.AboutOne(err) {
				return 0, err
			}
			// One that cannot be read counts as a note.
			if err == nil && !m.IsInfo {
				continue
			}
		}
		last = max(last, id)
	}
	return uint64(last), nil
}

// quiet waits until no message has come for some time.
func (l *link) quiet(ctx context.Context, chat uint32) error {
	count, since := -1, time.Now()
	for time.Since(since) < noteWait {
		ids, err := l.MessageIDs(ctx, l.account, chat)
		if err != nil {
			return err
		}
		if len(ids) != count {
			count, since = len(ids), time.Now()
		}
		if _, err := l.next(ctx, pairLook); err != nil {
			return err
		}
	}
	return nil
}

// Block stops everything from and to the peer. It only writes a file, so it works with no
// network and while the program hangs. The running program ends itself and core.
func (f *Folder) Block(ctx context.Context) error {
	id, err := f.setBlock()
	if err != nil {
		return fmt.Errorf("NOT blocked. end the program by hand: %w", err)
	}
	for begin := time.Now(); time.Since(begin) < blockWait; {
		unlock, err := f.lock()
		if err == nil {
			// A pair that ended just now can have removed this block together with the one
			// before. From here on, nobody else can.
			if f.blocked().ID != id {
				_, err = f.setBlock()
			}
			unlock()
			if err != nil {
				return fmt.Errorf("NOT blocked: %w", err)
			}
			f.log.Warn("the owner blocked the peer")
			f.say("blocked. nothing comes from the peer or goes to it, also after a restart.\nthe way back is %s", hint.Command("pair"))
			return nil
		}
		if !errors.Is(err, engine.ErrRunning) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(blockLook):
		}
	}
	return errors.New("the block is set, but another orca-peer still runs. end it by hand")
}

const blockWait = 15 * time.Second

// unblock removes the block that was there when the owner saw the code. A newer one stays.
func (f *Folder) unblock(was block) error {
	now := f.blocked()
	if now.ID != was.ID {
		return errBlocked
	}
	if now.ID == "" {
		return nil
	}
	f.point("unblocks")
	return os.Remove(f.in(blockedFile))
}
