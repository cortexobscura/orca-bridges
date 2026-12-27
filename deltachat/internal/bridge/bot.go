package bridge

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/kali-delta/internal/deltachat"
	"github.com/cortexobscura/kali-delta/internal/orca"
)

// What the bridge itself says to the owner.
const (
	sayOffline = "The bot is offline right now. Your messages wait, and it gets them when it is back."
	sayFault   = "I cannot reach the bot. Something is wrong with the bridge or with the chat of the bot in Orca. Your messages wait. Please look at kali-delta status and its log."
	sayRefused = "Orca did not take your message, so the bot does not have it. Please look at the log of kali-delta."
	sayUnknown = "I do not know if the bot got your message, and I will not send it again. If no answer comes, please ask again."
	sayMail    = "I cannot read the answers of the bot. Something is wrong with the bridge or with Orca. Please look at kali-delta status and its log."
	sayWaiting = "No answer yet. If it comes within a day, I will send it to you."
	sayTooLate = "No answer came within a day, and I do not wait for it any more. Please ask again."
	sayNothing = "The bot ended its turn without an answer."
	sayFailed  = "The turn of the bot failed before it answered. If an answer still comes within a day, I will send it to you. If you do not want to wait, please ask again."
	sayLost    = "The bot ended its turn, but I cannot read its answer from here. Please ask again."
)

const (
	// The mailbox has a title of its own, so that nobody takes it for the one of
	// another bridge on the same machine.
	mailboxTitle = "kali-delta mailbox"

	answerWait = 10 * time.Minute
	// Late answers are accepted for one day.
	lateAge = 24 * time.Hour
	maxLate = 20
	// So many answered questions are in memory, to notice another reply.
	maxAnswered = 100
	// Messages that come this close together are one thought, for longest at most.
	quiet   = 3 * time.Second
	longest = 15 * time.Second
	// The bot gets a hint about a message that is older than this.
	oldAge = 10 * time.Minute
	// One question has at most so much. The rest goes with the next one.
	maxMessages = 50
	maxChars    = 100_000

	mailWait  = 30 * time.Second
	lostWait  = 10 * time.Second
	makeWait  = time.Minute
	faultWait = 2 * time.Minute
	askMax    = 15 * time.Second
	idleWait  = time.Minute

	maxReactions = 20
	quoteChars   = 1000
)

// Orca is the part of the orca client that the bridge uses.
type Orca interface {
	CheckTerminal(ctx context.Context, terminal string) error
	CreateTerminal(ctx context.Context, workspace, title string) (string, error)
	Chats(ctx context.Context, bot string) ([]orca.Chat, error)
	Send(ctx context.Context, terminal, bot, chat, subject, body string) (orca.Sent, error)
	Wait(ctx context.Context, terminal string, wait time.Duration) ([]orca.Message, error)
	All(ctx context.Context, terminal string) ([]orca.Message, error)
	Turns(ctx context.Context, chat string, questions ...string) (map[string]orca.Turn, error)
}

// bot is what the bridge remembers about Orca. A restart may forget it.
type bot struct {
	asking, checking bool
	// ready is true after a first look at the mailbox and the chat.
	ready    bool
	askAfter time.Time
	askFails int
	// readFails counts the tries to read the waiting messages again.
	readFails int
	// refused has the waiting messages that core refuses to read, by their id, with
	// the time of the first refusal in a row.
	refused map[uint32]time.Time
	// idleAfter is the next look for Orca in an outage while no message waits.
	idleAfter time.Time
	// faultSince is the first of the failures in a row with another cause than an
	// Orca that does not run.
	faultSince time.Time
	// recheck makes the next mail check read old mail too. Mail can be marked as
	// read and lost: at a restart, after a failed check, or when an answer comes
	// before the id of its question.
	recheck bool
	// began is the start of this run, and mailRead is true after its first good
	// mail check.
	began      time.Time
	mailRead   bool
	checkAfter time.Time
	checkFails int
	// mailSince is the first of the failed mail checks in a row that have another
	// cause than an Orca that does not run.
	mailSince time.Time
	// answered has the newest questions that have their answer.
	answered []answered
	// away is true when the last mail check found no Orca. Then a message looks
	// for Orca also while a question is open.
	away bool
	// madeAt is the last try to make a mailbox, and makeErr its result. deadBox is a mailbox that Orca no
	// longer reads from.
	madeAt  time.Time
	makeErr error
	deadBox string
	// noticed has the questions with a notice of Orca, by their Orca id.
	noticed map[string]*look
	// unread has the questions with a lost mailbox whose chat does not work and
	// shows no good end of their turn. The time is of the first look.
	unread map[silent]time.Time
	// reacted counts the events for the reaction on a message, by its id. Only
	// the last one counts, and an earlier one can still read the message.
	reacted map[uint32]int
}

// isOffline reports whether err is Orca's own word that it does not run.
func isOffline(err error) bool {
	refused, ok := errors.AsType[*orca.Error](err)
	return ok && refused.Code == "runtime_unavailable"
}

// work starts the calls to Orca that the state asks for.
func (b *Bridge) work(ctx context.Context) {
	s, now := &b.state, b.now()
	// An outage must also end while nobody writes.
	idle := s.Outage != nil && len(s.Queue) == 0 && !now.Before(b.bot.idleAfter)
	if !b.bot.asking && !now.Before(b.bot.askAfter) && (!b.bot.ready || idle || (s.Open == nil || b.bot.away) && b.thoughtEnds(now) && b.upToDate(now)) {
		b.ask(ctx)
	}
	if !b.bot.checking && !now.Before(b.bot.checkAfter) && len(s.sent()) > 0 {
		b.readMail(ctx)
	}
	b.readChats(ctx)
}

// thoughtEnds reports whether a message waits and the owner has stopped to write.
func (b *Bridge) thoughtEnds(now time.Time) bool {
	q := b.state.Queue
	return len(q) > 0 && (now.Sub(q[len(q)-1].Got) >= quiet || now.Sub(q[0].Got) >= longest)
}

// mailbox returns the terminal that sends the next question, or "".
func (b *Bridge) mailbox() string {
	if s := b.state; s.Mailbox != "" && s.MailboxFor == b.folder.config.Terminal {
		return s.Mailbox
	}
	return b.folder.config.Terminal
}

// place is where the next question goes, and the mailbox it comes from.
type place struct {
	mailbox, chat string
	// tried is true when the bridge asked Orca for a new mailbox, and makeErr is
	// what Orca said.
	tried   bool
	makeErr error
}

// target prepares a check of the mailbox and the choice of the chat for the next
// question, which is never the bot's Home Chat. An idle look is one with no
// message, and makes no mailbox. The function it returns touches no state. Its place holds the mailbox to keep, also when it returns an error.
func (b *Bridge) target(ctx context.Context, idle bool) func() (place, error) {
	p, c := place{mailbox: b.mailbox()}, b.folder.config
	bot, chat := b.state.Bot, b.state.Chat
	mayMake, makeErr := c.Workspace != "" && b.now().Sub(b.bot.madeAt) >= makeWait, b.bot.makeErr
	return func() (place, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		err := error(orca.ErrClosed)
		if p.mailbox != "" {
			err = b.orca.CheckTerminal(ctx, p.mailbox)
		}
		if orca.Gone(err) && idle && c.Workspace != "" {
			err = nil // the next message makes one
		} else if orca.Gone(err) && mayMake {
			p.tried = true
			var made string
			if made, err = b.orca.CreateTerminal(ctx, c.Workspace, mailboxTitle); err == nil {
				p.mailbox = made
			}
			p.makeErr = err
		} else if orca.Gone(err) && makeErr != nil {
			err = makeErr // the last try says more than a mailbox that is not there
		}
		if err != nil {
			return p, err
		}
		chats, err := b.orca.Chats(ctx, c.Bot)
		if err != nil {
			return p, err
		}
		if c.Chat != orca.NewChat {
			p.chat = c.Chat
			return p, orca.CheckChat(p.chat, chats)
		}
		// Orca closes quiet chats by itself; then the bridge starts another one.
		p.chat = orca.NewChat
		if chat != "" && bot == c.Bot && orca.CheckChat(chat, chats) == nil {
			p.chat = chat
		}
		return p, nil
	}
}

// moved notes a new mailbox and reports whether there is one.
func (b *Bridge) moved(p place) bool {
	// An Orca that did not run says nothing about the next try.
	if p.tried && !isOffline(p.makeErr) {
		b.bot.madeAt, b.bot.makeErr = b.now(), p.makeErr
	}
	if p.mailbox == b.mailbox() {
		return false
	}
	b.log.Info("new mailbox terminal", "terminal", p.mailbox)
	b.state.Mailbox, b.state.MailboxFor = p.mailbox, b.folder.config.Terminal
	return true
}

// ask checks the target, reads the messages that wait again, and then sends all
// of them as one question. So it is the same after a restart, an outage, and a
// long turn of the bot.
func (b *Bridge) ask(ctx context.Context) {
	find := b.target(ctx, b.bot.ready && len(b.state.Queue) == 0)
	c, account, chat := b.core, b.account, b.state.Owner.Chat
	var queue []message
	if b.state.Open == nil && b.upToDate(b.now()) {
		queue = slices.Clone(b.state.Queue)
	}
	b.bot.asking = true
	b.start(func() func() error {
		p, err := find()
		var fates map[message]fate
		var unread error
		if err == nil && len(queue) > 0 {
			// This is the last step before the send, because the owner can take a
			// message back until then.
			fates, unread = reread(ctx, c, account, chat, queue)
		}
		return func() error {
			b.bot.asking = false
			s, now := &b.state, b.now()
			if no := b.refusals(fates, now); unread == nil {
				unread = no
			}
			changed := b.moved(p)
			if ctx.Err() == nil && err != nil {
				b.unreachable(err, now)
				return b.commit()
			}
			if ctx.Err() != nil {
				if changed {
					return b.commit()
				}
				return nil
			}
			if !b.bot.ready {
				b.log.Info("orca is ready")
			}
			b.bot.ready, b.bot.away = true, false
			if s.Open != nil || !b.thoughtEnds(now) {
				// A message that came during this look is sent soon, and its send
				// says if the outage ends.
				if (s.Open != nil || len(s.Queue) == 0) && b.reached() || changed {
					return b.commit()
				}
				return nil
			}
			if unread != nil {
				wait := min(backoff(b.bot.readFails), askMax)
				b.bot.readFails++
				b.bot.askAfter = now.Add(wait)
				b.log.Warn("the waiting messages could not be read again", "reason", reason(unread), "retry_in", wait)
			}
			// A message that came in the meantime was not looked at. The next try has
			// it too, but an owner who writes without a pause must not wait for ever.
			more := slices.ContainsFunc(s.Queue, func(m message) bool { return fates[m] == 0 })
			if unread != nil || len(fates) == 0 || more && now.Sub(s.Queue[0].Got) < longest ||
				b.core != c || !b.upToDate(now) { // core ended, or the machine slept
				if changed {
					return b.commit()
				}
				return nil
			}
			b.bot.readFails = 0
			b.takeBack(fates)
			checked := 0
			for checked < len(s.Queue) && fates[s.Queue[checked]] == kept {
				checked++
			}
			if checked == 0 {
				if len(s.Queue) == 0 {
					b.reached()
				}
				return b.commit()
			}
			// From here until the id is saved, the result of the send is unknown.
			q := s.take(now, checked)
			q.Mailbox = p.mailbox
			open := q
			s.Open = &open
			if err := b.commit(); err != nil {
				return err
			}
			if b.bot.deadBox == p.mailbox {
				b.bot.deadBox = "" // It is back.
			}
			b.sendQuestion(ctx, q, p)
			return nil
		}
	})
}

// reached ends an outage, and reports whether there was one. When a question
// waits, only its send proves that Orca works again.
func (b *Bridge) reached() bool {
	b.bot.askFails, b.bot.faultSince = 0, time.Time{}
	if b.state.Outage == nil {
		return false
	}
	b.log.Info("the bot can be reached again")
	b.state.Outage = nil
	return true
}

// take makes one question of the first messages that wait, at most limit.
func (s *state) take(now time.Time, limit int) question {
	n, chars := 0, 0
	for _, m := range s.Queue[:limit] {
		chars += utf8.RuneCountInString(m.Text)
		if n == maxMessages || n > 0 && chars > maxChars {
			break
		}
		n++
	}
	q := question{Reply: s.Queue[n-1].ID, Messages: slices.Clone(s.Queue[:n]), Reactions: s.Reactions, Sent: now}
	s.Queue, s.Reactions = slices.Clone(s.Queue[n:]), nil
	return q
}

// giveBack puts a question that surely did not reach the bot in the queue again.
// The open one has only the reactions that the owner did not change since.
func (s *state) giveBack(q question) {
	q.Reactions = s.Open.Reactions
	s.Open = nil
	s.Queue = append(q.Messages, s.Queue...)
	s.Reactions = append(q.Reactions, s.Reactions...)
}

// unreachable notes why the bot cannot be asked. The messages wait. The owner is
// told one time when Orca does not run, and one time when another error stays.
func (b *Bridge) unreachable(err error, now time.Time) {
	s := &b.state
	wait := min(backoff(b.bot.askFails), askMax)
	b.bot.askFails++
	b.bot.askAfter, b.bot.idleAfter = now.Add(wait), now.Add(idleWait)
	b.bot.ready = true
	if isOffline(err) {
		b.bot.faultSince = time.Time{}
	} else if b.bot.faultSince.IsZero() {
		b.bot.faultSince = now
	}
	if s.Outage == nil {
		s.Outage = &outage{Since: now}
	}
	if b.bot.askFails == 1 {
		b.log.Warn("the bot cannot be reached", "error", err)
	} else {
		b.log.Debug("the bot cannot be reached", "error", err)
	}
	if len(s.Queue) == 0 {
		return
	}
	last := s.Queue[len(s.Queue)-1].ID
	switch o := s.Outage; {
	case isOffline(err) && !o.Told:
		o.Told = true
		s.enqueue(last, now, sayOffline)
	case !isOffline(err) && !o.Warned && now.Sub(b.bot.faultSince) >= faultWait:
		o.Warned = true
		b.log.Error("the bot cannot be reached for some minutes", "error", err)
		s.enqueue(last, now, sayFault)
	}
}

func (b *Bridge) sendQuestion(ctx context.Context, q question, p place) {
	b.bot.asking = true
	body, id := questionBody(q, b.now()), b.folder.config.Bot
	b.start(func() func() error {
		// A stop of the bridge must not cut a send in the middle.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		sent, err := b.orca.Send(ctx, p.mailbox, id, p.chat, subject, body)
		return func() error {
			b.bot.asking = false
			s, now := &b.state, b.now()
			if err != nil {
				b.log.Error("a question was not sent", "message", q.Reply, "error", err)
				switch {
				case orca.NotSent(err) && isOffline(err):
					s.giveBack(q)
					b.unreachable(err, now)
				case orca.NotSent(err):
					b.reached()
					s.Open = nil
					s.enqueue(q.Reply, now, sayRefused)
				default:
					s.Open = nil
					s.enqueue(q.Reply, now, sayUnknown)
				}
				return b.commit()
			}
			// The wait for an answer starts when orca has the question.
			s.Open.ID, s.Open.Chat, s.Open.Sent = sent.ID, sent.Chat, now
			s.Open.Messages, s.Open.Reactions = nil, nil
			b.reached()
			s.Bot, s.Chat = id, sent.Chat
			b.bot.recheck, b.bot.checkAfter = true, now
			b.log.Info("question sent", "message", q.Reply, "question", sent.ID, "messages", len(q.Messages))
			return b.commit()
		}
	})
}

// readMail waits for mail to the present mailbox. Mail to a closed one never
// comes, so a question from there is lost: for it, readMail looks at the mail
// from before the end, and then at the chat itself.
func (b *Bridge) readMail(ctx context.Context) {
	box := b.mailbox()
	var lost []question
	var boxes []string
	wait := false
	for _, q := range b.state.sent() {
		if q.Mailbox == box && box != b.bot.deadBox {
			wait = true
			continue
		}
		lost = append(lost, q)
		if !slices.Contains(boxes, q.Mailbox) {
			boxes = append(boxes, q.Mailbox)
		}
	}
	b.bot.checking = true
	all := b.bot.recheck
	b.bot.recheck = false
	b.start(func() func() error {
		mail, ended, unread, lostErr := b.readLost(ctx, boxes, lost)
		var fresh []orca.Message
		var err error
		switch {
		case wait && all:
			fresh, err = b.orca.All(ctx, box)
		case wait:
			fresh, err = b.orca.Wait(ctx, box, mailWait)
		}
		return func() error {
			b.bot.checking = false
			now := b.now()
			switch {
			case orca.Gone(err):
				b.log.Warn("the mailbox terminal is gone", "terminal", box)
				b.bot.deadBox = box
			case err != nil:
				if err := b.mailFailed(ctx, err); err != nil {
					return err
				}
			case lostErr != nil && !wait:
				if err := b.mailFailed(ctx, lostErr); err != nil {
					return err
				}
			default:
				b.bot.checkFails, b.bot.away, b.bot.mailSince = 0, false, time.Time{}
				if lostErr != nil {
					b.log.Debug("a chat could not be read", "error", lostErr)
				} else if b.bot.mailRead = true; b.state.MailWarned {
					b.log.Info("the mail of the bot can be read again")
					b.state.MailWarned = false
					if err := b.commit(); err != nil {
						return err
					}
				}
				if !wait && b.state.Open != nil {
					b.bot.checkAfter = now.Add(5 * time.Second)
				} else if !wait {
					// Only late answers are missing, and that can take a day.
					b.bot.checkAfter = now.Add(time.Minute)
				} else if !all && len(fresh) == 0 {
					// A wait that ends at once must not make a busy loop.
					b.bot.checkAfter = now.Add(time.Second)
				}
			}
			for _, m := range append(mail, fresh...) {
				if err := b.answer(m); err != nil {
					return err
				}
			}
			for _, t := range ended {
				// An end with no text can also be a turn that just begins.
				q := b.state.find(t.q.ID)
				if q == nil || t.text == "" && now.Sub(t.q.Sent) < time.Minute {
					continue
				}
				if l := b.bot.noticed[t.q.ID]; l != nil && l.failed {
					continue // readChats tells the owner, and the text is not an answer.
				}
				if q.Ended {
					// No mail can come to its mailbox any more. The text can be
					// the rest of the turn that failed, so it is not sent.
					b.log.Warn("a late answer is not sent, because it is only in the chat", "message", q.Reply, "question", q.ID, "chars", utf8.RuneCountInString(t.text))
					b.state.settle(t.q.ID)
					if err := b.commit(); err != nil {
						return err
					}
					continue
				}
				if err := b.deliver(t.q, t.text, ""); err != nil {
					return err
				}
			}
			return b.loseAnswers(unread, now)
		}
	})
}

// silent is a question with a lost mailbox whose chat does not work. shown is
// true when the chat has the question, and Orca does not say that its turn ended
// well.
type silent struct {
	id    string
	shown bool
}

// loseAnswers ends the wait for an answer that nobody can read: no mail can come,
// and two looks with a pause found that the chat does not work. When the chat no
// longer shows the question, the newest text there can belong to another one, and
// the question is closed. When it does, the text can be the rest of a turn that
// failed. But a mailbox and a state can also be away for a moment, while Orca
// starts. So the pause is longer, and the question stays for a late answer.
func (b *Bridge) loseAnswers(ids []silent, now time.Time) error {
	maps.DeleteFunc(b.bot.unread, func(u silent, _ time.Time) bool { return !slices.Contains(ids, u) })
	for _, u := range ids {
		id, wait := u.id, 5*time.Second
		if u.shown {
			wait = faultWait
		}
		q := b.state.find(id)
		// A question that was just sent can still be on its way to the chat.
		if q == nil || now.Sub(q.Sent) < time.Minute || u.shown && q.Ended {
			continue
		}
		first, seen := b.bot.unread[u]
		if !seen {
			b.bot.unread[u] = now
		}
		if !seen || now.Sub(first) < wait {
			continue
		}
		delete(b.bot.unread, u)
		b.log.Warn("the answer cannot be read", "message", q.Reply, "question", id)
		if u.shown {
			if err := b.unanswered(*q, sayLost); err != nil {
				return err
			}
			continue
		}
		if !q.Ended {
			b.state.enqueue(q.Reply, now, sayLost)
		}
		b.state.settle(id)
		if err := b.commit(); err != nil {
			return err
		}
	}
	return nil
}

// turn is what the chat says about a question whose turn has ended.
type turn struct {
	q    question
	text string
}

// readLost looks for answers to questions whose mailbox is gone. One failure
// does not hide the other results, and one read that hangs leaves time for the
// others. It reads each chat one time, because most questions share one. unread
// has the ones whose chat does not work and shows no good end of their turn.
func (b *Bridge) readLost(ctx context.Context, boxes []string, lost []question) (mail []orca.Message, ended []turn, unread []silent, failed error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, box := range boxes {
		one, done := context.WithTimeout(ctx, lostWait)
		old, err := b.orca.All(one, box)
		done()
		mail = append(mail, old...)
		if err != nil && !orca.Gone(err) {
			failed = err
		}
	}
	var chats []string
	ids := map[string][]string{}
	for _, q := range lost {
		if ids[q.Chat] == nil {
			chats = append(chats, q.Chat)
		}
		ids[q.Chat] = append(ids[q.Chat], q.ID)
	}
	turns := map[string]orca.Turn{}
	for _, chat := range chats {
		one, done := context.WithTimeout(ctx, lostWait)
		found, err := b.orca.Turns(one, chat, ids[chat]...)
		done()
		if err != nil {
			failed = err
		}
		maps.Copy(turns, found)
	}
	for _, q := range lost {
		switch t, read := turns[q.ID]; {
		case t.Done:
			ended = append(ended, turn{q, t.Text})
		case read && !t.Working:
			unread = append(unread, silent{q.ID, t.Found})
		}
	}
	return mail, ended, unread, failed
}

// mailFailed plans the next mail check. When only this check fails, a question
// still goes to the bot and its answer never comes, so the owner is told one time.
func (b *Bridge) mailFailed(ctx context.Context, err error) error {
	b.bot.recheck = true
	known := b.bot.away
	b.bot.away = isOffline(err)
	if ctx.Err() != nil {
		return nil
	}
	wait := backoff(b.bot.checkFails)
	if b.bot.away {
		wait = min(wait, askMax) // as the look for Orca itself
	}
	b.bot.checkFails++
	b.bot.checkAfter = b.now().Add(wait)
	level := slog.LevelWarn
	if known && b.bot.away {
		level = slog.LevelDebug // one warning for each outage
	}
	b.log.Log(ctx, level, "mail check failed", "error", err, "retry_in", wait)
	s, now := &b.state, b.now()
	if b.bot.away {
		b.bot.mailSince = time.Time{}
		return nil
	}
	if b.bot.mailSince.IsZero() {
		b.bot.mailSince = now
	}
	// The owner does not wait for a question whose turn has ended.
	waiting := slices.DeleteFunc(s.sent(), func(q question) bool { return q.Ended })
	if s.MailWarned || len(waiting) == 0 || now.Sub(b.bot.mailSince) < faultWait {
		return nil
	}
	s.MailWarned = true
	b.log.Error("the mail of the bot cannot be read for some minutes", "error", err)
	newest := slices.MaxFunc(waiting, func(a, b question) int { return a.Sent.Compare(b.Sent) })
	s.enqueue(newest.Reply, now, sayMail)
	return b.commit()
}

// answer handles one mail. Only mail from the chat that got the question, with
// that question's id, counts, and Orca's notice about that question.
func (b *Bridge) answer(m orca.Message) error {
	q := b.state.find(m.ThreadID)
	if q != nil && orca.AnswerFor(m, q.ID, q.Chat) {
		return b.deliver(*q, m.Body, m.ID)
	}
	if q == nil && b.repeated(m) {
		return nil
	}
	if q == nil || !orca.NoticeFor(m, q.ID, q.Chat) {
		b.log.Debug("mail for no open question", "mail", m.ID)
		return nil
	}
	// Orca sends a notice one time, at the end of the turn that got the question.
	// When more questions come into a running turn, that is before the bot
	// answers, and the answer follows. So a notice never closes a question.
	if !q.Ended && b.bot.noticed[q.ID] == nil {
		failed := orca.TurnFailed(m)
		b.log.Info("orca says that a turn ended with no answer", "message", q.Reply, "question", q.ID, "failed", failed)
		b.bot.noticed[q.ID] = &look{failed: failed}
	}
	return nil
}

// answered is a question that has its answer. mail is the one that had it, or ""
// when the answer was read in the chat.
type answered struct {
	id, chat, mail string
	reply          uint32
	warned         bool
}

// repeated reports whether m is a reply to a question that has its answer. Only
// the first reply goes to the owner, so the log has one warning for each question
// with another one. The mail of the answer itself can be read again.
func (b *Bridge) repeated(m orca.Message) bool {
	for i := range b.bot.answered {
		a := &b.bot.answered[i]
		if !orca.AnswerFor(m, a.id, a.chat) {
			continue
		}
		if m.ID != a.mail && !a.warned {
			a.warned = true
			b.log.Warn("another reply to an answered question is not sent", "message", a.reply, "question", a.id, "mail", m.ID, "chars", utf8.RuneCountInString(m.Body))
		}
		return true
	}
	return false
}

// look is the state of the looks at a chat after a notice.
type look struct {
	next time.Time
	busy bool
	// idle is true when the last look found that the chat does not work.
	idle  bool
	fails int
	// failed is true when the notice says that the turn failed.
	failed bool
}

// readChats looks at the chat of each question that has a notice. The bot has
// ended when two looks, with a pause, find that it does not work: a next turn
// can begin between them, and an answer that is on its way arrives.
func (b *Bridge) readChats(ctx context.Context) {
	for id, l := range b.bot.noticed {
		q := b.state.find(id)
		if q == nil {
			delete(b.bot.noticed, id)
			continue
		}
		if l.busy || b.now().Before(l.next) {
			continue
		}
		l.busy = true
		chat := q.Chat
		b.start(func() func() error {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			turns, err := b.orca.Turns(ctx, chat, id)
			return func() error {
				l.busy = false
				q := b.state.find(id)
				if q == nil {
					return nil // The answer came.
				}
				t, wasIdle := turns[id], l.idle
				l.idle = err == nil && !t.Working
				if err != nil {
					wait := backoff(l.fails)
					l.fails++
					l.next = b.now().Add(wait)
					b.log.Warn("a chat could not be read", "question", id, "error", err, "retry_in", wait)
					return nil
				}
				l.fails, l.next = 0, b.now().Add(5*time.Second)
				if !l.idle || !wasIdle {
					return nil
				}
				delete(b.bot.noticed, id)
				if l.failed {
					// What the chat has is not finished, or an error of the model.
					return b.unanswered(*q, sayFailed)
				}
				if !t.Found {
					return b.unanswered(*q, sayLost)
				}
				// The bot may have answered in its chat and not by mail.
				if !isAnswer(t.Text) {
					return b.unanswered(*q, sayNothing)
				}
				return b.deliver(*q, t.Text, "")
			}
		})
	}
}

// unanswered notes that the bot ended its turn with no answer that the bridge can
// read. The question stays with the late ones, because one can still come.
func (b *Bridge) unanswered(q question, say string) error {
	s := &b.state
	s.settle(q.ID)
	q.Ended = true
	s.Late = append(s.Late, q)
	b.log.Info("the bot ended with no answer", "message", q.Reply, "question", q.ID)
	s.enqueue(q.Reply, b.now(), say)
	return b.commit()
}

// isAnswer reports whether a text of the bot gives the owner something, or is
// its word that it says nothing.
func isAnswer(text string) bool {
	return reaction(text) != "" || strings.TrimSpace(text) == silentForm || len(split(text)) > 0
}

// deliver closes a question and stores its answer in one save. mail is the id of
// the mail that had it, or "".
func (b *Bridge) deliver(q question, text, mail string) error {
	s, now := &b.state, b.now()
	b.bot.answered = append(b.bot.answered[max(0, len(b.bot.answered)-maxAnswered+1):], answered{id: q.ID, chat: q.Chat, mail: mail, reply: q.Reply})
	parts := split(text)
	if hasSecret(text) {
		b.log.Warn("a secret was removed from an answer", "message", q.Reply, "question", q.ID)
	}
	b.log.Info("answer", "message", q.Reply, "question", q.ID, "chars", utf8.RuneCountInString(text), "parts", len(parts), "seconds", int(now.Sub(q.Sent).Seconds()))
	s.settle(q.ID)
	switch emoji := reaction(text); {
	case emoji != "":
		s.react(q.Reply, now, emoji)
	case strings.TrimSpace(text) == silentForm:
	case len(parts) == 0 || strings.TrimSpace(text) == "NO_REPLY":
		s.enqueue(q.Reply, now, sayNothing)
	default:
		s.enqueue(q.Reply, now, parts...)
	}
	return b.commit()
}

// expire ends what takes too long: the wait for an answer, so that the next
// question can go, and the wait of a message for the bot.
func (b *Bridge) expire() error {
	s, now := &b.state, b.now()
	changed := b.expireQuestions(now)
	var old []uint32
	s.Queue = slices.DeleteFunc(s.Queue, func(m message) bool {
		tooOld := now.Sub(m.Got) > messageAge
		if tooOld {
			old = append(old, m.ID)
		}
		return tooOld
	})
	s.tooOld(old, now)
	if changed || len(old) > 0 {
		return b.commit()
	}
	return nil
}

// expireQuestions reports whether it changed the state. After a start, an answer
// can be there that came while the bridge was off. So nothing ends before the
// first good mail check and the looks at the chats that it asks for, or before 10
// minutes when that check keeps failing.
func (b *Bridge) expireQuestions(now time.Time) (changed bool) {
	if (!b.bot.mailRead || len(b.bot.noticed) > 0) && now.Sub(b.bot.began) < answerWait {
		return false
	}
	s := &b.state
	if q := s.Open; q != nil && q.ID != "" && now.Sub(q.Sent) > answerWait {
		b.log.Warn("no answer in time", "message", q.Reply, "question", q.ID)
		if now.Sub(q.Sent) > lateAge { // the bridge or the machine was off
			s.enqueue(q.Reply, now, sayTooLate)
		} else {
			s.enqueue(q.Reply, now, sayWaiting)
			s.Late = append(s.Late, *q)
		}
		s.Open = nil
		changed = true
	}
	n := len(s.Late)
	s.Late = slices.DeleteFunc(s.Late, func(q question) bool {
		tooOld := now.Sub(q.Sent) > lateAge
		if tooOld {
			b.log.Info("no answer came within a day, and none is accepted any more", "message", q.Reply, "question", q.ID)
		}
		return tooOld
	})
	for len(s.Late) > maxLate {
		b.log.Warn("too many questions wait for a late answer, so none is accepted for the oldest", "message", s.Late[0].Reply, "question", s.Late[0].ID)
		s.Late = slices.Delete(s.Late, 0, 1)
	}
	changed = changed || len(s.Late) != n
	if len(s.sent()) == 0 {
		// Nobody reads mail now, so nothing else ends the fault.
		b.bot.mailSince = time.Time{}
		changed = changed || s.MailWarned
		s.MailWarned = false
	}
	return changed
}

// begin brings the record of an earlier run to a safe point.
func (b *Bridge) begin() error {
	q := b.state.Open
	if q == nil || q.ID != "" {
		return nil
	}
	b.log.Warn("the result of an earlier send is unknown", "message", q.Reply)
	b.state.Open = nil
	b.state.enqueue(q.Reply, b.now(), sayUnknown)
	return b.commit()
}

// reacted keeps a reaction of the owner for the next message to the bot. It
// starts nothing. With no emoji it forgets the one before: the owner took it
// back, or the event for the new one follows.
func (b *Bridge) reacted(ctx context.Context, id uint32, emoji string) {
	c, account, owner := b.core, b.account, *b.state.Owner
	b.bot.reacted[id]++
	n := b.bot.reacted[id]
	b.start(func() func() error {
		var m deltachat.Message
		var err error
		if emoji != "" {
			m, err = c.Message(ctx, account, id)
		}
		return func() error {
			s := &b.state
			if b.bot.reacted[id] != n {
				return nil
			}
			if err != nil || m.ChatID != owner.Chat {
				emoji = ""
			}
			same := func(r ownerEmotion) bool { return r.ID == id }
			if s.Open != nil {
				// The question can come back when Orca ends during the send.
				s.Open.Reactions = slices.DeleteFunc(slices.Clone(s.Open.Reactions), same)
			}
			if emoji == "" && !slices.ContainsFunc(s.Reactions, same) {
				return nil
			}
			s.Reactions = slices.DeleteFunc(s.Reactions, same)
			if emoji != "" {
				s.Reactions = append(s.Reactions, ownerEmotion{id, begin(emoji, 40), begin(m.Text, 200), m.FromID != owner.Contact})
			}
			s.Reactions = s.Reactions[max(0, len(s.Reactions)-maxReactions):]
			return b.commit()
		}
	})
}

// begin returns the first characters of a text.
func begin(text string, limit int) string {
	if r := []rune(text); len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return text
}
