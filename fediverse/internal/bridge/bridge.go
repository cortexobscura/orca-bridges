package bridge

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
)

// Stop is an error that a new start cannot repair, so a service must not try.
type Stop struct{ error }

// Unwrap gives the cause.
func (s Stop) Unwrap() error { return s.error }

// Bridge connects the owners and one bot. Run owns all of its state; every other
// goroutine makes one outside call and hands the result back.
type Bridge struct {
	cfg     Config
	server  *masto.Client
	orca    Orca
	log     *slog.Logger
	secrets secret.Filter
	store   *store
	// me is what the server said at the start. It does not change after that.
	me me

	// Times, which tests make short.
	mailWait, tick, retryMin, answerWait, faultWait time.Duration
	pollWait, lookWait                              time.Duration

	results chan func() error
	dead    chan struct{}
	calls   sync.WaitGroup
	pending int

	in  inbox
	out outbox
	bot bot
	// lines go into the log after the next save. See saved.
	lines []func()
}

// callTime is the longest time for one request to the server.
const callTime = 30 * time.Second

// New prepares a bridge from a checked configuration.
func New(c Config, s Secrets, log *slog.Logger) *Bridge {
	return newBridge(c, s.Token, masto.New(c.Server, s.Token, masto.HTTP(s.Roots, callTime)), orca.New(c.OrcaBin), log)
}

func newBridge(c Config, token string, server *masto.Client, o Orca, log *slog.Logger) *Bridge {
	var forms []string
	if len(token) >= 8 { // a shorter one can be a part of a word
		forms = append(forms, regexp.QuoteMeta(token))
	}
	return &Bridge{cfg: c, server: server, orca: o, log: log, secrets: secret.New(forms...),
		mailWait: mailWait, tick: time.Second, retryMin: time.Second, answerWait: mailbox.AnswerWait, faultWait: faultWait,
		pollWait: pollWait, lookWait: lookWait,
		results: make(chan func() error), dead: make(chan struct{}), bot: newBot()}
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

	if s.Halt != nil {
		return b.halted(ctx)
	}
	if err = b.begin(); err != nil {
		return err
	}
	if err = b.enter(ctx); err != nil || ctx.Err() != nil {
		return errors.Join(err, b.offline(err))
	}
	b.log.Info("bridge started", "server", b.cfg.Server, "owners", len(b.cfg.Owners))
	tick := time.NewTicker(b.tick)
	defer tick.Stop()
	for {
		err = b.launch(ctx)
		if err == nil {
			select {
			case <-ctx.Done():
				return errors.Join(b.drain(), b.offline(nil))
			case apply := <-b.results:
				b.pending--
				err = apply()
			case <-tick.C:
				err = b.expire()
			}
		}
		if errors.As(err, new(Stop)) {
			// What is with Orca at this moment must still come into the state.
			cancel()
			return errors.Join(err, b.drain(), b.offline(err))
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
		if err := apply(); failed == nil {
			failed = err
		}
	}
	return failed
}

// begin brings the state of an earlier run to a safe point. A question that the bot
// may have is never sent again. For an answer that may have arrived, post looks under
// the post of the owner.
func (b *Bridge) begin() error {
	s := b.store
	s.Link.Online = false
	b.expireAnswers(time.Now())
	if q := s.Open; q != nil && !q.InOrca() {
		b.saved(slog.LevelWarn, "the result of an earlier send is unknown", "message", q.N)
		s.Open = nil
		s.note(q.to(), q.N, sayUnknown)
	}
	return b.save()
}

// saved writes a line into the log when the state that it speaks of is in the file, so
// that the log is right also after a kill.
func (b *Bridge) saved(level slog.Level, text string, args ...any) {
	b.lines = append(b.lines, func() { b.log.Log(context.Background(), level, text, args...) })
}

// save writes the state file, and then the lines that waited for it.
func (b *Bridge) save() error {
	b.trimAnswers()
	if err := b.store.save(); err != nil {
		return err
	}
	for _, line := range b.lines {
		line()
	}
	b.lines = nil
	return nil
}

// launch starts the calls that the state asks for, one of each kind at a time.
func (b *Bridge) launch(ctx context.Context) error {
	if ctx.Err() != nil {
		return nil
	}
	// Until says when the server takes requests again.
	if now := time.Now(); !now.Before(b.server.Until()) {
		b.poll(ctx, now)
		if err := b.post(ctx, now); err != nil {
			return err
		}
	}
	return b.work(ctx)
}

// expire ends what waited too long.
func (b *Bridge) expire() error {
	questions, answers := b.expireQuestions(time.Now()), b.expireAnswers(time.Now())
	if questions || answers {
		return b.save()
	}
	return nil
}
