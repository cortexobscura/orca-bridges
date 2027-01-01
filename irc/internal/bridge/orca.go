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

// The side of Orca. Its rules are the ones of the other bridges.

const (
	sayOffline = "The bot is offline right now. Your messages wait, and it gets them when it is back."
	sayFault   = "I cannot reach the bot. Something is wrong with the bridge or with the chat of the bot in Orca. Your messages wait. Please look at kali-irc status and its log."
	sayRefused = "Orca did not take your question, so the bot does not have it. Please look at the log of kali-irc."
	sayUnknown = "I do not know if the bot got your question, and I will not send it again. If no answer comes, please ask again."
	sayWaiting = "No answer yet. If it comes within a day, I will send it to you."
	sayTooLate = "No answer came within a day, and I do not wait for it any more. Please ask again."
	sayNothing = "The bot ended its turn without an answer."
	sayFailed  = "The turn of the bot failed before it answered. If an answer still comes within a day, I will send it to you. If you do not want to wait, please ask again."
	sayUnread  = "The bot ended its turn, but I cannot read its answer from here. Please ask again."
	sayPushed  = "Too many of your questions wait for an answer. I do not wait for the answer to this one any more. Please ask again if you still need it."
)

const (
	mailboxTitle = "kali-irc mailbox"

	mailWait = 30 * time.Second
	// oldWait is how long a wait for mail of an earlier process can live on, with the
	// time that Orca's program needs. See oldWaits.
	oldWait  = mailWait + 15*time.Second
	lostWait = 10 * time.Second
	sendTime = time.Minute
	turnTime = 30 * time.Second
	// faultWait is the most time that the end of a question waits for a good look at
	// the mail, and how long a fault must stay before the owner hears of it.
	faultWait = 2 * time.Minute
	// askMax is the longest wait before the next look for an Orca that is away.
	askMax = 15 * time.Second
)

// Orca is the part of the orca client that the bridge uses.
type Orca interface {
	mailbox.Finder
	mailbox.Reader
	Send(ctx context.Context, terminal, bot, chat, subject, body string) (orca.Sent, error)
	Wait(ctx context.Context, terminal string, wait time.Duration) ([]orca.Message, error)
}

// bot is what the bridge remembers about Orca. A restart may forget it.
type bot struct {
	asking, checking     bool
	askAfter, checkAfter time.Time
	askFails, checkFails int
	// faultSince is the first of the failures in a row with another cause than an Orca
	// that does not run.
	faultSince time.Time
	// recheck makes the next mail check read old mail too. Mail can be marked as read
	// and lost: at a restart, after a failed check, or when an answer comes before the
	// id of its question.
	recheck bool
	// A bridge that was killed leaves its last wait for mail behind, and Orca gives new
	// mail to the oldest wait. After oldWaits none of them lives any more, and one check
	// reads the old mail again. Then it is zero.
	oldWaits time.Time
	// looked is when the last good check of all mail began. overdue is since when the
	// end of a question waits for one.
	looked, overdue time.Time
	// deadBox is a mailbox that Orca no longer reads from.
	deadBox string
	// noticed has the questions whose chat the bridge looks at after a notice of Orca,
	// by their Orca id. unread has those with a lost mailbox whose chat shows no answer.
	noticed  map[string]*notice
	unread   mailbox.Unread
	answered mailbox.Answered[int64]
}

// notice is a word of Orca that a turn has ended.
type notice struct {
	mailbox.Look
	since time.Time
}

func newBot() bot {
	return bot{recheck: true, oldWaits: time.Now().Add(oldWait), noticed: map[string]*notice{}, unread: mailbox.Unread{}}
}

// work starts the calls to Orca that the state asks for.
func (b *Bridge) work(ctx context.Context) error {
	s, now := b.store, time.Now()
	if !b.bot.asking && b.dropOld() {
		if err := b.save(); err != nil {
			return err
		}
	}
	switch {
	case len(s.Queue) == 0:
		if !b.bot.asking {
			s.Outage = nil // Nothing waits, so nobody hears of its end.
		}
	case s.Open != nil || b.bot.asking || now.Before(b.bot.askAfter):
	case s.Queue[0].Early:
		// The history can have an older question, and that one goes first.
	default:
		b.ask(ctx)
	}
	if !b.bot.checking && !now.Before(b.bot.checkAfter) && len(s.asked()) > 0 {
		b.readMail(ctx)
	}
	b.readChats(ctx)
	return nil
}

// dropOld takes the questions out of the queue that waited too long, and reports if
// there was any.
func (b *Bridge) dropOld() bool {
	s, n := b.store, len(b.store.Queue)
	s.Queue = slices.DeleteFunc(s.Queue, func(q question) bool {
		old := b.room.Now().Sub(q.At) > queueAge
		if old {
			b.saved(slog.LevelWarn, "a question waited too long and is not sent", "message", q.N)
			s.note(q.to(), q.N, sayOld)
		}
		return old
	})
	return len(s.Queue) != n
}

// ask finds the place for a question, and then sends the first one that waits.
func (b *Bridge) ask(ctx context.Context) {
	s, c := b.store, b.cfg
	t := mailbox.Target{
		Mailbox: s.Mailbox, Workspace: c.Workspace, Title: mailboxTitle, MayMake: true,
		Bot: c.Bot, Chat: c.Chat, LastBot: s.Bot, LastChat: s.Chat,
	}
	b.bot.asking = true
	b.start(func() func() error {
		p, err := t.Find(ctx, b.orca)
		return func() error {
			b.listen() // An older question can be there.
			b.dropOld()
			b.bot.asking = false
			if p.Mailbox != s.Mailbox {
				b.saved(slog.LevelInfo, "new mailbox terminal", "old", s.Mailbox, "new", p.Mailbox)
				s.Mailbox = p.Mailbox
			}
			switch {
			case ctx.Err() != nil: // The question waits for the next start.
				return b.save()
			case err != nil:
				b.unreachable(err)
				return b.save()
			case len(s.Queue) == 0:
				return b.save()
			case s.Queue[0].Early: // An older one came in between, and others can follow.
				return b.save()
			}
			// From here until the id is saved, the result of the send is unknown.
			open := s.Queue[0]
			open.Question = mailbox.Question{Sent: time.Now(), Mailbox: p.Mailbox}
			s.Queue, s.Open = slices.Clone(s.Queue[1:]), &open
			if err := b.save(); err != nil {
				return err
			}
			if b.bot.deadBox == p.Mailbox {
				b.bot.deadBox = "" // It is back.
			}
			b.send(ctx, open, p)
			return nil
		}
	})
}

func (b *Bridge) send(ctx context.Context, q question, p mailbox.Place) {
	b.bot.asking = true
	body := questionBody(q, b.room.Now())
	b.start(func() func() error {
		// A stop of the bridge must not cut a send in the middle.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendTime)
		defer cancel()
		sent, err := b.orca.Send(ctx, p.Mailbox, b.cfg.Bot, p.Chat, subject, body)
		return func() error {
			b.bot.asking = false
			s := b.store
			if err != nil {
				b.log.Error("a question was not sent", "message", q.N, "error", err)
				s.Open = nil
				switch {
				case orca.NotSent(err) && orca.NotRunning(err):
					q.Question = mailbox.Question{}
					s.Queue = slices.Insert(s.Queue, 0, q)
					b.unreachable(err)
				case orca.NotSent(err):
					b.reached()
					s.note(q.to(), q.N, sayRefused)
				default:
					s.note(q.to(), q.N, sayUnknown)
				}
				return b.save()
			}
			b.reached()
			b.saved(slog.LevelInfo, "question sent", "message", q.N, "question", sent.ID)
			s.Bot, s.Chat = b.cfg.Bot, sent.Chat
			// The wait for an answer starts when orca has the question.
			s.Open.ID, s.Open.Chat, s.Open.Sent, s.Open.Text = sent.ID, sent.Chat, time.Now(), ""
			b.bot.recheck, b.bot.checkAfter = true, time.Time{}
			return b.save()
		}
	})
}

// reached ends an outage.
func (b *Bridge) reached() {
	b.bot.askFails, b.bot.faultSince = 0, time.Time{}
	if b.store.Outage != nil {
		b.saved(slog.LevelInfo, "the bot can be reached again")
		b.store.Outage = nil
	}
}

// unreachable notes why the bot cannot be asked. The questions wait. Each owner with
// one is told one time when Orca does not run, and one time when another error stays.
func (b *Bridge) unreachable(err error) {
	s, now := b.store, time.Now()
	level := slog.LevelDebug // one warning for each outage
	if b.bot.askFails == 0 {
		level = slog.LevelWarn
	}
	b.log.Log(context.Background(), level, "the bot cannot be reached", "error", err)
	b.bot.askAfter = now.Add(min(b.backoff(b.bot.askFails), askMax))
	b.bot.askFails++
	if s.Outage == nil {
		s.Outage = &outage{Since: wall(now)}
	}
	told, say := &s.Outage.Told, sayOffline
	if orca.NotRunning(err) {
		b.bot.faultSince = time.Time{}
	} else {
		if b.bot.faultSince.IsZero() {
			b.bot.faultSince = now
		}
		if now.Sub(b.bot.faultSince) < b.faultWait {
			return
		}
		told, say = &s.Outage.Warned, sayFault
	}
	for _, q := range s.Queue {
		// Each place where an owner waits hears of it one time.
		who := strings.TrimSpace(q.Channel + " " + q.Owner)
		if !slices.Contains(*told, who) {
			*told = append(*told, who)
			s.note(q.to(), q.N, say)
		}
	}
}

// readMail waits for mail to the present mailbox. Mail to a closed one never comes,
// so for a question from there it looks at the mail from before the end, and then at
// the chat itself.
func (b *Bridge) readMail(ctx context.Context) {
	box := b.store.Mailbox
	var lost []question
	var boxes []string
	wait := false
	for _, q := range b.store.asked() {
		if q.Mailbox == box && box != b.bot.deadBox {
			wait = true
			continue
		}
		lost = append(lost, q)
		if !slices.Contains(boxes, q.Mailbox) {
			boxes = append(boxes, q.Mailbox)
		}
	}
	began, patience := time.Now(), b.mailWait
	if old := b.bot.oldWaits; !old.IsZero() {
		if left := old.Sub(began); left > 0 {
			patience = min(patience, max(left, b.tick))
		} else {
			b.bot.oldWaits, b.bot.recheck = time.Time{}, true
		}
	}
	all := b.bot.recheck || !b.bot.overdue.IsZero()
	b.bot.checking, b.bot.recheck = true, false
	b.start(func() func() error {
		var asked []mailbox.Asked
		for _, q := range lost {
			asked = append(asked, mailbox.Asked{ID: q.ID, Chat: q.Chat})
		}
		mail, turns, lostErr := mailbox.ReadLost(ctx, b.orca, lostWait, boxes, asked)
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
			switch {
			case orca.Gone(err):
				b.log.Warn("the mailbox terminal is gone", "terminal", box)
				b.bot.deadBox = box
			case err != nil:
				b.mailFailed(ctx, err)
			case lostErr != nil && !wait:
				b.mailFailed(ctx, lostErr)
			default:
				b.bot.checkFails = 0
				if lostErr == nil && (all || !wait) {
					b.bot.looked, b.bot.overdue = began, time.Time{}
				}
				switch {
				case b.bot.recheck: // A question was sent during this look.
				case !wait && b.store.Open != nil:
					b.bot.checkAfter = time.Now().Add(5 * b.tick)
				case !wait: // Only late answers are missing, and that can take a day.
					b.bot.checkAfter = time.Now().Add(60 * b.tick)
				default: // A wait that ends at once must not make a busy loop.
					b.bot.checkAfter = time.Now().Add(b.tick)
				}
			}
			for _, m := range append(mail, fresh...) {
				b.answer(m)
			}
			b.lostTurns(lost, turns)
			return b.save()
		}
	})
}

func (b *Bridge) mailFailed(ctx context.Context, err error) {
	b.bot.recheck = true
	if ctx.Err() != nil {
		return
	}
	wait := b.backoff(b.bot.checkFails)
	b.bot.checkFails++
	b.bot.checkAfter = time.Now().Add(wait)
	b.log.Warn("mail check failed", "error", err, "retry_in", wait)
}

// lostTurns handles the questions whose mailbox is gone, so that only their chat can
// have the answer.
func (b *Bridge) lostTurns(lost []question, turns map[string]orca.Turn) {
	var unread []string
	for _, q := range lost {
		t, read := turns[q.ID]
		switch now := b.store.find(q.ID); {
		// A question that was just sent can still be on its way to the chat.
		case now == nil || now.Ended || !read || t.Working || time.Since(q.Sent) < time.Minute:
		case t.Done && t.Text != "" && b.bot.noticed[q.ID] == nil:
			b.deliver(q, t.Text, "")
		default:
			unread = append(unread, q.ID)
		}
	}
	b.bot.unread.Keep(unread)
	for _, id := range unread {
		if b.bot.unread.Stays(id, time.Now(), b.faultWait) {
			b.unanswered(*b.store.find(id), sayUnread)
		}
	}
}

// answer handles one mail. Only mail from the chat that got the question, with that
// question's id, counts, and Orca's notice about that question.
func (b *Bridge) answer(m orca.Message) {
	q := b.store.find(m.ThreadID)
	switch {
	case q == nil:
		if n, _, warn := b.bot.answered.Repeated(m); warn {
			b.log.Warn("another reply to an answered question is not sent", "message", n, "question", m.ThreadID, "mail", m.ID)
		}
	case orca.AnswerFor(m, q.ID, q.Chat):
		b.deliver(*q, m.Body, m.ID)
	case orca.NoticeFor(m, q.ID, q.Chat) && !q.Ended && b.bot.noticed[q.ID] == nil:
		// Orca sends a notice at the end of the turn that got the question. When more
		// questions come into a running turn, the answer follows. So a notice never
		// closes a question.
		failed := orca.TurnFailedOrPaused(m)
		b.log.Info("orca says that a turn ended with no answer", "message", q.N, "question", q.ID, "failed", failed)
		b.bot.noticed[q.ID] = &notice{Look: mailbox.Look{Failed: failed}, since: time.Now()}
	}
}

// readChats looks at the chat of each question in noticed, until two looks find that
// the bot has ended.
func (b *Bridge) readChats(ctx context.Context) {
	for id, l := range b.bot.noticed {
		q := b.store.find(id)
		if q == nil || q.Ended {
			delete(b.bot.noticed, id)
			continue
		}
		if !l.Begin(time.Now()) {
			continue
		}
		chat := q.Chat
		b.start(func() func() error {
			ctx, cancel := context.WithTimeout(ctx, turnTime)
			defer cancel()
			turns, err := b.orca.Turns(ctx, chat, id)
			return func() error {
				t := turns[id]
				ended, retry := l.End(t, err, time.Now(), 5*b.tick, b.backoff)
				if err != nil {
					b.log.Warn("a chat could not be read", "question", id, "error", err, "retry_in", retry)
				}
				q := b.store.find(id)
				if q == nil || q.Ended || !ended { // Or the answer came.
					return nil
				}
				delete(b.bot.noticed, id)
				switch {
				case l.Failed: // What the chat has is not finished, or an error of the model.
					b.unanswered(*q, sayFailed)
				case !t.Found:
					b.unanswered(*q, sayUnread)
				case strings.TrimSpace(t.Text) == "":
					b.unanswered(*q, sayNothing)
				default: // The bot answered in its chat and not by mail.
					b.deliver(*q, t.Text, "")
				}
				return b.save()
			}
		})
	}
}

// unanswered notes that the bot gave no answer that the bridge can read. The question
// stays with the late ones, because one can still come.
func (b *Bridge) unanswered(q question, say string) {
	s := b.store
	s.settle(q.ID)
	q.Ended = true
	s.Late = append(s.Late, q)
	b.saved(slog.LevelInfo, "the bot ended with no answer", "message", q.N, "question", q.ID)
	s.note(q.to(), q.N, say)
}

// deliver closes a question and puts its answer in the outbox. The caller saves both
// in one write. mail is the id of the mail that had it, or "" when it is from the chat.
// The bot can work on after such a text, so one reply by mail can still follow it, see
// Noted.
func (b *Bridge) deliver(q question, text, mail string) {
	s := b.store
	print := bottext.Print(b.secrets, text)
	s.settle(q.ID)
	if mail == "" {
		// The bot can work on after its turn, and then reply. So the question stays for
		// the first reply by mail, and holds nothing up.
		late := q
		late.Ended, late.Noted = true, print
		s.Late = append(s.Late, late)
		delete(b.bot.noticed, q.ID)
	} else {
		b.bot.answered.Add(q.N, mail, mailbox.Asked{ID: q.ID, Chat: q.Chat})
		if q.Noted == print {
			b.saved(slog.LevelInfo, "a late reply is not sent, because the text from the chat was the same", "message", q.N, "question", q.ID)
			return
		}
	}
	if b.secrets.In(text) {
		b.log.Warn("a secret was removed from an answer", "message", q.N, "question", q.ID)
	}
	clear := answerText(b.secrets, text)
	b.saved(slog.LevelInfo, "answer", "message", q.N, "question", q.ID, "chars", utf8.RuneCountInString(text), "seconds", int(time.Since(q.Sent).Seconds()), "from_chat", mail == "")
	switch emoji := bottext.Reaction(text); {
	case strings.TrimSpace(text) == bottext.Silent:
	case emoji != "": // A text, because clients show reactions in different ways.
		s.say(q.to(), q.N, emoji)
	case clear == "" || strings.TrimSpace(text) == "NO_REPLY":
		if q.Noted == "" { // Else the owner has a text already.
			s.note(q.to(), q.N, sayNothing)
		}
	default:
		s.say(q.to(), q.N, clear)
	}
}

// tooOld reports whether the wait for an answer is over: it took longer than limit,
// and all mail was read after that, because an answer can be in the mailbox although
// no check brought it.
func (b *Bridge) tooOld(q question, limit time.Duration, now time.Time) bool {
	if now.Sub(q.Sent) <= limit {
		return false
	}
	if b.bot.looked.After(q.Sent.Add(limit)) {
		return true
	}
	if b.bot.overdue.IsZero() {
		b.bot.overdue = now
	}
	return now.Sub(b.bot.overdue) >= b.faultWait
}

// looksAtChat reports whether the chat of a question can still say soon what became of
// it. A chat that cannot be read must not keep the question open.
func (b *Bridge) looksAtChat(id string, now time.Time) bool {
	n := b.bot.noticed[id]
	return n != nil && now.Sub(n.since) < b.faultWait
}

// expireQuestions stops the wait for an answer that takes too long, and reports if
// there was one. The next question can go then, and a late answer still arrives.
func (b *Bridge) expireQuestions(now time.Time) (changed bool) {
	s := b.store
	if q := s.Open; q != nil && q.InOrca() && !b.looksAtChat(q.ID, now) && b.tooOld(*q, b.answerWait, now) {
		b.saved(slog.LevelWarn, "no answer in time", "message", q.N, "question", q.ID)
		s.Open, changed = nil, true
		if now.Sub(q.Sent) > mailbox.LateAge { // The bridge or the computer was off.
			s.note(q.to(), q.N, sayTooLate)
		} else {
			s.note(q.to(), q.N, sayWaiting)
			s.Late = append(s.Late, *q)
		}
	}
	end := func(q question, say string) {
		changed = true
		b.saved(slog.LevelWarn, "no answer to this question is accepted any more", "message", q.N, "question", q.ID)
		if !q.Ended {
			s.note(q.to(), q.N, say)
		}
	}
	s.Late = slices.DeleteFunc(s.Late, func(q question) bool {
		old := b.tooOld(q, mailbox.LateAge, now)
		if old {
			end(q, sayTooLate)
		}
		return old
	})
	for len(s.Late) > mailbox.MaxLate {
		// One that has a text from the chat waits for nothing, so it goes first.
		i := max(0, slices.IndexFunc(s.Late, func(q question) bool { return q.Noted != "" }))
		end(s.Late[i], sayPushed)
		s.Late = slices.Delete(s.Late, i, i+1)
	}
	return changed
}
