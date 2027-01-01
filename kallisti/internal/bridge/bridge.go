package bridge

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/core/bottext"
	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
)

// What the bridge itself says in the channel.
const (
	sayEmpty   = "Write your question after the mention."
	sayLong    = "Your message is too long for me. Please make it shorter."
	sayBusy    = "I am busy. Please ask again later."
	sayRate    = "Too many questions. Please ask again later."
	sayRefused = "I could not give your question to the bot. My owner must check the bridge."
	sayUnknown = "I do not know if the bot got your question, and I will not send it again. If no answer comes, please ask again."
	sayWaiting = "No answer yet. I will post it here if it comes."
	sayNothing = "The bot ended its turn without an answer."
	sayUnread  = "The bot ended its turn, but I cannot read its answer from here. Please ask again."
	sayFailed  = "The bot could not answer, because its turn failed. Please ask again."
	sayExpired = "Your question waited too long and was not sent. Please ask again."
	// It can stand for an answer or for a word of the bridge.
	sayNotTaken = "The server refused a message of mine. If you wait for an answer, it is in the chat in Orca."
)

const (
	received = "👀"
	// A nonce protects a post for 24 hours after the server stored it.
	postAge   = 23 * time.Hour
	lateAge   = mailbox.LateAge
	maxLate   = mailbox.MaxLate
	maxOutbox = 64
	// A question that waits in the queue for longer is not sent.
	queueAge     = 2 * time.Hour
	handledAge   = 25 * time.Hour
	maxHandled   = 5000
	historyPages = 10
	// How often a post of an answer is tried again after a 400.
	maxRefusals = 5
	// An owner's messages that come this close together are one thought, for
	// longest at most.
	quiet   = 6 * time.Second
	longest = 15 * time.Second
	// What the bot gets of the messages before a question.
	maxRecent   = 10
	recentChars = 300
	recentAge   = time.Hour
	// There can be more in memory, because a question can wait.
	keepRecent = 50

	mailWait = 30 * time.Second
	// oldWait is how long a wait for mail of an earlier process can live on, with the
	// time that Orca's program needs. See oldWaits.
	oldWait = mailWait + 15*time.Second
)

// Bridge connects one channel and one bot. Run owns all of its state; every
// other goroutine makes one outside call and hands the result back.
type Bridge struct {
	cfg    Config
	server *kallisti.Client
	orca   *orca.Client
	log    *slog.Logger
	dry    bool
	// Service makes the bridge wait for a server or an Orca that is away at the
	// start, where a person at a terminal wants an error.
	Service bool
	store   *store

	// Timing, which tests make short.
	mailWait, lostWait, retryMin, retryMax, tick, makeWait, faultWait, quiet, longest time.Duration
	// typing is only for tests: while it is true, no quiet time ends.
	typing func() bool
	// deniedWaits are the waits after each 401 or 403 but the last one.
	deniedWaits []time.Duration

	results chan func() error
	dead    chan struct{}
	calls   sync.WaitGroup
	pending int

	sending, posting, checking bool
	// noticed has the questions whose chat the bridge looks at after a notice of
	// Orca, by their Orca id.
	noticed map[string]*mailbox.Look
	// unread has the questions with a lost mailbox that their chat, which does
	// not work, no longer shows, by their Orca id. The time is of the first look.
	unread   mailbox.Unread
	answered mailbox.Answered[int64]
	// recheck makes the next mail check read old mail too. Mail can be marked
	// as read and lost: at a restart, after a failed check, or when an answer
	// comes before the id of its question.
	recheck bool
	// A bridge that was killed leaves its last wait for mail behind, and Orca gives
	// new mail to the oldest wait. After oldWaits none of them lives any more, and one
	// check reads the old mail again. Then it is zero.
	oldWaits time.Time
	// looked is when the last good check of all mail began. overdue is since when the
	// end of a question waits for one.
	looked, overdue       time.Time
	postAfter, checkAfter time.Time
	// madeAt is the last try to make a mailbox, and makeErr its result. deadBox is
	// a mailbox that Orca no longer reads from.
	madeAt                time.Time
	makeErr               error
	deadBox               string
	postFails, checkFails int
	// away is true when the last mail check found no Orca. Then a question looks
	// for Orca also while another one is open.
	away       bool
	probeAfter time.Time
	probeFails int
	// askAfter is when a question that could not be read again is next tried.
	askAfter time.Time
	askFails int
	// unproven is an outage that ended for the check of the target, but whose
	// messages are not sent yet. When Orca is offline at the send, it goes on.
	unproven *outage
	// faults has the errors, other than an Orca that does not run, that keep the
	// present outage. faultSince is when the first of them came.
	faults     map[string]bool
	faultSince time.Time
	// names has the chat names of owners, only to show them.
	names map[uint32]string
	// refusals counts the 400s for the first post of the outbox.
	refusals int
	// postDenied counts the 401s and 403s for posts, one after the other.
	postDenied  int
	lastRefusal time.Time

	// recent has the newest messages of owners and of kali itself, by id.
	recent []said
	// heard has the times of messages with no clear address, for their rate.
	heard []time.Time
	// reacting has the questions whose answer is a reaction on its way, by their
	// message.
	reacting map[int64]bool

	members memberDesk
	desk    postDesk
	// PostCommand is the command line that posts in the channel, for the bot.
	PostCommand string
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
		mailWait: mailWait, lostWait: 10 * time.Second, retryMin: time.Second, retryMax: time.Minute, tick: time.Second, makeWait: time.Minute, faultWait: 2 * time.Minute, quiet: quiet, longest: longest,
		deniedWaits: []time.Duration{30 * time.Second, 270 * time.Second},
		results:     make(chan func() error), dead: make(chan struct{}), noticed: map[string]*mailbox.Look{}, unread: mailbox.Unread{}, names: map[uint32]string{}, reacting: map[int64]bool{}, recheck: true, oldWaits: time.Now().Add(oldWait),
		members: newMemberDesk(), desk: postDesk{requests: make(chan postRequest)},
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

// Stop is an error that a new start cannot repair, so a service must not try.
type Stop struct{ error }

// Unwrap gives the cause.
func (s Stop) Unwrap() error { return s.error }

// isDenied reports whether the server refuses the access token. It says the same
// when it cannot look the token up, so one time is no proof.
func isDenied(err error) bool {
	code := kallisti.Status(err)
	return code == http.StatusUnauthorized || code == http.StatusForbidden
}

// denied counts a refusal of the access token in n, and returns the wait before
// the next try. last is true when there is none: a loop of refused sign-ins can
// get the account banned.
func (b *Bridge) denied(n *int) (wait time.Duration, last bool) {
	if *n >= len(b.deniedWaits) {
		return 0, true
	}
	wait = b.deniedWaits[*n]
	*n++
	return wait, false
}

// untilServer makes a call to the server at the start. A service repeats it
// while the server or the network is away.
func (b *Bridge) untilServer(ctx context.Context, call func() error) error {
	refused := 0
	for fails := 0; ; fails++ {
		err := call()
		wait := b.backoff(fails)
		if isDenied(err) {
			var last bool
			if wait, last = b.denied(&refused); last || !b.Service {
				return Stop{fmt.Errorf("the server refuses the access token: %w", err)}
			}
		}
		if err == nil || !b.Service || errors.As(err, new(Stop)) {
			return err
		}
		b.log.Warn("the server is not ready", "error", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// check looks at both sides before the bridge accepts work.
func (b *Bridge) check(ctx context.Context) error {
	err := b.untilServer(ctx, func() error {
		channels, err := b.server.Channels(ctx)
		if err == nil && !slices.Contains(channels, b.cfg.Channel) {
			return Stop{errors.New("the account does not see the configured channel")}
		}
		return err
	})
	if err != nil {
		return err
	}
	find := b.target(ctx)
	p, err := find()
	b.moved(p)
	if p.Skipped {
		b.log.Info("there is no mailbox terminal now; a start without -dry-run makes one", "workspace", b.cfg.Workspace)
	}
	if err != nil && b.Service {
		// Each question looks again, and the user is told until it works.
		b.log.Warn(notReady(err), "error", err)
		return nil
	}
	return err
}

// mailbox returns the terminal that sends the next question, or "".
func (b *Bridge) mailbox() string {
	if s := b.store; s.Mailbox != "" && s.MailboxFor == b.cfg.Terminal {
		return s.Mailbox
	}
	return b.cfg.Terminal
}

// target prepares a check of the mailbox and the choice of the chat for the
// next question. The function it returns touches no state, so it can run beside
// Run. A dry run makes no mailbox, and only looks if a start could.
func (b *Bridge) target(ctx context.Context) func() (mailbox.Place, error) {
	t := mailbox.Target{
		Mailbox: b.mailbox(), Workspace: b.cfg.Workspace, Title: "kali-bridge",
		MayMake: !b.dry && b.cfg.Workspace != "" && time.Since(b.madeAt) >= b.makeWait, MakeErr: b.makeErr,
		Bot: b.cfg.Bot, Chat: b.cfg.Chat, LastBot: b.store.Bot, LastChat: b.store.Chat,
	}
	if b.dry && b.cfg.Workspace != "" {
		t.Instead = b.checkWorkspace
	}
	return func() (mailbox.Place, error) { return t.Find(ctx, b.orca) }
}

// checkWorkspace reports whether Orca has the workspace for a new mailbox. It
// makes nothing.
func (b *Bridge) checkWorkspace(ctx context.Context) error {
	list, more, err := b.orca.Workspaces(ctx)
	if err != nil {
		return err
	}
	want := filepath.Clean(b.cfg.Workspace)
	if slices.ContainsFunc(list, func(w orca.Workspace) bool { return filepath.Clean(w.Path) == want }) {
		return nil
	}
	if more {
		return errors.New("orca did not list all its workspaces, and mailbox_workspace is not in the part that it listed")
	}
	return errors.New("orca has no workspace at the path of mailbox_workspace, so a start cannot make the mailbox terminal")
}

// moved notes a new mailbox. The caller saves the state.
func (b *Bridge) moved(p mailbox.Place) {
	if p.Tried {
		b.madeAt, b.makeErr = time.Now(), p.MakeErr
	}
	if p.Mailbox == b.mailbox() {
		return
	}
	b.log.Info("new mailbox terminal", "old", b.mailbox(), "new", p.Mailbox)
	b.store.Mailbox, b.store.MailboxFor = p.Mailbox, b.cfg.Terminal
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
	b.log.Info("bridge started", "channel", b.cfg.Channel, "owners", b.cfg.count(roleOwner), "members", b.cfg.count(roleMember), "dry_run", b.dry)

	messages := make(chan kallisti.Message)
	fatal := make(chan error, 1)
	b.calls.Add(1)
	go func() {
		defer b.calls.Done()
		if err := b.listen(ctx, messages); err != nil {
			fatal <- err
		}
	}()
	b.servePosts(ctx)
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
		case r := <-b.desk.requests:
			b.acceptPost(ctx, r)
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
		var old []kallisti.Message
		err := b.untilServer(ctx, func() (err error) {
			old, _, err = b.server.History(ctx, b.cfg.Channel, 0)
			return err
		})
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
		s.Open = nil
		if q.Failed != nil {
			return b.unanswered(*q, sayUnknown)
		}
		b.tell(*q, sayUnknown)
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
	refused := 0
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
			} else {
				refused = 0
			}
		}, func(m kallisti.Message) { pass(sctx, m) })
		cancel()
		if ctx.Err() != nil {
			return nil
		}
		if missed != nil {
			err = missed
		}
		if time.Since(began) > time.Minute {
			fails = 0
		}
		wait := b.backoff(fails)
		if isDenied(err) {
			var last bool
			if wait, last = b.denied(&refused); last {
				return Stop{fmt.Errorf("the server refuses the access token: %w", err)}
			}
		}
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
	for pages := 1; ; pages++ {
		page, more, err := b.server.History(ctx, b.cfg.Channel, before)
		if err != nil {
			return err
		}
		missed = append(slices.Clone(page), missed...)
		if !more || len(page) == 0 || page[0].At < oldest || (before != 0 && page[0].ID >= before) {
			break
		}
		if pages == historyPages {
			b.log.Warn("too many missed messages: the older ones are skipped", "read", len(missed), "oldest", page[0].ID)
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
	b.note(m)
	text, by, why := gate(b.cfg, s.own(), m)
	if why != "" {
		if m.Channel == b.cfg.Channel {
			user, role := uint32(0), roleNone
			if m.AuthorID != nil {
				user, role = *m.AuthorID, b.cfg.role(*m.AuthorID)
			}
			level := slog.LevelDebug
			if why == aCode && m.ID > s.Floor {
				// It is from a user with a role, who gets no answer.
				level = slog.LevelInfo
			}
			b.log.Log(context.Background(), level, "message dropped", "message", m.ID, "user", user, "role", role, "access", "refuse", "reason", why)
		}
		return nil
	}
	if m.ID <= s.Floor || s.isHandled(m.ID) {
		return nil
	}
	role := b.cfg.role(*m.AuthorID)
	if now.Sub(time.UnixMilli(m.At)) > b.cfg.Limits.missedAge() {
		b.log.Info("message dropped", "message", m.ID, "reason", "too old", "user", *m.AuthorID, "role", role, "access", "refuse")
		return nil
	}
	if b.dry {
		what := "dry run: this message would go to the bot"
		if role != roleOwner {
			what = "dry run: this command would get an answer"
		}
		b.log.Info(what, "message", m.ID, "user", *m.AuthorID, "role", role, "access", "allow", "by", by, "chars", utf8.RuneCountInString(m.Text))
		s.Handled = append(s.Handled, handled{Message: m.ID, At: now})
		return nil
	}

	if role != roleOwner {
		return b.acceptMember(m.ID, *m.AuthorID, commandOf(text, b.cfg.Username), now)
	}
	b.names[*m.AuthorID] = m.Author
	return b.hear(m, text, by, now)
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
	for (s.Open == nil || s.Outage != nil || b.away) && !b.sending && !now.Before(b.askAfter) {
		q := b.next(now)
		if q == nil {
			break
		}
		// This is the only way to the bot, and the bot has the owner's tools. A
		// question can also come from an earlier run, with another configuration.
		why := ""
		if len(q.Missed) == 0 {
			why = b.barred(*q)
		} else if q.Missed = slices.DeleteFunc(q.Missed, func(m question) bool { return b.barred(m) != "" }); len(q.Missed) > 0 {
			*q = q.rebundle(q.Missed)
		} else {
			why = "no message of an owner"
		}
		switch {
		case why == "" && s.Outage != nil && !b.endsHere(*q):
			if err := b.hold(*q, now); err != nil {
				return err
			}
			continue
		case why == "" || why == noText:
			b.ask(ctx, *q)
			continue
		}
		b.log.Warn("question refused", "message", q.Message, "user", q.User, "role", b.cfg.role(q.User), "access", "refuse", "reason", why)
		s.unqueue(q.Message)
		if err := s.save(); err != nil {
			return err
		}
	}
	if !b.sending && len(s.Queue) == 0 {
		b.unproven = nil
	}
	if s.Outage != nil && !b.sending && !now.Before(b.probeAfter) {
		b.probe(ctx)
	}
	if !b.checking && !now.Before(b.checkAfter) && len(s.awaited()) > 0 {
		b.readMail(ctx)
	}
	b.readChats(ctx)
	b.launchMembers(ctx)
	return nil
}

const noText = "no text"

// endsHere reports whether the bridge itself can answer a question: an empty
// one, or a command while Orca is offline. Such a one is read again also when
// Orca does not run, because an edit can make it a question for the bot.
func (b *Bridge) endsHere(q question) bool {
	return len(q.Missed) == 0 && (q.empty() || b.commandIn(q) != cmdOther)
}

// barred returns why a question must not go to the bot, or "".
func (b *Bridge) barred(q question) string {
	switch {
	case b.cfg.role(q.User) != roleOwner:
		return "not an owner"
	case q.Unsure && !b.cfg.Unaddressed:
		return "not addressed"
	case q.empty():
		return noText
	}
	return ""
}

func (b *Bridge) post(p post) {
	b.posting = true
	reply := p.Reply
	if p.Unlinked {
		reply = 0
	}
	b.start(func() func() error {
		m, err := b.server.Post(context.Background(), b.cfg.Channel, reply, p.Text, p.Nonce)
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
		b.postFails, b.refusals, b.postDenied = 0, 0, 0
		s.Outbox = slices.DeleteFunc(s.Outbox, func(o post) bool { return o.Nonce == p.Nonce })
		s.posted(m.ID)
		b.noteOwn(m.ID, p.Text)
		if err = s.save(); err != nil {
			return err
		}
		b.log.Info("posted", "reply_to", p.Reply, "message", m.ID, "chars", utf8.RuneCountInString(p.Text))
		return b.checkOwnID(m)
	case isDenied(err):
		wait, last := b.denied(&b.postDenied)
		if last {
			return Stop{fmt.Errorf("the access token may not post: %w", err)}
		}
		b.postAfter = time.Now().Add(wait)
		b.log.Warn("post failed", "reply_to", p.Reply, "error", err, "retry_in", wait)
		return nil
	case kallisti.NoTarget(err) && !p.Unlinked:
		return b.unlink(p, err)
	case code == http.StatusBadRequest && b.refusals < maxRefusals:
		// This can be a rule about time, such as one post in 5 seconds for a new
		// account, and then a reply to a member can cause it.
		b.refusals++
	case code == http.StatusBadRequest && !p.Unlinked:
		return b.unlink(p, err)
	case code >= 400 && code < 500 && code != http.StatusTooManyRequests && code != http.StatusRequestTimeout:
		b.postFails = 0
		b.log.Error("the server refused a post; the rest of that answer is dropped", "reply_to", p.Reply, "error", err)
		s.Outbox = slices.DeleteFunc(s.Outbox, func(o post) bool { return o.Reply == p.Reply })
		if p.Text == sayNotTaken {
			b.refusals = 0
			return s.save()
		}
		// It goes before the other answers, and a 400 does not hold them again.
		s.Outbox = slices.Insert(s.Outbox, 0, post{Reply: p.Reply, Text: sayNotTaken, Nonce: rand.Text(), At: wall(time.Now()), Unlinked: true})
		return s.save()
	case code == http.StatusTooManyRequests:
		b.pauseMembers()
	}
	wait := b.backoff(b.postFails)
	b.postFails++
	b.postAfter = time.Now().Add(wait)
	b.log.Warn("post failed", "reply_to", p.Reply, "error", err, "retry_in", wait)
	return nil
}

// unlink sends the rest of an answer without the link to its question, at once.
// The nonce stays the same: when an earlier try was stored after all, the server
// gives that message. The count of the 400s goes on, so after the last try with
// the link there is one without it.
func (b *Bridge) unlink(p post, err error) error {
	b.log.Warn("the server refused a reply; it goes without the link to its question", "reply_to", p.Reply, "error", err)
	for i := range b.store.Outbox {
		if o := &b.store.Outbox[i]; o.Reply == p.Reply {
			o.Unlinked = true
		}
	}
	return b.store.save()
}

// checkOwnID stops the bridge when its own account has a role.
func (b *Bridge) checkOwnID(m kallisti.Message) error {
	if m.AuthorID != nil && b.cfg.role(*m.AuthorID) != roleNone {
		return Stop{errors.New("the bridge's own account is in users or allowed_user_ids; remove it")}
	}
	return nil
}

// tell posts a word of the bridge about a question. The channel gets none for a
// question that may not be for the bot; the log has the failure. But an owner
// hears it when the turn for such a question failed: the bot never decided to
// stay silent.
func (b *Bridge) tell(q question, say string) {
	if q.Unsure && (q.Failed == nil || b.cfg.role(q.User) != roleOwner) {
		b.log.Info("nothing is said about an unaddressed message", "message", q.Message)
		return
	}
	b.store.enqueue(q.Message, time.Now(), say)
}

// drop answers a waiting question with a refusal.
func (b *Bridge) drop(q question, say string) error {
	if q.Failed != nil {
		return b.unanswered(q, sayFailed)
	}
	b.store.unqueue(q.Message)
	b.tell(q, say)
	return b.store.save()
}

// ask checks the target, reads the messages of a waiting question again, and
// then sends it.
func (b *Bridge) ask(ctx context.Context, q question) {
	s, find := b.store, b.target(ctx)
	recent := b.before(q)
	var ids []int64
	for _, m := range recent {
		ids = append(ids, m.id)
	}
	for _, m := range q.messages() {
		ids = append(ids, m.ids()...)
	}
	b.sending = true
	b.start(func() func() error {
		p, err := find()
		var there map[int64]kallisti.Message
		var unread error
		if err == nil || b.endsHere(q) {
			// This is the last step before the send, because the owner can take
			// the question back until then.
			there, unread = b.reread(ctx, ids)
		}
		return func() error {
			b.sending = false
			b.moved(p)
			if ctx.Err() != nil {
				return s.save()
			}
			if q.Failed != nil && s.find(q.key()) == nil {
				return s.save() // The answer to the first attempt came.
			}
			if there != nil {
				var back bool
				var err error
				if q, back, err = b.takeBack(q, there); back || err != nil {
					return err
				}
			}
			// The owner may have taken it back or repaired it, so it waits.
			wait := func() error {
				delay := b.backoff(b.askFails)
				b.askFails++
				b.askAfter = time.Now().Add(delay)
				b.log.Warn("a question could not be read again and waits", "message", q.Message, "error", unread, "retry_in", delay)
				return s.save()
			}
			keep := queueAge
			if q.Unsure {
				keep = b.cfg.Limits.missedAge()
			}
			if time.Since(q.At) > keep {
				return b.drop(q, sayExpired)
			}
			if unread != nil && b.endsHere(q) {
				return wait()
			}
			if s.Outage != nil {
				return b.hold(q, time.Now())
			}
			if err != nil && (orca.NotRunning(err) || s.Open == nil) {
				b.log.Error(notReady(err), "message", q.Message, "error", err)
				if orca.NotRunning(err) {
					if q.Failed != nil {
						b.probeLater(time.Now()) // It stays in the queue.
						return s.save()
					}
					return b.hold(q, time.Now())
				}
				return b.drop(q, sayRefused)
			}
			b.away = false
			if s.Open != nil {
				return s.save() // Orca runs, so this one waits for its turn.
			}
			if n := b.next(time.Now()); q.Unsure && n != nil && !n.Unsure {
				return s.save() // A clear question came, and goes first.
			}
			if unread != nil {
				return wait()
			}
			b.askFails = 0
			recent = b.context(recent, there)
			// From here until the id is saved, the result of the send is unknown.
			open := q
			open.Sent, open.Mailbox, open.CatchUp = time.Now(), p.Mailbox, len(q.Missed) > 0
			if q.Failed != nil {
				open.Text, open.Files, open.Missed = "", nil, nil // There is no third attempt.
			}
			s.unqueue(q.Message)
			s.Open = &open
			if err := s.save(); err != nil {
				return err
			}
			if b.deadBox == p.Mailbox {
				b.deadBox = "" // It is back.
			}
			b.send(q, p, recent)
			return nil
		}
	})
}

func (b *Bridge) send(q question, p mailbox.Place, recent []said) {
	b.sending = true
	body := questionBody(b.cfg.Channel, q, recent...)
	if b.PostCommand != "" {
		body = strings.Replace(body, postCommand, "`"+b.PostCommand+"`", 1)
	}
	b.start(func() func() error {
		// A stop of the bridge must not cut a send in the middle.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		sent, err := b.orca.Send(ctx, p.Mailbox, b.cfg.Bot, p.Chat, subject, body)
		return func() error {
			b.sending = false
			s := b.store
			// Only an answer to the first attempt can close it in this time.
			closed := s.Open == nil
			if err != nil {
				b.log.Error("send failed", "message", q.Message, "error", err)
				s.Open = nil
				say := sayUnknown
				if orca.NotSent(err) {
					if orca.NotRunning(err) {
						if closed {
							return s.save()
						}
						if q.Failed != nil {
							s.Queue = append(s.Queue, q)
							b.probeLater(time.Now())
							return s.save()
						}
						return b.hold(q, time.Now())
					}
					say = sayRefused
				}
				b.unproven = nil
				if closed {
					return s.save()
				}
				if q.Failed != nil {
					if say == sayRefused {
						say = sayFailed
					}
					return b.unanswered(q, say)
				}
				b.tell(q, say)
				return s.save()
			}
			b.unproven = nil
			s.Bot, s.Chat = b.cfg.Bot, sent.Chat
			b.log.Info("question sent", "message", q.Message, "question", sent.ID, "addressed", !q.Unsure, "second", q.Failed != nil)
			if closed {
				return s.save()
			}
			// The wait for an answer starts when orca has the question.
			s.Open.ID, s.Open.Chat, s.Open.Sent = sent.ID, sent.Chat, time.Now()
			b.recheck, b.checkAfter = true, time.Time{}
			if q.Unsure {
				// The next question does not wait for this one.
				s.Late = append(s.Late, *s.Open)
				s.Open = nil
			}
			return s.save()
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
	for _, q := range b.store.awaited() {
		for _, a := range q.attempts() {
			from := a.Mailbox
			if from == "" {
				from = b.cfg.Terminal
			}
			if from == box && from != b.deadBox {
				wait = true
				continue
			}
			// The text that a failed turn left in the chat is no answer.
			if a.ID == q.ID {
				lost = append(lost, q)
			}
			if from != "" && !slices.Contains(boxes, from) {
				boxes = append(boxes, from)
			}
		}
	}
	begin, patience := time.Now(), b.mailWait
	if old := b.oldWaits; !old.IsZero() {
		if left := old.Sub(begin); left > 0 {
			patience = min(patience, max(left, b.tick))
		} else {
			b.oldWaits, b.recheck = time.Time{}, true
		}
	}
	b.checking = true
	all := b.recheck || !b.overdue.IsZero() && begin.Sub(b.overdue) < b.faultWait
	b.recheck = false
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
			b.checking = false
			switch {
			case orca.Gone(err):
				b.log.Warn("the mailbox terminal is gone", "terminal", box)
				b.deadBox = box
			case err != nil:
				b.mailFailed(ctx, err)
			case !wait && b.recheck:
				// A question was sent during this look, and the present mailbox can
				// have its answer. So the next look does not wait.
			case lostErr != nil && !wait:
				b.mailFailed(ctx, lostErr)
			default:
				b.checkFails, b.away = 0, false
				if lostErr == nil && (all || !wait) {
					b.looked, b.overdue = begin, time.Time{}
				}
				if lostErr != nil {
					b.log.Debug("a chat could not be read", "error", lostErr)
				}
				if !wait && b.store.Open != nil {
					b.checkAfter = time.Now().Add(5 * b.tick)
				} else if !wait {
					// Only late answers are missing, and that can take a day.
					b.checkAfter = time.Now().Add(60 * b.tick)
				} else if !all || lostErr != nil {
					// A wait that ends at once must not make a busy loop, also when it
					// gives the same mail each time.
					b.checkAfter = time.Now().Add(b.tick)
				}
			}
			for _, m := range append(mail, fresh...) {
				if err := b.answer(ctx, m); err != nil {
					return err
				}
			}
			for _, t := range ended {
				// An end with no text can also be a turn that just begins.
				q := b.store.find(t.q.ID)
				if q == nil || q.ID != t.q.ID || t.text == "" && time.Since(t.q.Sent) < time.Minute {
					continue
				}
				if q.Ended {
					// No mail can come to its mailbox any more.
					b.store.settle(t.q.ID)
					if err := b.store.save(); err != nil {
						return err
					}
					continue
				}
				if t.q.Unsure {
					t.text = ""
				}
				if err := b.deliver(t.q, t.text, ""); err != nil {
					return err
				}
			}
			return b.giveUp(unread)
		}
	})
}

// giveUp closes the questions whose answer nobody can read any more: no mail
// can come, and two looks with a pause found that the chat does not work and no
// longer shows the question. The newest text there can belong to another one.
func (b *Bridge) giveUp(ids []string) error {
	b.unread.Keep(ids)
	for _, id := range ids {
		q := b.store.find(id)
		// A question that was just sent can still be on its way to the chat.
		if q == nil || q.ID != id || time.Since(q.Sent) < time.Minute {
			continue
		}
		if !b.unread.Stays(id, time.Now(), 5*b.tick) {
			continue
		}
		if q.Noted == "" {
			b.log.Warn("the answer cannot be read", "message", q.Message, "question", id)
		}
		if !q.Ended {
			b.tell(*q, sayUnread)
		}
		b.store.settle(id)
		if err := b.store.save(); err != nil {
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

// readLost looks for answers to questions whose mailbox is gone. unread has the
// ids that a chat that does not work no longer shows.
func (b *Bridge) readLost(ctx context.Context, boxes []string, lost []question) (mail []orca.Message, ended []turn, unread []string, failed error) {
	var asked []mailbox.Asked
	for _, q := range lost {
		asked = append(asked, mailbox.Asked{ID: q.ID, Chat: q.Chat})
	}
	mail, turns, failed := mailbox.ReadLost(ctx, b.orca, b.lostWait, boxes, asked)
	for _, q := range lost {
		switch t, read := turns[q.ID]; {
		case t.Done:
			ended = append(ended, turn{q, t.Text})
		case read && !t.Found && !t.Working:
			unread = append(unread, q.ID)
		}
	}
	return mail, ended, unread, failed
}

func (b *Bridge) mailFailed(ctx context.Context, err error) {
	b.recheck = true
	b.away = orca.NotRunning(err)
	if ctx.Err() != nil {
		return
	}
	wait := b.backoff(b.checkFails)
	if b.away {
		wait = min(wait, maxProbeTicks*b.tick) // As the look for Orca itself.
	}
	b.checkFails++
	b.checkAfter = time.Now().Add(wait)
	b.log.Warn("mail check failed", "error", err, "retry_in", wait)
}

// answer handles one mail. Only mail from the chat that got the question, with
// that question's id, counts, and Orca's notice about that question.
func (b *Bridge) answer(ctx context.Context, m orca.Message) error {
	if b.repeated(m) {
		return nil
	}
	q := b.store.find(m.ThreadID)
	if q != nil && orca.AnswerFor(m, m.ThreadID, q.chat(m.ThreadID)) {
		return b.deliver(*q, m.Body, m.ID)
	}
	if q == nil || !orca.NoticeFor(m, m.ThreadID, q.chat(m.ThreadID)) {
		b.log.Debug("mail for no open question", "mail", m.ID)
		return nil
	}
	// Orca sends a notice one time, at the end of the turn that got the question.
	// When more questions come into a running turn, that is before the bot
	// answers, and the answer follows. So a notice never closes a question.
	failed := orca.TurnFailed(m)
	switch {
	case q.Ended || m.ThreadID != q.ID:
		return nil // The second is about a first attempt, which is known.
	case q.Unsure && !failed:
		// Text that the bot wrote only in its own chat is not for the channel.
		return b.unanswered(*q, "")
	case b.noticed[q.ID] == nil:
		b.log.Info("orca says that a turn ended with no answer", "message", q.Message, "question", q.ID, "failed", failed)
		b.noticed[q.ID] = &mailbox.Look{Failed: failed}
	}
	return nil
}

// hasAnswer notes that a question has its answer, from the mail with this id. An answer
// to either attempt counts.
func (b *Bridge) hasAnswer(q question, mail string) {
	var asked []mailbox.Asked
	for _, a := range q.attempts() {
		asked = append(asked, mailbox.Asked{ID: a.ID, Chat: a.Chat})
	}
	b.answered.Add(q.Message, mail, asked...)
}

// repeated reports whether m is a reply to a question that has its answer. Only
// the first reply is posted, so the log has one warning for each question with
// another one.
func (b *Bridge) repeated(m orca.Message) bool {
	message, repeated, warn := b.answered.Repeated(m)
	if warn {
		b.log.Warn("another reply to an answered question is not posted", "message", message, "question", m.ThreadID, "mail", m.ID, "chars", utf8.RuneCountInString(m.Body))
	}
	return repeated
}

// readChats looks at the chat of each question in noticed, until two looks find
// that the bot has ended.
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
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			t, err := b.orca.Turn(ctx, chat, id)
			return func() error {
				ended, retry := l.End(t, err, time.Now(), 5*b.tick, b.backoff)
				q := b.store.find(id)
				if q == nil || q.Ended {
					return nil // The answer came.
				}
				if err != nil {
					b.log.Warn("a chat could not be read", "question", id, "error", err, "retry_in", retry)
					return nil
				}
				if !ended {
					return nil
				}
				if l.Failed && b.checkFails > 0 {
					return nil // An answer can be in the mail that cannot be read now.
				}
				delete(b.noticed, id)
				if l.Failed {
					return b.failed(*q)
				}
				if !t.Found {
					return b.unanswered(*q, sayUnread)
				}
				// The bot may have answered in its chat and not by mail.
				if bottext.Reaction(t.Text) == "" && len(split(t.Text, b.cfg.Limits.AnswerChars)) == 0 {
					return b.unanswered(*q, sayNothing)
				}
				return b.deliver(*q, t.Text, "")
			}
		})
	}
}

// failed handles a question whose turn failed, when its chat does not work. The
// first time it goes back to the queue, for one more attempt. The two looks at
// the chat were the pause before it. The text that the turn left in the chat is
// not finished, or an error of the model, so it is not posted.
func (b *Bridge) failed(q question) error {
	s := b.store
	again := q.Failed == nil && (!q.empty() || len(q.Missed) > 0)
	b.log.Warn("the turn of the bot failed", "message", q.Message, "question", q.ID, "retry", again)
	s.settle(q.ID)
	if q.Failed == nil {
		q.Failed = &attempt{q.ID, q.Chat, q.Mailbox}
		q.ID, q.Chat, q.Mailbox = "", "", ""
	}
	if !again {
		return b.unanswered(q, sayFailed)
	}
	s.Queue = append(s.Queue, q)
	return s.save()
}

// unanswered notes that the bot gave no answer that the bridge can read. The
// question stays with the late ones, because one can still come. An empty say
// leaves the channel without a word.
func (b *Bridge) unanswered(q question, say string) error {
	s := b.store
	s.settle(q.key())
	q.Ended, q.Text, q.Files, q.Missed = true, "", nil, nil
	s.Late = append(s.Late, q)
	b.log.Info("the bot ended with no answer", "message", q.Message, "question", q.key())
	if say != "" {
		b.tell(q, say)
	}
	return s.save()
}

// noted closes the wait for an answer after a text from the chat of the bot went out.
// The bot can work on after its turn, and then reply. So the question stays for the
// first reply by mail, and holds nothing up.
func (b *Bridge) noted(q question, print string) {
	s := b.store
	s.settle(q.key())
	q.Ended, q.Noted, q.Text, q.Files, q.Missed = true, print, "", nil, nil
	s.Late = append(s.Late, q)
	delete(b.noticed, q.ID)
}

// deliver closes a question and stores its answer in one save. mail is the id of the
// mail that had it, or "" when it is from the chat. Then one reply by mail can still
// follow it, see noted.
func (b *Bridge) deliver(q question, text, mail string) error {
	if b.reacting[q.Message] {
		if mail != "" {
			// The reaction is from the chat, or repeated would know this mail. So it is a
			// late reply, and the next look reads it again.
			b.recheck, b.checkAfter = true, time.Now().Add(b.tick)
		}
		return nil
	}
	print := bottext.Print(secrets, text)
	if mail != "" {
		b.hasAnswer(q, mail)
		if q.Noted == print {
			b.log.Info("a late reply is not posted, because the text from the chat was the same", "message", q.Message, "question", q.key())
			b.store.settle(q.key())
			return b.store.save()
		}
	}
	silent := strings.Contains(strings.ToUpper(secret.Clean(text)), silentForm)
	if emoji := bottext.Reaction(text); emoji != "" {
		b.react(q, emoji, mail, print)
		return nil
	}
	if q.Unsure && (strings.TrimSpace(text) == "NO_REPLY" || bottext.FormWord.MatchString(secret.Clean(text))) {
		text = ""
	}
	if q.Noted != "" && strings.TrimSpace(text) == "NO_REPLY" {
		text = ""
	}
	parts := split(text, b.cfg.Limits.AnswerChars)
	if secrets.In(text) {
		b.log.Warn("a secret was removed from an answer", "message", q.Message, "question", q.ID)
	}
	b.log.Info("answer", "message", q.Message, "question", q.ID, "chars", utf8.RuneCountInString(text), "parts", len(parts), "seconds", int(time.Since(q.Sent).Seconds()), "from_chat", mail == "")
	// The bot can find that nothing from an outage needs an answer any more, and the
	// channel can have a text from its chat already.
	if len(parts) == 0 && (q.Unsure || q.Noted != "" || q.CatchUp && bottext.FormWord.MatchString(secret.Clean(text))) {
		what := "nothing to post"
		if silent {
			what = "the bot stays silent"
		}
		b.log.Info(what, "message", q.Message, "question", q.key())
	} else if len(parts) == 0 || strings.TrimSpace(text) == "NO_REPLY" {
		parts = []string{sayNothing}
	}
	if mail == "" {
		b.noted(q, print)
	} else {
		b.store.settle(q.key())
	}
	b.store.enqueue(q.Message, time.Now(), parts...)
	return b.store.save()
}

// react closes a question with a reaction. A stop before the end of the call
// repeats it, which changes nothing in the channel.
func (b *Bridge) react(q question, emoji, mail, print string) {
	b.reacting[q.Message] = true
	id := q.key()
	b.start(func() func() error {
		err := b.server.React(context.Background(), b.cfg.Channel, q.Message, emoji)
		return func() error {
			delete(b.reacting, q.Message)
			if b.store.find(id) == nil {
				return nil
			}
			b.log.Info("answer is a reaction", "message", q.Message, "question", id)
			if err != nil {
				b.log.Warn("reaction failed", "message", q.Message, "error", err)
				b.tell(q, emoji) // A clear question always gets an answer.
			}
			if mail == "" {
				b.noted(q, print)
			} else {
				b.store.settle(id)
			}
			return b.store.save()
		}
	})
}

// tooOld reports whether the wait for an answer is over: it took longer than limit,
// and all mail was read after that. An answer can be in the mailbox although no check
// brought it. The look at the mail gets no more than faultWait.
func (b *Bridge) tooOld(q question, limit time.Duration, now time.Time) bool {
	if now.Sub(q.Sent) <= limit || b.reacting[q.Message] {
		return false
	}
	if b.looked.After(q.Sent.Add(limit)) {
		return true
	}
	if b.overdue.IsZero() {
		b.overdue = now
	}
	return now.Sub(b.overdue) >= b.faultWait
}

// expire stops the wait for an answer that takes too long. The next question
// can go then, and a late answer is still posted.
func (b *Bridge) expire() error {
	s, now := b.store, time.Now()
	changed := false
	if q := s.Open; q != nil && q.ID != "" && b.tooOld(*q, b.cfg.Limits.answerWait(), now) {
		b.log.Warn("no answer in time", "message", q.Message, "question", q.ID)
		s.enqueue(q.Message, now, sayWaiting)
		s.Late = append(s.Late, *q)
		s.Open = nil
		changed = true
	}
	n := len(s.Late)
	s.Late = slices.DeleteFunc(s.Late, func(q question) bool { return b.tooOld(q, lateAge, now) })
	for len(s.Late) > maxLate {
		// One that has a text from the chat waits for nothing, so it goes first.
		i := slices.IndexFunc(s.Late, func(q question) bool { return q.Noted != "" })
		if i < 0 {
			i = max(0, slices.IndexFunc(s.Late, func(q question) bool { return q.Unsure }))
		}
		s.Late = slices.Delete(s.Late, i, i+1)
	}
	if s.Outage != nil && s.Outage.trim(b.cfg.Limits, now) {
		b.log.Warn("messages from an outage are too old and are dropped", "lost", s.Outage.Lost)
		changed = true
	}
	if changed || len(s.Late) != n {
		return s.save()
	}
	return nil
}
