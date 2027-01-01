package bridge

import (
	"context"
	"crypto/x509"
	"errors"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"sync"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// Stop is an error that a new start cannot repair, so a service must not try.
type Stop struct{ error }

// Unwrap gives the cause.
func (s Stop) Unwrap() error { return s.error }

// Bridge connects the owners and one bot. Run owns all of its state; every other
// goroutine makes one outside call and hands the result back.
type Bridge struct {
	cfg Config
	// login makes a session that is not online yet.
	login   func(ctx context.Context, on func(*chat.Node)) (*chat.Session, error)
	orca    Orca
	log     *slog.Logger
	secrets secret.Filter
	store   *store

	// write takes the place of the normal one in a test.
	write func(path string, state any) error
	// Times, which a test can change.
	mailWait, tick, retryMin, answerWait, faultWait time.Duration

	results chan func() error
	dead    chan struct{}
	calls   sync.WaitGroup
	pending int

	net network
	in  inbox
	out outbox
	bot bot
	// lines go into the log after the next save. See saved.
	lines []func()
}

// New prepares a bridge from a checked configuration.
func New(c Config, password string, log *slog.Logger) *Bridge {
	login := func(ctx context.Context, on func(*chat.Node)) (*chat.Session, error) {
		var system *x509.CertPool // nil stands for the certificates of the system
		return chat.Login(ctx, chat.Options{Address: c.Account, Password: password, Resource: resource,
			Host: c.address(), Direct: c.TLS != startTLS, Roots: system, On: on})
	}
	return newBridge(c, password, login, orca.New(c.OrcaBin), log)
}

func newBridge(c Config, password string, login func(context.Context, func(*chat.Node)) (*chat.Session, error), o Orca, log *slog.Logger) *Bridge {
	var forms []string
	if len(password) >= 8 { // a shorter one can be a part of a word
		forms = append(forms, regexp.QuoteMeta(password))
	}
	return &Bridge{cfg: c, login: login, orca: o, log: log, secrets: secret.New(forms...),
		mailWait: mailWait, tick: time.Second, retryMin: time.Second, answerWait: mailbox.AnswerWait, faultWait: faultWait,
		results: make(chan func() error), dead: make(chan struct{}),
		net: network{ring: make(chan struct{}, 1)}, bot: newBot()}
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

// chance changes a wait by up to a half, so that the tries have no rhythm.
func chance(d time.Duration) time.Duration {
	return d/2 + rand.N(d+1) // #nosec G404 -- no secret
}

// Run works until ctx ends or an error needs the operator.
func (b *Bridge) Run(ctx context.Context) error {
	s, err := openStore(b.cfg)
	if err != nil {
		return err
	}
	b.store = s
	if b.write != nil {
		s.write = b.write
	}
	defer s.close()
	ctx, cancel := context.WithCancel(ctx)
	defer b.calls.Wait()
	defer close(b.dead)
	defer cancel()

	if s.Halt != nil {
		return Stop{errors.New(s.Halt.String())}
	}
	if err = b.begin(); err != nil {
		return err
	}
	b.log.Info("bridge started", "account", b.cfg.Account, "owners", len(b.cfg.Owners))
	defer b.leave()
	tick := time.NewTicker(b.tick)
	defer tick.Stop()
	for err == nil {
		if err = b.launch(ctx); err != nil {
			break
		}
		var ended <-chan struct{}
		if b.net.s != nil {
			ended = b.net.s.Done()
		}
		select {
		case <-ctx.Done():
			return errors.Join(b.drain(), b.offline(nil))
		case apply := <-b.results:
			b.pending--
			err = apply()
		case <-ended:
			err = b.down(b.net.s, b.net.s.Err())
		case <-b.net.ring:
			b.heard()
		case <-tick.C:
			err = b.expire()
		}
	}
	if errors.As(err, new(Stop)) {
		// What is with Orca at this moment must still come into the state.
		cancel()
		return errors.Join(err, b.drain(), b.offline(err))
	}
	return err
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
// may have is never sent again. For an answer that may have arrived, post looks in the
// archive.
func (b *Bridge) begin() error {
	s := b.store
	s.Link.Online = false
	now := time.Now()
	b.expireAnswers(now)
	// The clock of this computer was ahead then. Without this, the wait for the answer would
	// not end before that time.
	if s.Open != nil && s.Open.Sent.After(now) {
		s.Open.Sent = now
	}
	for i := range s.Late {
		if s.Late[i].Sent.After(now) {
			s.Late[i].Sent = now
		}
	}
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
	if !b.in.seen.IsZero() {
		b.store.Seen, b.store.SeenAt = wall(b.in.seen), wall(b.in.seenAt)
	}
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
	now := time.Now()
	if b.net.s == nil {
		b.connect(ctx, now)
	} else {
		b.accept()
		b.read(ctx, now)
		if err := b.post(ctx, now); err != nil {
			return err
		}
		b.show(ctx, now)
		b.clock(ctx)
	}
	return b.work(ctx)
}

// expire ends what waited too long.
func (b *Bridge) expire() error {
	b.wake(time.Now())
	b.countStrangers(time.Now())
	questions, answers := b.expireQuestions(time.Now()), b.expireAnswers(time.Now())
	// Nothing else writes the state when nobody writes to the bot.
	if questions || answers || b.in.seen.Sub(b.store.Seen) > seenWait {
		return b.save()
	}
	return nil
}
