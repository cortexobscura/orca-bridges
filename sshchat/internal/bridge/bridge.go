package bridge

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/core/bottext"
	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/sshchat/internal/room"
)

// What the bridge itself says in the room.
const (
	sayBusy    = "I am busy. Please ask again later."
	sayOffline = "I am offline: the bot cannot be reached right now, and it did not get your question. Please ask again later."
	sayRefused = "I could not give your question to the bot. My owner must look at the log of the bridge."
	sayUnknown = "I do not know if the bot got your question, and I will not send it again. If no answer comes, please ask again."
	sayExpired = "Your question waited too long and was not sent. Please ask again."
	sayWaiting = "No answer yet. I will write it here if it comes within a day."
	sayNothing = "The bot ended its turn without an answer."
	sayUnread  = "The bot ended its turn, but I cannot read its answer from here. Please ask again."
	sayFailed  = "The bot could not answer, because its turn failed. Please ask again."
	sayPart    = "I do not know if my last answer arrived in full, and I will not send it again. All of it is in the chat in Orca."
	sayNoPost  = "The server did not take my last answer. It is in the chat in Orca."
)

const (
	maxQueue = 4
	// With so many lines that wait for the room, a refusal is only in the log.
	maxBusy = 8
	// A question that waits for longer is not sent, because it can be an order that
	// is no longer right. An answer waits for the room for a day.
	queueAge  = time.Hour
	answerAge = 24 * time.Hour
	// How often one line is written again after the server rejected it.
	maxRejects = 5

	mailWait = 30 * time.Second
	// oldWait is how long a wait for mail of an earlier process can live on, with the
	// time that Orca's program needs. See oldWaits.
	oldWait  = mailWait + 15*time.Second
	lostWait = 10 * time.Second
	sendTime = time.Minute
	turnTime = 30 * time.Second
	// faultWait is the most time that the end of a question waits for a good look at
	// the mail.
	faultWait = 2 * time.Minute
)

// Orca is the part of the orca client that the bridge uses.
type Orca interface {
	mailbox.Finder
	mailbox.Reader
	Send(ctx context.Context, terminal, bot, chat, subject, body string) (orca.Sent, error)
	Wait(ctx context.Context, terminal string, wait time.Duration) ([]orca.Message, error)
}

// Room is the part of the room that the bridge uses.
type Room interface {
	Run(ctx context.Context) error
	Heard() <-chan room.Said
	Ready() bool
	Post(ctx context.Context, text string) error
}

// Stop is an error that a new start cannot repair, so a service must not try.
type Stop struct{ error }

// Unwrap gives the cause.
func (s Stop) Unwrap() error { return s.error }

// Bridge connects one room and one bot. Run owns all of its state; every other
// goroutine makes one outside call and hands the result back.
type Bridge struct {
	cfg   Config
	room  Room
	orca  Orca
	log   *slog.Logger
	store *store

	// Timing, which tests make short.
	mailWait, tick, retryMin, answerWait time.Duration

	results chan func() error
	dead    chan struct{}
	calls   sync.WaitGroup
	pending int

	asking, posting, checking bool
	postAfter, checkAfter     time.Time
	checkFails, rejects       int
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
	noticed  map[string]*mailbox.Look
	unread   mailbox.Unread
	answered mailbox.Answered[int64]
}

// New prepares a bridge from a checked configuration.
func New(c Config, key room.Key, log *slog.Logger) *Bridge {
	r := room.New(room.Config{Server: c.Server, HostKey: c.hostKey, Key: key, Name: c.Name, Owners: c.owners,
		For: func(text string) bool { return addressed(text, c.Name) }}, log)
	return newBridge(c, r, orca.New(c.OrcaBin), log)
}

func newBridge(c Config, r Room, o Orca, log *slog.Logger) *Bridge {
	return &Bridge{cfg: c, room: r, orca: o, log: log,
		mailWait: mailWait, tick: time.Second, retryMin: time.Second, answerWait: mailbox.AnswerWait,
		results: make(chan func() error), dead: make(chan struct{}),
		recheck: true, oldWaits: time.Now().Add(oldWait), noticed: map[string]*mailbox.Look{}, unread: mailbox.Unread{}}
}

// start makes one outside call in a goroutine. Run applies what it returns.
func (b *Bridge) start(call func() func() error) {
	b.pending++
	b.calls.Go(func() {
		apply := call()
		select {
		case b.results <- apply:
		case <-b.dead:
		}
	})
}

func (b *Bridge) backoff(fails int) time.Duration {
	return min(b.retryMin<<min(fails, 16), time.Minute)
}

// Run works until ctx ends or an error needs the operator.
func (b *Bridge) Run(ctx context.Context) error {
	s, err := openStore(b.cfg)
	if err != nil {
		return err
	}
	b.store = s
	defer s.close()
	ctx, cancel := context.WithCancel(ctx)
	defer b.calls.Wait()
	defer close(b.dead)
	defer cancel()

	if err = b.begin(); err != nil {
		return err
	}
	b.log.Info("bridge started", "server", b.cfg.Server, "name", b.cfg.Name, "owners", len(b.cfg.owners))
	ended := make(chan error, 1)
	b.calls.Go(func() { ended <- b.room.Run(ctx) })
	tick := time.NewTicker(b.tick)
	defer tick.Stop()
	for {
		if err = b.launch(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return b.drain()
		case err = <-ended:
			if err == nil {
				continue // ctx has ended.
			}
			cancel()
			return errors.Join(Stop{err}, b.drain())
		case said := <-b.room.Heard():
			err = b.hear(said)
		case apply := <-b.results:
			b.pending--
			err = apply()
		case <-tick.C:
			err = b.expire()
		}
		if err != nil {
			return err
		}
	}
}

// drain lets calls that already started end, and keeps their results.
func (b *Bridge) drain() error {
	var failed error
	for b.pending > 0 {
		apply := <-b.results
		b.pending--
		if failed == nil {
			failed = apply()
		}
	}
	return failed
}

// begin brings the state of an earlier run to a safe point. A send that may have
// happened is never repeated.
func (b *Bridge) begin() error {
	s := b.store
	if len(s.Outbox) > 0 && s.Outbox[0].Trying {
		b.lost(sayPart)
	}
	if q := s.Open; q != nil && !q.InOrca() {
		b.log.Warn("the result of an earlier send is unknown", "message", q.N)
		s.Open = nil
		s.say(q.N, sayUnknown)
	}
	return s.save()
}

// hear takes a new public line of an owner.
func (b *Bridge) hear(said room.Said) error {
	s, text := b.store, said.Text
	if !addressed(text, b.cfg.Name) {
		b.log.Debug("a line of an owner is not for the bridge")
		return nil
	}
	if !said.Fresh(time.Now()) {
		b.log.Warn("a line of an owner is dropped, because it waited in the bridge and can be old")
		return nil
	}
	s.Last++
	if len(s.Queue) >= maxQueue {
		b.log.Warn("too many questions wait, and one is refused", "message", s.Last)
		if len(s.Outbox) < maxBusy {
			s.say(s.Last, sayBusy)
		}
		return s.save()
	}
	s.Queue = append(s.Queue, question{N: s.Last, Text: strings.TrimSpace(text), At: wall(time.Now())})
	b.log.Info("question accepted", "message", s.Last, "chars", utf8.RuneCountInString(text))
	return s.save()
}

// launch starts the calls that the state asks for, one of each kind at a time.
func (b *Bridge) launch(ctx context.Context) error {
	s, now := b.store, time.Now()
	if ctx.Err() != nil {
		return nil
	}
	if !b.posting && len(s.Outbox) > 0 && !now.Before(b.postAfter) && b.room.Ready() {
		if err := b.post(ctx); err != nil {
			return err
		}
	}
	if s.Open == nil && !b.asking && len(s.Queue) > 0 {
		b.ask(ctx, s.Queue[0])
	}
	if !b.checking && !now.Before(b.checkAfter) && len(s.asked()) > 0 {
		b.readMail(ctx)
	}
	b.readChats(ctx)
	return nil
}

// post writes the first line that waits. The state says first that the line can be
// on its way, so that a crash does not repeat it.
func (b *Bridge) post(ctx context.Context) error {
	a := &b.store.Outbox[0]
	a.Trying = true
	if err := b.store.save(); err != nil {
		return err
	}
	n, text := a.N, a.Parts[0]
	b.posting = true
	b.start(func() func() error {
		err := b.room.Post(ctx, text)
		return func() error {
			b.posting = false
			a := &b.store.Outbox[0]
			a.Trying = false
			switch {
			case err == nil:
				b.log.Info("posted", "message", n, "bytes", len(text))
				b.rejects = 0
				if a.Parts = a.Parts[1:]; len(a.Parts) == 0 {
					b.store.Outbox = b.store.Outbox[1:]
				}
			case errors.Is(err, room.ErrNotSent):
				b.log.Debug("a line was not sent, and waits", "message", n, "error", err)
				b.postAfter = time.Now().Add(b.retryMin)
			case errors.Is(err, room.ErrRejected) && b.rejects < maxRejects:
				b.rejects++
				b.postAfter = time.Now().Add(b.backoff(b.rejects))
			case errors.Is(err, room.ErrRejected):
				b.lost(sayNoPost)
			default:
				b.log.Warn("the connection ended while a line was on its way", "message", n, "error", err)
				b.lost(sayPart)
			}
			return b.store.save()
		}
	})
	return nil
}

// lost drops the first answer, and says so in the room. The caller saves the state.
func (b *Bridge) lost(say string) {
	s := b.store
	a := s.Outbox[0]
	b.rejects = 0
	b.log.Error("an answer is dropped, and not sent again; it is in the chat in orca", "message", a.N, "lines_left", len(a.Parts), "note", a.Note)
	s.Outbox = s.Outbox[1:]
	if !a.Note {
		s.Outbox = slices.Insert(s.Outbox, 0, answer{N: a.N, Parts: []string{say}, At: wall(time.Now()), Note: true})
	}
}

// ask finds the place for a question, and then sends it.
func (b *Bridge) ask(ctx context.Context, q question) {
	s, c := b.store, b.cfg
	t := mailbox.Target{
		Mailbox: s.Mailbox, Workspace: c.Workspace, Title: "kali-sshchat mailbox", MayMake: true,
		Bot: c.Bot, Chat: c.Chat, LastBot: s.Bot, LastChat: s.Chat,
	}
	b.asking = true
	b.start(func() func() error {
		p, err := t.Find(ctx, b.orca)
		return func() error {
			b.asking = false
			if p.Mailbox != s.Mailbox {
				b.log.Info("new mailbox terminal", "old", s.Mailbox, "new", p.Mailbox)
				s.Mailbox = p.Mailbox
			}
			if ctx.Err() != nil {
				return s.save() // The question waits for the next start.
			}
			s.Queue = s.Queue[1:]
			switch {
			case time.Since(q.At) > queueAge:
				s.say(q.N, sayExpired)
				return s.save()
			case err != nil:
				b.log.Error("the bot cannot be reached", "message", q.N, "error", err)
				s.say(q.N, refusal(err))
				return s.save()
			}
			// From here until the id is saved, the result of the send is unknown.
			open := q
			open.Text = ""
			open.Question = mailbox.Question{Sent: time.Now(), Mailbox: p.Mailbox}
			s.Open = &open
			if err := s.save(); err != nil {
				return err
			}
			if b.deadBox == p.Mailbox {
				b.deadBox = "" // It is back.
			}
			b.send(q, p)
			return nil
		}
	})
}

// refusal is what the room hears when a question surely did not reach the bot.
func refusal(err error) string {
	if orca.NotRunning(err) {
		return sayOffline
	}
	return sayRefused
}

func (b *Bridge) send(q question, p mailbox.Place) {
	b.asking = true
	b.start(func() func() error {
		// A stop of the bridge must not cut a send in the middle.
		ctx, cancel := context.WithTimeout(context.Background(), sendTime)
		defer cancel()
		sent, err := b.orca.Send(ctx, p.Mailbox, b.cfg.Bot, p.Chat, subject, questionBody(q))
		return func() error {
			b.asking = false
			s := b.store
			if err != nil {
				b.log.Error("send failed", "message", q.N, "error", err)
				s.Open = nil
				if orca.NotSent(err) {
					s.say(q.N, refusal(err))
				} else {
					s.say(q.N, sayUnknown)
				}
				return s.save()
			}
			b.log.Info("question sent", "message", q.N, "question", sent.ID)
			s.Bot, s.Chat = b.cfg.Bot, sent.Chat
			// The wait for an answer starts when orca has the question.
			s.Open.ID, s.Open.Chat, s.Open.Sent = sent.ID, sent.Chat, time.Now()
			b.recheck, b.checkAfter = true, time.Time{}
			return s.save()
		}
	})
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
		if q.Mailbox == box && box != b.deadBox {
			wait = true
			continue
		}
		lost = append(lost, q)
		if !slices.Contains(boxes, q.Mailbox) {
			boxes = append(boxes, q.Mailbox)
		}
	}
	began, patience := time.Now(), b.mailWait
	if old := b.oldWaits; !old.IsZero() {
		if left := old.Sub(began); left > 0 {
			patience = min(patience, max(left, b.tick))
		} else {
			b.oldWaits, b.recheck = time.Time{}, true
		}
	}
	all := b.recheck || !b.overdue.IsZero()
	b.checking, b.recheck = true, false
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
			b.checking = false
			switch {
			case orca.Gone(err):
				b.log.Warn("the mailbox terminal is gone", "terminal", box)
				b.deadBox = box
			case err != nil || lostErr != nil && !wait:
				b.mailFailed(ctx, cmpErr(err, lostErr))
			default:
				b.checkFails = 0
				if lostErr == nil && (all || !wait) {
					b.looked, b.overdue = began, time.Time{}
				}
				switch {
				case b.recheck: // A question was sent during this look.
				case !wait && b.store.Open != nil:
					b.checkAfter = time.Now().Add(5 * b.tick)
				case !wait: // Only late answers are missing, and that can take a day.
					b.checkAfter = time.Now().Add(60 * b.tick)
				default: // A wait that ends at once must not make a busy loop.
					b.checkAfter = time.Now().Add(b.tick)
				}
			}
			for _, m := range append(mail, fresh...) {
				b.answer(m)
			}
			b.lostTurns(lost, turns)
			return b.store.save()
		}
	})
}

func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

func (b *Bridge) mailFailed(ctx context.Context, err error) {
	b.recheck = true
	if ctx.Err() != nil {
		return
	}
	wait := b.backoff(b.checkFails)
	b.checkFails++
	b.checkAfter = time.Now().Add(wait)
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
		case now == nil || !read || t.Working || time.Since(q.Sent) < time.Minute:
		case t.Done && t.Text != "" && !now.Ended && b.noticed[q.ID] == nil:
			b.deliver(q, t.Text, "")
		default:
			unread = append(unread, q.ID)
		}
	}
	b.unread.Keep(unread)
	for _, id := range unread {
		if !b.unread.Stays(id, time.Now(), 5*b.tick) {
			continue
		}
		q := *b.store.find(id)
		if q.Noted == "" {
			b.log.Warn("the answer cannot be read", "message", q.N, "question", id)
		}
		b.store.settle(id)
		if !q.Ended {
			b.store.say(q.N, sayUnread)
		}
	}
}

// answer handles one mail. Only mail from the chat that got the question, with that
// question's id, counts, and Orca's notice about that question.
func (b *Bridge) answer(m orca.Message) {
	q := b.store.find(m.ThreadID)
	switch {
	case q == nil:
		if n, _, warn := b.answered.Repeated(m); warn {
			b.log.Warn("another reply to an answered question is not posted", "message", n, "question", m.ThreadID, "mail", m.ID)
		}
	case orca.AnswerFor(m, q.ID, q.Chat):
		b.deliver(*q, m.Body, m.ID)
	case orca.NoticeFor(m, q.ID, q.Chat) && !q.Ended && b.noticed[q.ID] == nil:
		// Orca sends a notice at the end of the turn that got the question. When more
		// questions come into a running turn, the answer follows. So a notice never
		// closes a question.
		failed := orca.TurnFailed(m)
		b.log.Info("orca says that a turn ended with no answer", "message", q.N, "question", q.ID, "failed", failed)
		b.noticed[q.ID] = &mailbox.Look{Failed: failed}
	}
}

// readChats looks at the chat of each question in noticed, until two looks find that
// the bot has ended.
func (b *Bridge) readChats(ctx context.Context) {
	for id, l := range b.noticed {
		q := b.store.find(id)
		if q == nil || q.Ended {
			delete(b.noticed, id)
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
				delete(b.noticed, id)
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
				return b.store.save()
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
	b.log.Info("the bot ended with no answer", "message", q.N, "question", q.ID)
	s.say(q.N, say)
}

// deliver closes a question and puts its answer in the outbox. The caller saves both
// in one write. mail is the id of the mail that had it, or "" when it is from the chat.
// The bot can work on after such a text, so one reply by mail can still follow it, see
// Noted.
func (b *Bridge) deliver(q question, text, mail string) {
	s := b.store
	print := bottext.Print(secrets, text)
	s.settle(q.ID)
	if mail == "" {
		// The bot can work on after its turn, and then reply. So the question stays for
		// the first reply by mail, and holds nothing up.
		late := q
		late.Ended, late.Noted = true, print
		s.Late = append(s.Late, late)
		delete(b.noticed, q.ID)
	} else {
		b.answered.Add(q.N, mail, mailbox.Asked{ID: q.ID, Chat: q.Chat})
		if q.Noted == print {
			b.log.Info("a late reply is not posted, because the text from the chat was the same", "message", q.N, "question", q.ID)
			return
		}
	}
	if secrets.In(text) {
		b.log.Warn("a secret was removed from an answer", "message", q.N, "question", q.ID)
	}
	parts := split(text)
	b.log.Info("answer", "message", q.N, "question", q.ID, "chars", utf8.RuneCountInString(text), "lines", len(parts), "seconds", int(time.Since(q.Sent).Seconds()), "from_chat", mail == "")
	switch emoji := bottext.Reaction(text); {
	case strings.TrimSpace(text) == bottext.Silent:
	case emoji != "": // The network has no reactions.
		s.say(q.N, room.Split(emoji)...)
	case len(parts) == 0 || strings.TrimSpace(text) == "NO_REPLY":
		if q.Noted == "" { // Else the room has a text already.
			s.say(q.N, sayNothing)
		}
	default:
		s.say(q.N, parts...)
	}
}

// tooOld reports whether the wait for an answer is over: it took longer than limit,
// and all mail was read after that, because an answer can be in the mailbox although
// no check brought it.
func (b *Bridge) tooOld(q question, limit time.Duration, now time.Time) bool {
	if now.Sub(q.Sent) <= limit {
		return false
	}
	if b.looked.After(q.Sent.Add(limit)) {
		return true
	}
	if b.overdue.IsZero() {
		b.overdue = now
	}
	return now.Sub(b.overdue) >= faultWait
}

// expire stops the wait for an answer that takes too long. The next question can go
// then, and a late answer is still posted.
func (b *Bridge) expire() error {
	s, now := b.store, time.Now()
	changed := false
	if q := s.Open; q != nil && q.InOrca() && b.tooOld(*q, b.answerWait, now) {
		b.log.Warn("no answer in time", "message", q.N, "question", q.ID)
		s.say(q.N, sayWaiting)
		s.Late = append(s.Late, *q)
		s.Open, changed = nil, true
	}
	n := len(s.Late)
	s.Late = slices.DeleteFunc(s.Late, func(q question) bool { return b.tooOld(q, mailbox.LateAge, now) })
	for len(s.Late) > mailbox.MaxLate {
		// One that has a text from the chat waits for nothing, so it goes first.
		i := max(0, slices.IndexFunc(s.Late, func(q question) bool { return q.Noted != "" }))
		s.Late = slices.Delete(s.Late, i, i+1)
	}
	if len(s.Outbox) > 0 && !b.posting && now.Sub(s.Outbox[0].At) > answerAge {
		b.log.Error("an answer waited for the room for a day and is dropped", "message", s.Outbox[0].N)
		s.Outbox, changed = s.Outbox[1:], true
	}
	if changed || len(s.Late) != n {
		return s.save()
	}
	return nil
}
