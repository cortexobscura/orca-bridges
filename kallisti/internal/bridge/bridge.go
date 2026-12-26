package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/kali/internal/kallisti"
	"github.com/cortexobscura/kali/internal/orca"
)

// What the bridge itself says in the channel.
const (
	sayEmpty   = "Write your question after the mention."
	sayLong    = "Your message is too long for me. Please make it shorter."
	sayBusy    = "I am busy. Please ask again later."
	sayRate    = "Too many questions. Please ask again later."
	sayOffline = "The bot is offline. Please ask again later."
	sayRefused = "I could not give your question to the bot. My owner must check the bridge."
	sayUnknown = "I do not know if the bot got your question, and I will not send it again. If no answer comes, please ask again."
	sayWaiting = "No answer yet. I will post it here if it comes."
	sayNothing = "The bot ended its turn without an answer."
	sayExpired = "Your question waited too long and was not sent. Please ask again."
)

const (
	received = "👀"
	// A nonce protects a post for 24 hours after the server stored it.
	postAge = 23 * time.Hour
	// Late answers are accepted for one day.
	lateAge   = 24 * time.Hour
	maxLate   = 20
	maxOutbox = 64
	// A question that waits in the queue for longer is not sent.
	queueAge     = 2 * time.Hour
	handledAge   = 25 * time.Hour
	historyPages = 10
)

// Bridge connects one channel and one bot. Run owns all of its state; every
// other goroutine makes one outside call and hands the result back.
type Bridge struct {
	cfg    Config
	server *kallisti.Client
	orca   *orca.Client
	log    *slog.Logger
	dry    bool
	store  *store

	// Timing, which tests make short.
	mailWait, retryMin, retryMax, tick time.Duration

	results chan func() error
	dead    chan struct{}
	calls   sync.WaitGroup
	pending int

	sending, posting, checking bool
	reading                    map[string]bool
	// recheck makes the next mail check read old mail too. Mail can be marked
	// as read and lost: at a restart, after a failed check, or when an answer
	// comes before the id of its question.
	recheck               bool
	postAfter, checkAfter time.Time
	postFails, checkFails int
	lastRefusal           time.Time
}

// New prepares a bridge. A dry run posts nothing, sends nothing to the bot,
// reads no mail and writes no state.
func New(c Config, token string, log *slog.Logger, dry bool) (*Bridge, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	server, err := kallisti.New(c.Server, token)
	if err != nil {
		return nil, err
	}
	return &Bridge{
		cfg: c, server: server, orca: orca.New(c.OrcaBin), log: log, dry: dry,
		mailWait: 30 * time.Second, retryMin: time.Second, retryMax: time.Minute, tick: time.Second,
		results: make(chan func() error), dead: make(chan struct{}), reading: map[string]bool{}, recheck: true,
	}, nil
}

// start makes one outside call in a goroutine. Run applies what it returns.
func (b *Bridge) start(call func() func() error) {
	b.pending++
	b.calls.Add(1)
	go func() {
		defer b.calls.Done()
		apply := call()
		select {
		case b.results <- apply:
		case <-b.dead:
		}
	}()
}

func (b *Bridge) backoff(fails int) time.Duration {
	return min(b.retryMin<<min(fails, 16), b.retryMax)
}

// check looks at both sides before the bridge accepts work.
func (b *Bridge) check(ctx context.Context) error {
	channels, err := b.server.Channels(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(channels, b.cfg.Channel) {
		return errors.New("the account does not see the configured channel")
	}
	_, err = b.target(ctx, b.store.Bot, b.store.Chat)
	return err
}

// target checks the mailbox and chooses the chat for the next question. It is
// never the bot's Home Chat.
func (b *Bridge) target(ctx context.Context, bot, chat string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := b.orca.CheckTerminal(ctx, b.cfg.Terminal); err != nil {
		return "", err
	}
	chats, err := b.orca.Chats(ctx, b.cfg.Bot)
	if err != nil {
		return "", err
	}
	if b.cfg.Chat != orca.NewChat {
		return b.cfg.Chat, orca.CheckChat(b.cfg.Chat, chats)
	}
	// Orca closes quiet chats by itself; then the bridge starts another one.
	if chat != "" && bot == b.cfg.Bot && orca.CheckChat(chat, chats) == nil {
		return chat, nil
	}
	return orca.NewChat, nil
}

// Run works until ctx ends or an error needs the operator.
func (b *Bridge) Run(ctx context.Context) error {
	if b.dry {
		s, err := loadState(b.cfg)
		if err != nil {
			return err
		}
		b.store = &store{state: s, hook: func(func() error) error { return nil }}
	} else if b.store == nil {
		s, err := openStore(b.cfg)
		if err != nil {
			return err
		}
		b.store = s
	}
	defer b.store.close()
	ctx, cancel := context.WithCancel(ctx)
	defer b.calls.Wait()
	defer close(b.dead)
	defer cancel()

	for _, step := range []func(context.Context) error{b.check, b.begin} {
		if err := step(ctx); err != nil {
			if ctx.Err() != nil {
				return nil // A stop during the start is no failure.
			}
			return err
		}
	}
	b.log.Info("bridge started", "channel", b.cfg.Channel, "allowed", len(b.cfg.Allowed), "dry_run", b.dry)

	messages := make(chan kallisti.Message)
	fatal := make(chan error, 1)
	b.calls.Add(1)
	go func() {
		defer b.calls.Done()
		if err := b.listen(ctx, messages); err != nil {
			fatal <- err
		}
	}()
	tick := time.NewTicker(b.tick)
	defer tick.Stop()
	for {
		if err := b.launch(ctx); err != nil {
			return err
		}
		var err error
		select {
		case <-ctx.Done():
			return b.drain()
		case err = <-fatal:
			cancel()
			return errors.Join(err, b.drain())
		case m := <-messages:
			err = b.accept(m)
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

// begin brings the state of an earlier run to a safe point.
func (b *Bridge) begin(ctx context.Context) error {
	s := b.store
	if !s.Started {
		// Messages from before the first start never run.
		old, _, err := b.server.History(ctx, b.cfg.Channel, 0)
		if err != nil {
			return err
		}
		for _, m := range old {
			s.Floor = max(s.Floor, m.ID)
		}
		s.Started = true
	}
	if q := s.Open; q != nil && q.ID == "" {
		b.log.Warn("the result of an earlier send is unknown", "message", q.Message)
		s.enqueue(q.Message, time.Now(), sayUnknown)
		s.Open = nil
	}
	return s.save()
}

// listen follows the event stream, and returns only an error that a new
// connection cannot repair.
func (b *Bridge) listen(ctx context.Context, out chan<- kallisti.Message) error {
	pass := func(ctx context.Context, m kallisti.Message) {
		select {
		case out <- m:
		case <-ctx.Done():
		}
	}
	for fails := 0; ; fails++ {
		began := time.Now()
		sctx, cancel := context.WithCancel(ctx)
		var missed error
		err := b.server.Events(sctx, func() {
			b.log.Info("event stream open")
			// The stream is open first, so no message falls between the two.
			// A message in both is dropped by its id.
			if missed = b.catchUp(sctx, func(m kallisti.Message) { pass(sctx, m) }); missed != nil {
				cancel()
			}
		}, func(m kallisti.Message) { pass(sctx, m) })
		cancel()
		if ctx.Err() != nil {
			return nil
		}
		if missed != nil {
			err = missed
		}
		if code := kallisti.Status(err); code == http.StatusUnauthorized || code == http.StatusForbidden {
			return fmt.Errorf("the server refuses the access token: %w", err)
		}
		if time.Since(began) > time.Minute {
			fails = 0
		}
		wait := b.backoff(fails)
		b.log.Warn("event stream ended", "error", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// catchUp reads the messages that a closed stream missed, oldest first.
func (b *Bridge) catchUp(ctx context.Context, pass func(kallisti.Message)) error {
	oldest := time.Now().Add(-b.cfg.Limits.missedAge()).UnixMilli()
	var missed []kallisti.Message
	before := int64(0)
	for range historyPages {
		page, more, err := b.server.History(ctx, b.cfg.Channel, before)
		if err != nil {
			return err
		}
		missed = append(slices.Clone(page), missed...)
		if !more || len(page) == 0 || page[0].At < oldest || (before != 0 && page[0].ID >= before) {
			break
		}
		before = page[0].ID
	}
	for _, m := range missed {
		pass(m)
	}
	return nil
}

// accept decides about one chat message, and saves the decision before
// anything else happens.
func (b *Bridge) accept(m kallisti.Message) error {
	s, now := b.store, time.Now()
	if why := gate(b.cfg, m); why != "" {
		if m.Channel == b.cfg.Channel {
			b.log.Debug("message dropped", "message", m.ID, "reason", why)
		}
		return nil
	}
	if m.ID <= s.Floor || s.isHandled(m.ID) {
		return nil
	}
	if now.Sub(time.UnixMilli(m.At)) > b.cfg.Limits.missedAge() {
		b.log.Info("message dropped", "message", m.ID, "reason", "too old")
		return nil
	}
	if b.dry {
		b.log.Info("dry run: this message would go to the bot", "message", m.ID, "user", *m.AuthorID, "chars", utf8.RuneCountInString(m.Text))
		s.Handled = append(s.Handled, handled{Message: m.ID, At: now})
		return nil
	}

	text, _ := addressed(m.Text, b.cfg.Username)
	refusal := ""
	switch {
	case text == "":
		refusal = sayEmpty
	case utf8.RuneCountInString(text) > b.cfg.Limits.QuestionChars:
		refusal = sayLong
	case s.asked(*m.AuthorID, now.Add(-time.Minute)) >= b.cfg.Limits.PerMinute,
		s.asked(*m.AuthorID, now.Add(-time.Hour)) >= b.cfg.Limits.PerHour:
		refusal = sayRate
	case len(s.Queue) >= b.cfg.Limits.Queue:
		refusal = sayBusy
	}
	s.Handled = slices.DeleteFunc(s.Handled, func(h handled) bool { return now.Sub(h.At) > handledAge })
	s.Handled = append(s.Handled, handled{Message: m.ID, User: *m.AuthorID, At: now, Asked: refusal == ""})
	if refusal != "" {
		b.log.Info("question refused", "message", m.ID, "user", *m.AuthorID, "chars", utf8.RuneCountInString(text))
		// One refusal in ten seconds, so that a flood does not make another one.
		if now.Sub(b.lastRefusal) > 10*time.Second && len(s.Outbox) < maxOutbox {
			b.lastRefusal = now
			s.enqueue(m.ID, now, refusal)
		}
		return s.save()
	}
	s.Queue = append(s.Queue, question{Message: m.ID, User: *m.AuthorID, Text: text, Reply: m.Reply != nil, At: now})
	if err := s.save(); err != nil {
		return err
	}
	b.log.Info("question accepted", "message", m.ID, "user", *m.AuthorID, "chars", utf8.RuneCountInString(text), "waiting", len(s.Queue))
	b.start(func() func() error {
		err := b.server.React(context.Background(), b.cfg.Channel, m.ID, received)
		return func() error {
			if err != nil {
				b.log.Warn("reaction failed", "message", m.ID, "error", err)
			}
			return nil
		}
	})
	return nil
}

// launch starts the calls that the state asks for, one of each kind at a time.
func (b *Bridge) launch(ctx context.Context) error {
	s, now := b.store, time.Now()
	if b.dry || ctx.Err() != nil {
		return nil
	}
	if !b.posting && len(s.Outbox) > 0 && !now.Before(b.postAfter) {
		if p := s.Outbox[0]; now.Sub(p.At) > postAge {
			b.log.Error("a post is too old to repeat safely and is dropped", "message", p.Reply)
			s.Outbox = s.Outbox[1:]
			return s.save()
		}
		b.post(s.Outbox[0])
	}
	if s.Open == nil && !b.sending && len(s.Queue) > 0 {
		b.ask(ctx)
	}
	if !b.checking && !now.Before(b.checkAfter) && (s.Open != nil && s.Open.ID != "" || len(s.Late) > 0) {
		b.readMail(ctx)
	}
	return nil
}

func (b *Bridge) post(p post) {
	b.posting = true
	b.start(func() func() error {
		m, err := b.server.Post(context.Background(), b.cfg.Channel, p.Reply, p.Text, p.Nonce)
		return func() error {
			b.posting = false
			return b.posted(p, m, err)
		}
	})
}

func (b *Bridge) posted(p post, m kallisti.Message, err error) error {
	s := b.store
	code := kallisti.Status(err)
	switch {
	case err == nil:
		b.postFails = 0
		s.Outbox = slices.DeleteFunc(s.Outbox, func(o post) bool { return o.Nonce == p.Nonce })
		if err = s.save(); err != nil {
			return err
		}
		b.log.Info("posted", "reply_to", p.Reply, "message", m.ID, "chars", utf8.RuneCountInString(p.Text))
		if m.AuthorID != nil && b.cfg.allowed(*m.AuthorID) {
			return errors.New("the bridge's own account is in allowed_user_ids; remove it")
		}
		return nil
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return fmt.Errorf("the access token may not post: %w", err)
	case code >= 400 && code < 500 && code != http.StatusTooManyRequests && code != http.StatusRequestTimeout:
		b.log.Error("the server refused a post; the rest of that answer is dropped", "reply_to", p.Reply, "error", err)
		s.Outbox = slices.DeleteFunc(s.Outbox, func(o post) bool { return o.Reply == p.Reply })
		return s.save()
	}
	wait := b.backoff(b.postFails)
	b.postFails++
	b.postAfter = time.Now().Add(wait)
	b.log.Warn("post failed", "reply_to", p.Reply, "error", err, "retry_in", wait)
	return nil
}

// drop answers the first question of the queue with a refusal.
func (b *Bridge) drop(q question, say string) error {
	s := b.store
	s.Queue = slices.DeleteFunc(s.Queue, func(o question) bool { return o.Message == q.Message })
	s.enqueue(q.Message, time.Now(), say)
	return s.save()
}

// ask checks the target and then sends the first waiting question.
func (b *Bridge) ask(ctx context.Context) {
	s := b.store
	q, bot, known := s.Queue[0], s.Bot, s.Chat
	b.sending = true
	b.start(func() func() error {
		chat, err := b.target(ctx, bot, known)
		return func() error {
			b.sending = false
			if ctx.Err() != nil {
				return nil
			}
			if time.Since(q.At) > queueAge {
				return b.drop(q, sayExpired)
			}
			if err != nil {
				b.log.Error("orca is not ready", "message", q.Message, "error", err)
				var refused *orca.Error
				if errors.As(err, &refused) && refused.Code == "runtime_unavailable" {
					return b.drop(q, sayOffline)
				}
				return b.drop(q, sayRefused)
			}
			// From here until the id is saved, the result of the send is unknown.
			open := q
			open.Sent, open.Text = time.Now(), ""
			s.Queue = s.Queue[1:]
			s.Open = &open
			if err := s.save(); err != nil {
				return err
			}
			b.send(q, chat)
			return nil
		}
	})
}

func (b *Bridge) send(q question, chat string) {
	b.sending = true
	b.start(func() func() error {
		// A stop of the bridge must not cut a send in the middle.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		sent, err := b.orca.Send(ctx, b.cfg.Terminal, b.cfg.Bot, chat, subject, questionBody(b.cfg.Channel, q))
		return func() error {
			b.sending = false
			s := b.store
			if err != nil {
				say := sayUnknown
				if orca.NotSent(err) {
					say = sayRefused
					var refused *orca.Error
					if errors.As(err, &refused) && refused.Code == "runtime_unavailable" {
						say = sayOffline
					}
				}
				b.log.Error("send failed", "message", q.Message, "error", err)
				s.Open = nil
				s.enqueue(q.Message, time.Now(), say)
				return s.save()
			}
			// The wait for an answer starts when orca has the question.
			s.Open.ID, s.Open.Chat, s.Open.Sent = sent.ID, sent.Chat, time.Now()
			s.Bot, s.Chat = b.cfg.Bot, sent.Chat
			b.recheck = true
			b.log.Info("question sent", "message", q.Message, "question", sent.ID)
			return s.save()
		}
	})
}

func (b *Bridge) readMail(ctx context.Context) {
	b.checking = true
	all := b.recheck
	b.recheck = false
	b.start(func() func() error {
		var mail []orca.Message
		var err error
		if all {
			mail, err = b.orca.All(ctx, b.cfg.Terminal)
		} else {
			mail, err = b.orca.Wait(ctx, b.cfg.Terminal, b.mailWait)
		}
		return func() error {
			b.checking = false
			if err != nil {
				b.mailFailed(ctx, err)
				return nil
			}
			b.checkFails = 0
			if !all && len(mail) == 0 {
				// A wait that ends at once must not make a busy loop.
				b.checkAfter = time.Now().Add(b.tick)
			}
			for _, m := range mail {
				if err := b.answer(ctx, m); err != nil {
					return err
				}
			}
			return nil
		}
	})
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

// answer handles one mail. Only mail from the chat that got the question, with
// that question's id, counts, and Orca's notice about that question.
func (b *Bridge) answer(ctx context.Context, m orca.Message) error {
	q := b.store.find(m.ThreadID)
	if q == nil || !orca.AnswerFor(m, q.ID, q.Chat) && !orca.NoticeFor(m, q.ID, q.Chat) {
		b.log.Debug("mail for no open question", "mail", m.ID)
		return nil
	}
	if !orca.EndedWithoutReply(m) {
		return b.deliver(*q, m.Body)
	}
	if b.reading[q.ID] || ctx.Err() != nil {
		return nil
	}
	// The bot may have answered in its chat and not by mail.
	open := *q
	b.reading[open.ID] = true
	b.start(func() func() error {
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		entries, err := b.orca.Transcript(rctx, open.Chat)
		return func() error {
			delete(b.reading, open.ID)
			if err != nil {
				b.mailFailed(ctx, err)
				return nil
			}
			if b.store.find(open.ID) == nil {
				return nil
			}
			// No text there gives an empty answer, which deliver explains.
			text, _ := orca.TranscriptAnswer(entries, open.ID)
			return b.deliver(open, text)
		}
	})
	return nil
}

// deliver closes a question and stores its answer in one save.
func (b *Bridge) deliver(q question, text string) error {
	parts := split(text, b.cfg.Limits.AnswerChars)
	b.log.Info("answer", "message", q.Message, "question", q.ID, "chars", utf8.RuneCountInString(text), "parts", len(parts), "seconds", int(time.Since(q.Sent).Seconds()))
	if len(parts) == 0 || strings.TrimSpace(text) == "NO_REPLY" {
		parts = []string{sayNothing}
	}
	b.store.settle(q.ID)
	b.store.enqueue(q.Message, time.Now(), parts...)
	return b.store.save()
}

// expire stops the wait for an answer that takes too long. The next question
// can go then, and a late answer is still posted.
func (b *Bridge) expire() error {
	s, now := b.store, time.Now()
	changed := false
	if q := s.Open; q != nil && q.ID != "" && now.Sub(q.Sent) > b.cfg.Limits.answerWait() {
		b.log.Warn("no answer in time", "message", q.Message, "question", q.ID)
		s.enqueue(q.Message, now, sayWaiting)
		s.Late = append(s.Late, *q)
		s.Open = nil
		changed = true
	}
	n := len(s.Late)
	s.Late = slices.DeleteFunc(s.Late, func(q question) bool { return now.Sub(q.Sent) > lateAge })
	if len(s.Late) > maxLate {
		s.Late = s.Late[len(s.Late)-maxLate:]
	}
	if changed || len(s.Late) != n {
		return s.save()
	}
	return nil
}
