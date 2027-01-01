package bridge

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/core/bottext"
	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
)

// The side of Orca. Its rules are the ones of kali-delta, see bot.go there.

// What the bridge itself says to the owner about the bot.
const (
	sayOffline = "The bot is offline right now. Your messages wait, and it gets them when it is back."
	sayFault   = "I cannot reach the bot. Something is wrong with the bridge or with the chat of the bot in Orca. Your messages wait. Please look at kali-matrix status and its log."
	sayRefused = "Orca did not take your message, so the bot does not have it. Please look at the log of kali-matrix."
	sayUnknown = "I do not know if the bot got your message, and I will not send it again. If no answer comes, please ask again."
	sayMail    = "I cannot read the answers of the bot. Something is wrong with the bridge or with Orca. Please look at kali-matrix status and its log."
	sayWaiting = "No answer yet. If it comes within a day, I will send it to you."
	sayTooLate = "No answer came within a day, and I do not wait for it any more. Please ask again."
	sayNothing = "The bot ended its turn without an answer."
	sayFailed  = "The turn of the bot failed before it answered. If an answer still comes within a day, I will send it to you. If you do not want to wait, please ask again."
	sayNoRead  = "The bot ended its turn, but I cannot read its answer from here. Please ask again."
	sayPushed  = "Too many of your questions wait for an answer. I do not wait for the answer to this one any more. Please ask again if you still need it."
)

const (
	// The mailbox has a title of its own, so that nobody takes it for the one of
	// another bridge on the same machine.
	mailboxTitle = "kali-matrix mailbox"

	answerWait = mailbox.AnswerWait
	lateAge    = mailbox.LateAge
	maxLate    = mailbox.MaxLate
	// The bot gets a hint about a message that is older than this.
	oldAge = 10 * time.Minute
	// One question has at most so much. The rest goes with the next one.
	maxMessages = 50
	maxChars    = 100_000

	mailWait = 30 * time.Second
	// oldWait is how long a wait for mail of an earlier process can live on, with the
	// time that Orca's program needs. See oldWaits.
	oldWait   = mailWait + 15*time.Second
	lostWait  = 10 * time.Second
	makeWait  = time.Minute
	faultWait = 2 * time.Minute
	// A question goes out only so long after the look at its mailbox and its chat, and
	// the sync that follows it. That sync can take long, and does not count.
	askMax   = 15 * time.Second
	sendTime = time.Minute
	turnTime = 30 * time.Second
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
	askAfter         time.Time
	askFails         int
	// place is where the next question goes, from the last look. placeAt is when the
	// sync after that look had ended, or zero before that.
	place   *mailbox.Place
	placeAt time.Time
	// faultSince is the first of the failures in a row with another cause than an
	// Orca that does not run.
	faultSince time.Time
	// recheck makes the next mail check read old mail too. Mail can be marked as
	// read and lost: at a restart, after a failed check, or when an answer comes
	// before the id of its question.
	recheck bool
	// A bridge that was killed leaves its last wait for mail behind, and Orca gives
	// new mail to the oldest wait. After oldWaits none of them lives any more, and one
	// check reads the old mail again. Then it is zero.
	oldWaits time.Time
	// looked is when the last good check of all mail began. overdue is since when the
	// end of a question waits for one.
	looked, overdue time.Time
	// began is the start of this run, and mailRead is true after its first good
	// mail check.
	began      time.Time
	mailRead   bool
	checkAfter time.Time
	checkFails int
	// mailSince is the first of the failed mail checks in a row that have another
	// cause than an Orca that does not run.
	mailSince time.Time
	answered  mailbox.Answered[string]
	// away is true when the last mail check found no Orca. Then a message looks
	// for Orca also while a question is open.
	away bool
	// madeAt is the last try to make a mailbox, and makeErr its result. deadBox is
	// a mailbox that Orca no longer reads from.
	madeAt  time.Time
	makeErr error
	deadBox string
	// noticed has the questions with a notice of Orca, by their Orca id.
	noticed map[string]*mailbox.Look
	// unread has the questions with a lost mailbox whose chat does not work and
	// shows no good end of their turn.
	unread mailbox.Unread
}

func newBot(now time.Time) bot {
	return bot{recheck: true, began: now, oldWaits: now.Add(oldWait), noticed: map[string]*mailbox.Look{}, unread: mailbox.Unread{}}
}

// wakeUp is after a sleep of the machine. All waits are over, and a fault that began
// before it proves nothing.
func (o *bot) wakeUp(now time.Time) {
	o.askAfter, o.checkAfter, o.place = now, now, nil
	o.mailSince, o.faultSince, o.overdue = time.Time{}, time.Time{}, time.Time{}
}

// work starts the calls to Orca that the state asks for.
func (b *Bridge) work(ctx context.Context) error {
	list, err := b.next(b.now())
	if err != nil {
		return err
	}
	s, now := &b.state, b.now()
	switch {
	case b.bot.place == nil:
	case b.bot.placeAt.IsZero():
		b.bot.placeAt = now
	case now.Sub(b.bot.placeAt).Abs() > askMax:
		b.bot.place = nil
	}
	switch {
	case len(s.Queue) == 0 && s.Outage != nil && !b.bot.asking:
		// nothing waits, so nobody hears of its end.
		s.Outage, b.changed = nil, true
	case len(list) == 0 || b.bot.asking || s.Open != nil && !b.bot.away:
	case now.Before(b.bot.askAfter):
		b.at(b.bot.askAfter)
	case s.Open == nil && b.bot.place != nil:
		// since the look there was one more sync, which can have taken a message back.
		if err = b.sendQuestion(ctx, list, *b.bot.place); err != nil {
			return err
		}
	default:
		b.findPlace(ctx)
	}
	switch {
	case b.bot.checking || len(s.asked()) == 0:
	case now.Before(b.bot.checkAfter):
		b.at(b.bot.checkAfter)
	default:
		b.readMail(ctx)
	}
	b.readChats(ctx)
	return nil
}

// mailbox returns the terminal that sends the next question, or "".
func (b *Bridge) mailbox() string {
	if s := b.state; s.Mailbox != "" && s.MailboxFor == b.folder.config.Terminal {
		return s.Mailbox
	}
	return b.folder.config.Terminal
}

// findPlace checks the mailbox and chooses the chat for the next question.
func (b *Bridge) findPlace(ctx context.Context) {
	c := b.folder.config
	t := mailbox.Target{
		Mailbox: b.mailbox(), Workspace: c.Workspace, Title: mailboxTitle,
		MayMake: c.Workspace != "" && b.now().Sub(b.bot.madeAt) >= makeWait, MakeErr: b.bot.makeErr,
		Bot: c.OrcaBot, Chat: c.Chat, LastBot: b.state.Bot, LastChat: b.state.Chat,
	}
	b.bot.asking = true
	b.start(func() func() error {
		p, err := t.Find(ctx, b.orca)
		return func() error {
			b.bot.asking = false
			now := b.now()
			// an Orca that did not run says nothing about the next try.
			if p.Tried && !orca.NotRunning(p.MakeErr) {
				b.bot.madeAt, b.bot.makeErr = now, p.MakeErr
			}
			if p.Mailbox != b.mailbox() {
				b.log.Info("new mailbox terminal", "terminal", p.Mailbox)
				b.state.Mailbox, b.state.MailboxFor, b.changed = p.Mailbox, c.Terminal, true
			}
			switch {
			case ctx.Err() != nil:
			case err != nil:
				b.unreachable(err, now)
			case b.state.Open != nil:
				b.bot.away = false
				b.reached()
			default:
				b.bot.away = false
				b.bot.place, b.bot.placeAt = &p, time.Time{}
			}
			return b.commit()
		}
	})
}

// reached ends an outage. When a question waits, only its send proves that Orca
// works again.
func (b *Bridge) reached() {
	b.bot.askFails, b.bot.faultSince = 0, time.Time{}
	if b.state.Outage != nil {
		b.log.Info("the bot can be reached again")
		b.state.Outage, b.changed = nil, true
	}
}

// unreachable notes why the bot cannot be asked. The messages wait. The owner is
// told one time when Orca does not run, and one time when another error stays.
func (b *Bridge) unreachable(err error, now time.Time) {
	s := &b.state
	b.bot.askAfter = now.Add(min(backoff(b.bot.askFails), askMax))
	b.bot.askFails++
	if orca.NotRunning(err) {
		b.bot.faultSince = time.Time{}
	} else if b.bot.faultSince.IsZero() {
		b.bot.faultSince = now
	}
	if s.Outage == nil {
		s.Outage, b.changed = &outage{Since: now}, true
	}
	level := slog.LevelDebug // one warning for each outage
	if b.bot.askFails == 1 {
		level = slog.LevelWarn
	}
	b.log.Log(context.Background(), level, "the bot cannot be reached", "error", err)
	if len(s.Queue) == 0 {
		return
	}
	last := s.Queue[len(s.Queue)-1].Event
	switch o := s.Outage; {
	case orca.NotRunning(err) && !o.Told:
		o.Told, b.changed = true, true
		s.tell(last, now, sayOffline)
	case !orca.NotRunning(err) && !o.Warned && now.Sub(b.bot.faultSince) >= faultWait:
		o.Warned, b.changed = true, true
		b.log.Error("the bot cannot be reached for some minutes", "error", err)
		s.tell(last, now, sayFault)
	}
}

// open makes one question of the first messages that wait.
func (s *state) open(list []message, now time.Time, box string) {
	n, chars := 0, 0
	for _, m := range list {
		chars += utf8.RuneCountInString(m.Text)
		if n == maxMessages || n > 0 && chars > maxChars {
			break
		}
		n++
	}
	s.Open = &question{Question: mailbox.Question{Sent: now, Mailbox: box}, Reply: list[n-1].Event, Messages: slices.Clone(list[:n])}
	s.Queue = slices.Clone(s.Queue[n:])
}

// giveBack puts a question that surely did not reach the bot in the queue again.
func (s *state) giveBack() {
	s.Queue = append(s.Open.Messages, s.Queue...)
	s.Open = nil
}

// sendQuestion gives the messages to the bot. From the save here until the one with
// the id, nobody knows if the bot has them. So after a kill between the two they are
// not sent again, see begin.
func (b *Bridge) sendQuestion(ctx context.Context, list []message, p mailbox.Place) error {
	s, now := &b.state, b.now()
	s.open(list, now, p.Mailbox)
	b.changed = true
	if err := b.commit(); err != nil {
		return err
	}
	b.bot.asking, b.bot.place = true, nil
	if b.bot.deadBox == p.Mailbox {
		b.bot.deadBox = "" // it is back
	}
	body, id, n := questionBody(s.Open.Messages, now), b.folder.config.OrcaBot, len(s.Open.Messages)
	b.start(func() func() error {
		// a stop of the bridge must not cut a send in the middle.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendTime)
		defer cancel()
		sent, err := b.orca.Send(ctx, p.Mailbox, id, p.Chat, subject, body)
		b.folder.step("asked")
		return func() error {
			b.bot.asking, b.changed = false, true
			s, now := &b.state, b.now()
			q := s.Open
			if err != nil {
				b.log.Error("a question was not sent", "message", q.Reply, "error", err)
				switch {
				case orca.NotSent(err) && orca.NotRunning(err):
					s.giveBack()
					b.unreachable(err, now)
				case orca.NotSent(err):
					b.reached()
					s.Open = nil
					s.note(q.Reply, now, sayRefused)
				default:
					s.Open = nil
					s.note(q.Reply, now, sayUnknown)
				}
				return b.commit()
			}
			// the wait for an answer starts when orca has the question.
			q.ID, q.Chat, q.Sent, q.Messages = sent.ID, sent.Chat, now, nil
			b.reached()
			s.Bot, s.Chat = id, sent.Chat
			b.bot.recheck, b.bot.checkAfter = true, now
			b.log.Info("question sent", "message", q.Reply, "question", sent.ID, "messages", n)
			return b.commit()
		}
	})
	return nil
}

// begin brings the record of an earlier run to a safe point.
func (b *Bridge) begin() error {
	q := b.state.Open
	if q == nil || q.InOrca() {
		return nil
	}
	b.log.Warn("the result of an earlier send is unknown", "message", q.Reply)
	b.state.Open, b.changed = nil, true
	b.state.note(q.Reply, b.now(), sayUnknown)
	return b.commit()
}

// readMail waits for mail to the present mailbox. Mail to a closed one never
// comes, so a question from there is lost: for it, readMail looks at the mail from
// before the end, and then at the chat itself.
func (b *Bridge) readMail(ctx context.Context) {
	box := b.mailbox()
	var lost []question
	var boxes []string
	wait := false
	for _, q := range b.state.asked() {
		if q.Mailbox == box && box != b.bot.deadBox {
			wait = true
			continue
		}
		lost = append(lost, q)
		if !slices.Contains(boxes, q.Mailbox) {
			boxes = append(boxes, q.Mailbox)
		}
	}
	begin, patience := b.now(), mailWait
	if old := b.bot.oldWaits; !old.IsZero() {
		if left := old.Sub(begin); left > 0 {
			patience = min(patience, max(left, time.Second))
		} else {
			b.bot.oldWaits, b.bot.recheck = time.Time{}, true
		}
	}
	all := b.bot.recheck
	b.bot.checking, b.bot.recheck = true, false
	b.start(func() func() error {
		mail, ended, unread, lostErr := b.readLost(ctx, boxes, lost)
		var fresh []orca.Message
		var err error
		switch {
		case wait && all:
			fresh, err = b.orca.All(ctx, box)
		case wait:
			fresh, err = b.orca.Wait(ctx, box, patience)
		}
		return func() error {
			b.bot.checking = false
			now := b.now()
			switch {
			case orca.Gone(err):
				b.log.Warn("the mailbox terminal is gone", "terminal", box)
				b.bot.deadBox = box
			case err != nil:
				b.mailFailed(ctx, err)
			case lostErr != nil && !wait:
				b.mailFailed(ctx, lostErr)
			default:
				b.mailWorks(now, wait, all, lostErr)
				if lostErr == nil && (all || !wait) {
					b.bot.looked, b.bot.overdue = begin, time.Time{}
				}
			}
			for _, m := range append(mail, fresh...) {
				b.answer(m)
			}
			for _, t := range ended {
				b.endedTurn(t, now)
			}
			b.loseAnswers(unread, now)
			return b.commit()
		}
	})
}

// mailWorks plans the next mail check after a good one. A wait that ends at once
// must not make a busy loop, also when it gives the same mail each time.
func (b *Bridge) mailWorks(now time.Time, wait, all bool, lostErr error) {
	b.bot.checkFails, b.bot.away, b.bot.mailSince = 0, false, time.Time{}
	if lostErr != nil {
		b.log.Debug("a chat could not be read", "error", lostErr)
	} else if b.bot.mailRead = true; b.state.MailWarned {
		b.log.Info("the mail of the bot can be read again")
		b.state.MailWarned, b.changed = false, true
	}
	switch {
	case !wait && b.state.Open != nil:
		b.bot.checkAfter = now.Add(5 * time.Second)
	case !wait: // only late answers are missing, and that can take a day.
		b.bot.checkAfter = now.Add(time.Minute)
	case !all, lostErr != nil: // a look at all mail that was not good can come again at once
		b.bot.checkAfter = now.Add(time.Second)
	}
}

// turn is what the chat says about a question whose turn has ended.
type turn struct {
	q    question
	text string
}

// endedTurn handles the end of a turn whose mail cannot come any more.
func (b *Bridge) endedTurn(t turn, now time.Time) {
	// an end with no text can also be a turn that just begins.
	q := b.state.find(t.q.ID)
	if q == nil || t.text == "" && now.Sub(t.q.Sent) < time.Minute {
		return
	}
	if l := b.bot.noticed[t.q.ID]; l != nil && l.Failed {
		return // readChats tells the owner, and the text is not an answer.
	}
	if q.Ended {
		// the text can be the rest of the turn that failed, so it is not sent. the
		// owner knows that the turn ended.
		if q.Noted != bottext.Print(b.secrets, t.text) {
			b.log.Warn("a late answer is not sent, because it is only in the chat", "message", q.Reply, "question", q.ID, "chars", utf8.RuneCountInString(t.text))
		}
		b.state.done(t.q.ID)
		b.changed = true
		return
	}
	b.deliver(t.q, t.text, "")
}

// loseAnswers tells the owner that nobody can read an answer: no mail can come, and
// for some minutes the chat does not work and shows no good end of the turn. Its
// newest text can be the rest of a turn that failed. When the chat does not show
// the question, that text can belong to another one. That is no sign of an end,
// because a long turn pushes its own question out. A mailbox and a state can also
// be away for a moment, while Orca starts. So the question stays for a late answer.
func (b *Bridge) loseAnswers(ids []string, now time.Time) {
	b.bot.unread.Keep(ids)
	for _, id := range ids {
		q := b.state.find(id)
		// a question that was just sent can still be on its way to the chat. the
		// owner knows already about one whose turn has ended.
		if q == nil || now.Sub(q.Sent) < time.Minute || q.Ended || !b.bot.unread.Stays(id, now, faultWait) {
			continue
		}
		b.log.Warn("the answer cannot be read", "message", q.Reply, "question", id)
		b.unanswered(*q, sayNoRead)
	}
}

// readLost looks for answers to questions whose mailbox is gone. unread has the
// ids whose chat does not work and shows no good end of their turn.
func (b *Bridge) readLost(ctx context.Context, boxes []string, lost []question) (mail []orca.Message, ended []turn, unread []string, failed error) {
	var asked []mailbox.Asked
	for _, q := range lost {
		asked = append(asked, mailbox.Asked{ID: q.ID, Chat: q.Chat})
	}
	mail, turns, failed := mailbox.ReadLost(ctx, b.orca, lostWait, boxes, asked)
	for _, q := range lost {
		switch t, read := turns[q.ID]; {
		case t.Done:
			ended = append(ended, turn{q, t.Text})
		case read && !t.Working:
			unread = append(unread, q.ID)
		}
	}
	return mail, ended, unread, failed
}

// mailFailed plans the next mail check. When only this check fails, a question
// still goes to the bot and its answer never comes, so the owner is told one time.
func (b *Bridge) mailFailed(ctx context.Context, err error) {
	b.bot.recheck = true
	known := b.bot.away
	b.bot.away = orca.NotRunning(err)
	if ctx.Err() != nil {
		return
	}
	s, now := &b.state, b.now()
	wait := backoff(b.bot.checkFails)
	if b.bot.away {
		wait = min(wait, askMax) // as the look for orca itself
	}
	b.bot.checkFails++
	b.bot.checkAfter = now.Add(wait)
	level := slog.LevelWarn
	if known && b.bot.away {
		level = slog.LevelDebug // one warning for each outage
	}
	b.log.Log(ctx, level, "mail check failed", "error", err, "retry_in", wait)
	if b.bot.away {
		b.bot.mailSince = time.Time{}
		return
	}
	if b.bot.mailSince.IsZero() {
		b.bot.mailSince = now
	}
	// the owner does not wait for a question whose turn has ended.
	waiting := slices.DeleteFunc(s.asked(), func(q question) bool { return q.Ended })
	if s.MailWarned || len(waiting) == 0 || now.Sub(b.bot.mailSince) < faultWait {
		return
	}
	s.MailWarned, b.changed = true, true
	b.log.Error("the mail of the bot cannot be read for some minutes", "error", err)
	newest := slices.MaxFunc(waiting, func(a, b question) int { return a.Sent.Compare(b.Sent) })
	s.tell(newest.Reply, now, sayMail)
}

// answer handles one mail. Only mail from the chat that got the question, with
// that question's id, counts, and Orca's notice about that question.
func (b *Bridge) answer(m orca.Message) {
	q := b.state.find(m.ThreadID)
	if q == nil {
		// only the first reply goes to the owner, and the log has one warning for each
		// question with another one.
		reply, repeated, warn := b.bot.answered.Repeated(m)
		if warn {
			b.log.Warn("another reply to an answered question is not sent", "message", reply, "question", m.ThreadID, "mail", m.ID, "chars", utf8.RuneCountInString(m.Body))
		}
		if !repeated {
			b.log.Debug("mail for no open question", "mail", m.ID)
		}
		return
	}
	switch {
	case orca.AnswerFor(m, q.ID, q.Chat):
		b.deliver(*q, m.Body, m.ID)
	case !orca.NoticeFor(m, q.ID, q.Chat):
		b.log.Debug("mail for no open question", "mail", m.ID)
	case !q.Ended && b.bot.noticed[q.ID] == nil:
		// Orca sends a notice one time, at the end of the turn that got the question.
		// when more questions come into a running turn, that is before the bot answers,
		// and the answer follows. so a notice never closes a question.
		failed := orca.TurnFailedOrPaused(m) // the owner hears of a usage limit too
		b.log.Info("orca says that a turn ended with no answer", "message", q.Reply, "question", q.ID, "failed", failed)
		b.bot.noticed[q.ID] = &mailbox.Look{Failed: failed}
	}
}

// lookGap is the time between two looks at a chat, see mailbox.Look.
const lookGap = 5 * time.Second

// readChats looks at the chat of each question that has a notice, until two looks
// find that the bot has ended.
func (b *Bridge) readChats(ctx context.Context) {
	for id, l := range b.bot.noticed {
		q := b.state.find(id)
		if q == nil || q.Ended {
			delete(b.bot.noticed, id)
			continue
		}
		if !l.Begin(b.now()) {
			b.at(b.now().Add(lookGap))
			continue
		}
		chat := q.Chat
		b.start(func() func() error {
			ctx, cancel := context.WithTimeout(ctx, turnTime)
			defer cancel()
			turns, err := b.orca.Turns(ctx, chat, id)
			return func() error {
				ended, retry := l.End(turns[id], err, b.now(), lookGap, backoff)
				q := b.state.find(id)
				if err != nil && ctx.Err() == nil {
					b.log.Warn("a chat could not be read", "question", id, "error", err, "retry_in", retry)
				}
				if q == nil || q.Ended || !ended { // or the answer came
					return nil
				}
				delete(b.bot.noticed, id)
				switch t := turns[id]; {
				case l.Failed: // what the chat has is not finished, or an error of the model
					b.unanswered(*q, sayFailed)
				case !t.Found:
					b.unanswered(*q, sayNoRead)
				case !b.isAnswer(t.Text):
					b.unanswered(*q, sayNothing)
				default: // the bot answered in its chat and not by mail
					b.deliver(*q, t.Text, "")
				}
				return b.commit()
			}
		})
	}
}

// unanswered notes that the bot ended its turn with no answer that the bridge can
// read. The question stays with the late ones, because one can still come.
func (b *Bridge) unanswered(q question, say string) {
	s := &b.state
	s.done(q.ID)
	q.Ended = true
	s.Late = append(s.Late, q)
	b.changed = true
	b.log.Info("the bot ended with no answer", "message", q.Reply, "question", q.ID)
	s.note(q.Reply, b.now(), say)
}

// isAnswer reports whether a text of the bot gives the owner something, or is
// its word that it says nothing.
func (b *Bridge) isAnswer(text string) bool {
	return bottext.Reaction(text) != "" || strings.TrimSpace(text) == silentForm || len(split(b.secrets, text)) > 0
}

// deliver closes a question and puts its answer into the outbox. The caller saves
// both in one write, so a kill leaves the question or the answer, and never none.
// mail is the id of the mail that had it, or "" when it is from the chat. The bot can
// work on after such a text, so one reply by mail can still follow it, see Noted.
func (b *Bridge) deliver(q question, text, mail string) {
	s, now := &b.state, b.now()
	parts, print := split(b.secrets, text), bottext.Print(b.secrets, text)
	s.done(q.ID)
	b.changed = true
	if mail == "" {
		// The bot can work on after its turn, and then reply. So the question stays for
		// the first reply by mail, and holds nothing up.
		late := q
		late.Ended, late.Noted = true, print
		s.Late = append(s.Late, late)
		delete(b.bot.noticed, q.ID)
	} else {
		b.bot.answered.Add(q.Reply, mail, mailbox.Asked{ID: q.ID, Chat: q.Chat})
		if q.Noted == print {
			b.log.Info("a late reply is not sent, because the text from the chat was the same", "message", q.Reply, "question", q.ID)
			return
		}
	}
	if b.secrets.In(text) {
		b.log.Warn("a secret was removed from an answer", "message", q.Reply, "question", q.ID)
	}
	b.log.Info("answer", "message", q.Reply, "question", q.ID, "chars", utf8.RuneCountInString(text), "parts", len(parts), "seconds", int(now.Sub(q.Sent).Seconds()), "from_chat", mail == "")
	switch emoji := bottext.Reaction(text); {
	case emoji != "":
		// a text and no reaction, because the homeserver can read a reaction.
		s.answer(q.Reply, now, emoji)
	case strings.TrimSpace(text) == silentForm:
	case len(parts) == 0 || strings.TrimSpace(text) == "NO_REPLY":
		if q.Noted == "" { // else the owner has a text already
			s.note(q.Reply, now, sayNothing)
		}
	default:
		s.answer(q.Reply, now, parts...)
	}
}

// lookedSince reports whether the mail was read, all of it, after this time. If not,
// it asks for that. The end of a question waits for it, because an answer can be in
// the mailbox although no check brought it, but not longer than faultWait.
func (b *Bridge) lookedSince(due, now time.Time) bool {
	if b.bot.looked.After(due) {
		return true
	}
	if b.bot.overdue.IsZero() {
		b.bot.overdue = now
	}
	if now.Sub(b.bot.overdue) >= faultWait {
		return true
	}
	b.bot.recheck = true
	b.at(b.bot.overdue.Add(faultWait))
	return false
}

// expireQuestions ends the wait for an answer, so that the next question can go.
// After a start, an answer can be there that came while the bridge was off. So
// nothing ends before the first good mail check and the looks at the chats that it
// asks for, or before 10 minutes when that check keeps failing.
func (b *Bridge) expireQuestions(now time.Time) {
	if (!b.bot.mailRead || len(b.bot.noticed) > 0) && now.Sub(b.bot.began) < answerWait {
		return
	}
	s := &b.state
	if q := s.Open; q != nil && q.InOrca() {
		if now.Sub(q.Sent) <= answerWait {
			b.at(q.Sent.Add(answerWait + time.Second))
		} else if b.lookedSince(q.Sent.Add(answerWait), now) {
			b.log.Warn("no answer in time", "message", q.Reply, "question", q.ID)
			if now.Sub(q.Sent) > lateAge { // the bridge or the machine was off
				s.note(q.Reply, now, sayTooLate)
			} else {
				s.note(q.Reply, now, sayWaiting)
				s.Late = append(s.Late, *q)
			}
			s.Open, b.changed = nil, true
		}
	}
	s.Late = slices.DeleteFunc(s.Late, func(q question) bool {
		if now.Sub(q.Sent) <= lateAge || !b.lookedSince(q.Sent.Add(lateAge), now) {
			return false
		}
		b.changed = true
		b.log.Info("a day is over, and no answer to this question is accepted any more", "message", q.Reply, "question", q.ID)
		if !q.Ended {
			s.note(q.Reply, now, sayTooLate)
		}
		return true
	})
	for len(s.Late) > maxLate {
		// one that has a text from the chat waits for nothing, so it goes first.
		i := max(0, slices.IndexFunc(s.Late, func(q question) bool { return q.Noted != "" }))
		q := s.Late[i]
		b.log.Warn("too many questions wait for a late answer, so none is accepted for this one", "message", q.Reply, "question", q.ID)
		if !q.Ended {
			s.note(q.Reply, now, sayPushed)
		}
		s.Late, b.changed = slices.Delete(s.Late, i, i+1), true
	}
	if len(s.asked()) == 0 {
		// nobody reads mail now, so nothing else ends the fault.
		b.bot.mailSince = time.Time{}
		if s.MailWarned {
			s.MailWarned, b.changed = false, true
		}
	}
}
