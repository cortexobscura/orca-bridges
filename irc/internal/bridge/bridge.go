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
	"github.com/cortexobscura/orca-bridges/irc/internal/chat"
	"github.com/cortexobscura/orca-bridges/irc/internal/split"
)

// Room is the part of the connection that the bridge uses. Where it says owner, the
// name of a channel can stand too.
type Room interface {
	Run(ctx context.Context) error
	News() <-chan struct{}
	Take() []chat.Event
	Now() time.Time
	Limits(owner string) (split.Limits, error)
	Send(ctx context.Context, owner, ref string, pieces []split.Piece) error
	After(ctx context.Context, owner, from string) (chat.Page, error)
	Find(ctx context.Context, owner, ref string, since time.Time) (bool, error)
}

// Stop is an error that a new start cannot repair, so a service must not try.
type Stop struct{ error }

// Unwrap gives the cause.
func (s Stop) Unwrap() error { return s.error }

// Bridge connects the owners and one bot. Run owns all of its state; every other
// goroutine makes one outside call and hands the result back.
type Bridge struct {
	cfg     Config
	room    Room
	orca    Orca
	log     *slog.Logger
	secrets secret.Filter
	store   *store

	// Times, which tests make short.
	mailWait, tick, retryMin, answerWait, faultWait time.Duration
	awayWait, lookWait, readWait, lostWait          time.Duration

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

// New prepares a bridge from a checked configuration.
func New(c Config, s Secrets, log *slog.Logger) *Bridge {
	r := chat.New(chat.Config{Server: c.Server, Roots: s.Roots, Account: c.Account, Password: s.Password, Owners: c.Owners,
		Channels: c.Channels, For: func(text string) bool { return speaksTo(text, c.Account) }}, log)
	return newBridge(c, s.Password, r, orca.New(c.OrcaBin), log)
}

func newBridge(c Config, password string, r Room, o Orca, log *slog.Logger) *Bridge {
	var forms []string
	if len(password) >= 8 { // a shorter one can be a part of a word
		forms = append(forms, regexp.QuoteMeta(password))
	}
	return &Bridge{cfg: c, room: r, orca: o, log: log, secrets: secret.New(forms...),
		mailWait: mailWait, tick: time.Second, retryMin: time.Second, answerWait: mailbox.AnswerWait, faultWait: faultWait,
		awayWait: awayWait, lookWait: lookWait, readWait: readWait, lostWait: lostGap,
		results: make(chan func() error), dead: make(chan struct{}),
		in: inbox{due: map[string]bool{}}, out: outbox{away: map[string]time.Time{}, back: map[string]bool{}}, bot: newBot()}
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
	b.log.Info("bridge started", "server", b.cfg.Server, "owners", len(b.cfg.Owners), "channels", len(b.cfg.Channels))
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
			return errors.Join(b.drain(), b.offline(nil))
		case err = <-ended:
			if err == nil {
				continue // ctx has ended.
			}
			cancel()
			return errors.Join(Stop{err}, b.drain(), b.offline(err))
		case <-b.room.News():
			err = b.hear()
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

// drain lets calls that already started end, and keeps their results. What the server
// sent and the bridge did not save comes again from the history.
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

// begin brings the state of an earlier run to a safe point. A question that the bot
// may have is never sent again. For an answer that may have arrived, post looks in the
// history.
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
	if err := b.read(ctx); err != nil {
		return err
	}
	if err := b.post(ctx); err != nil {
		return err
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
