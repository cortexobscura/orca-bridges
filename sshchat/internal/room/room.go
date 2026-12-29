package room

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// Config is what the room needs from the configuration of the bridge.
type Config struct {
	// Server is a host and a port.
	Server  string
	HostKey Fingerprint
	Key     Key
	// Name is the name in the room. The server should reserve it for Key.
	Name string
	// Owners are the only keys whose lines the bridge passes on.
	Owners []Fingerprint
	// For reports whether the text of an owner is for the bridge. Without it all is.
	For func(text string) bool
}

var nameForm = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,16}$`)

// ValidName reports whether the server can give this name.
func ValidName(s string) bool { return nameForm.MatchString(s) && s != "-" }

// The results of Post, other than nil.
var (
	// ErrNotSent says that nothing went out, so a later try is safe.
	ErrNotSent = errors.New("the line was not sent")
	// ErrRejected says that the server dropped the line.
	ErrRejected = errors.New("the server rejected the line")
	// ErrUnknown says that the line can be in the room or not.
	ErrUnknown = errors.New("it is not known if the line arrived")
)

const (
	// confirmWait is how long the bridge waits for its own private message.
	confirmWait = 10 * time.Second
	// claimWait is between two tries to get the name back.
	claimWait = 10 * time.Second
	// takeWait is how long a post waits for a connection.
	takeWait = 5 * time.Second
	// A server that is away is tried again after a second, and then more slowly.
	retryMin, retryMax = time.Second, time.Minute
	// A connection that held so long starts the waits from the beginning.
	goodTime = time.Minute
	maxHeard = 64
	// fresh is the most time between the writing of a line and the bot. Each checkEvery
	// the bridge proves again how old a new line can be. See Said.
	fresh      = 30 * time.Second
	checkEvery = 10 * time.Second
	// The timers of Go can stand still while the computer sleeps. So nothing waits for
	// longer than this without a look at the clock.
	lookEvery = time.Second
)

// Said is a new public line of an owner.
type Said struct {
	Text string
	// After is a time before which the line was not written, by the clock of this
	// computer: the bridge sent its own message then, and got it back before the line.
	After time.Time
	// Limit is how long after that the line counts as new.
	Limit time.Duration
}

// Fresh reports whether the line is still new. A line can wait in the network, in the
// system or in the bridge for as long as the computer sleeps or the network stands.
func (s Said) Fresh(now time.Time) bool { return since(s.After, now) <= s.Limit }

// since is the longer of the times that the two clocks give. The monotonic one can
// stand still in a sleep, and the other one can be set. When that one was set back, the
// time is not known, and so it is very long.
func since(t, now time.Time) time.Duration {
	return longer(now.Round(0).Sub(t.Round(0)), now.Sub(t))
}

func longer(wall, monotonic time.Duration) time.Duration {
	if wall < -time.Second {
		return math.MaxInt64
	}
	return max(wall, monotonic)
}

// Room keeps the bridge in the room.
type Room struct {
	cfg   Config
	log   *slog.Logger
	heard chan Said
	posts chan post
	ready atomic.Bool

	// Timing, which tests make short.
	confirmWait, claimWait, takeWait, retryMin, window, fresh, checkEvery time.Duration
	clock                                                                 func() time.Time
}

type post struct {
	ctx  context.Context
	text string
	done chan error
}

// New prepares a room. Run connects.
func New(c Config, log *slog.Logger) *Room {
	return &Room{cfg: c, log: log, heard: make(chan Said, maxHeard), posts: make(chan post),
		confirmWait: confirmWait, claimWait: claimWait, takeWait: takeWait, retryMin: retryMin, window: paceWindow,
		fresh: fresh, checkEvery: checkEvery, clock: time.Now}
}

// Heard gives each new public line of an owner. The one who takes it must look again
// if it is fresh.
func (r *Room) Heard() <-chan Said { return r.heard }

// Ready reports whether the bridge is in the room under its name.
func (r *Room) Ready() bool { return r.ready.Load() }

// Run stays in the room until ctx ends. It returns only an error that a new
// connection cannot repair.
func (r *Room) Run(ctx context.Context) error {
	for fails := 0; ; fails++ {
		began := time.Now()
		err := r.visit(ctx)
		r.ready.Store(false)
		if errors.Is(err, ErrHostKey) {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(began) > goodTime {
			fails = 0
		}
		wait := min(r.retryMin<<min(fails, 16), retryMax)
		r.log.Warn("not connected; what is written in the room now is lost for the bridge", "error", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// Post writes one line of an answer in the room. After ErrUnknown the caller must
// not send it again.
func (r *Room) Post(ctx context.Context, text string) error {
	if !sendable(text) {
		return ErrRejected
	}
	p := post{ctx, text, make(chan error, 1)}
	select {
	case r.posts <- p:
		return <-p.done
	case <-ctx.Done():
	case <-time.After(r.takeWait):
	}
	return ErrNotSent
}

// matters drops at once what no part of the bridge looks at. The lines of a
// stranger are among them, so they cannot fill the place of others.
func (r *Room) matters(l line) bool {
	switch l.kind {
	case kindPublic:
		return r.owner(l.from)
	case kindPrivate:
		return r.owner(l.from) || l.from == r.cfg.Key.Fingerprint()
	case kindSystem:
		return true
	case kindAnnounce:
		return r.namesUs(l.text)
	}
	return false
}

func (r *Room) owner(f Fingerprint) bool { return f != "" && slices.Contains(r.cfg.Owners, f) }

func (r *Room) namesUs(text string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(r.cfg.Name))
}

// visit is one connection. One goroutine has all of it.
//
// The bridge writes a private message with a new random word to its own name. The
// server handles the lines of a client only after it gave it the old lines of the
// room, and in their order. So when this message comes back from the bridge's own
// key, three things are sure: all before it is old, the bridge has its name, and
// each line it wrote before was handled. No clock and no prose of the server is
// needed for that.
//
// A fourth thing follows: what comes after this message was written after the bridge
// sent it. So the bridge knows for each line how old it can be, wherever the line
// waited, and needs only its own clock.
type visit struct {
	*Room
	conn *conn
	pace pace
	// named is true while the bridge has its name. Only then it hears and writes.
	named bool
	// word is the random word of the last private message, and back says that it came.
	word string
	back bool
	// rejected counts the lines that the server refused.
	rejected int
	// doubt is after a word of the server that can be about the bridge's name, until the
	// private message comes back. held has the lines of owners from that time.
	doubt bool
	held  []Said
	// asked has the last private messages that did not come back. Each can still come
	// after a stall, and proves the same then. proven is when the last one that came
	// back went out.
	asked  []asked
	proven time.Time
	// told is after a word of the server that can be an answer to the last private
	// message. Without one the bridge has no reason to think that its name is gone.
	told bool
	// joined is after the first answer of the server, and so after the old lines.
	joined bool
}

type asked struct {
	word string
	sent time.Time
}

func (r *Room) visit(ctx context.Context) error {
	c, err := dial(ctx, r.cfg, r.log, r.matters)
	if err != nil {
		return err
	}
	defer c.close()
	v := &visit{Room: r, conn: c, pace: pace{window: r.window}, told: true}
	return v.run(ctx)
}

func (v *visit) run(ctx context.Context) error {
	for tries := 0; ; {
		if !v.named {
			if err := v.claim(ctx, tries); err != nil {
				return err
			}
			tries++
			continue
		}
		tries = 0
		// A post starts only when its first two lines can go one after the other, so that
		// the name is proven right before the text. A check leaves room for a post, or
		// a stranger who changes a name again and again could hold all posts back.
		now, posts := time.Now(), v.posts
		if v.pace.wait(now, 2, MaxLine, true) > 0 {
			posts = nil
		}
		wait := v.pace.wait(now, 2, 0, false)
		if wait == 0 && (v.doubt || since(v.proven, v.clock()) >= v.checkEvery) {
			select {
			case p := <-posts:
				p.done <- v.post(p.ctx, p.text)
			default:
				if err := v.check(ctx); err != nil {
					return err
				}
			}
			continue
		}
		if wait == 0 {
			wait = min(lookEvery, v.checkEvery)
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		case l, open := <-v.conn.lines:
			if !open {
				t.Stop()
				return v.conn.err
			}
			v.handle(l)
		case p := <-posts:
			p.done <- v.post(p.ctx, p.text)
		}
		t.Stop()
	}
}

// check proves the name and the age of new lines again.
func (v *visit) check(ctx context.Context) error {
	before := v.rejected
	ok, err := v.confirm(ctx)
	if err == nil && !ok && v.rejected == before {
		v.lose()
	}
	return err
}

// claim takes the name, which the bridge does not have after a login as Guest<N> or
// after a rename. When it has it already, the server only says so. When the server said
// nothing at all, the private message is enough: the network can stand still, and each
// more line counts for the limit of the server when it goes on.
func (v *visit) claim(ctx context.Context, tries int) error {
	if tries > 0 {
		if err := v.await(ctx, v.claimWait, &v.named); err != nil || v.named {
			return err
		}
	}
	if v.told {
		if _, err := v.write(ctx, "/nick "+v.cfg.Name, false); err != nil {
			return err
		}
	}
	if _, err := v.confirm(ctx); err != nil || v.named {
		return err
	}
	if tries%30 == 0 {
		v.log.Warn("the bridge does not have its name, so it neither hears nor answers; it tries again. somebody else can have the name, or an operator muted the bridge", "name", v.cfg.Name, "retry_in", v.claimWait)
	}
	return nil
}

func (v *visit) lose() {
	v.named = false
	v.ready.Store(false)
	if len(v.held) > 0 {
		v.log.Warn(lostLine, "lines", len(v.held))
	}
	v.held = nil
	v.log.Warn("the bridge's own message did not come back, so it neither hears nor answers for now. it lost its name, an operator muted it, or the network is slow", "name", v.cfg.Name)
}

const lostLine = "a line of an owner is lost, because the bridge could not prove its name at that time"

// prove takes a private message of the bridge that came back, also a late one. The
// server handled it after all that came before it, so the name is right.
func (v *visit) prove(i int) {
	a := v.asked[i]
	v.asked = v.asked[i+1:]
	v.back = v.back || a.word == v.word
	v.proven, v.doubt, v.joined = a.sent, false, true
	v.pace.answered(time.Now())
	for _, said := range v.held {
		v.pass(said)
	}
	v.held = nil
	if !v.named {
		v.named = true
		v.ready.Store(true)
		v.log.Info("in the room", "name", v.cfg.Name)
	}
}

// handle takes one line.
func (v *visit) handle(l line) {
	switch l.kind {
	case kindPublic:
		if !v.owner(l.from) {
			return
		}
		if v.cfg.For != nil && !v.cfg.For(l.text) {
			v.log.Debug("a line of an owner is not for the bridge")
			return
		}
		if !v.named && v.joined {
			v.log.Warn(lostLine, "lines", 1)
			return
		}
		if !v.named {
			v.log.Debug("a line from before the bridge was there under its name is dropped")
			return
		}
		said := Said{l.text, v.proven, v.fresh}
		if !v.doubt {
			v.pass(said)
		} else if len(v.held) < maxHeard {
			v.held = append(v.held, said)
		} else {
			v.log.Error("too many lines of owners wait, and one is dropped")
		}
	case kindPrivate:
		i := slices.IndexFunc(v.asked, func(a asked) bool { return a.word == l.text })
		if i >= 0 && l.from == v.cfg.Key.Fingerprint() && strings.EqualFold(l.name, v.cfg.Name) {
			v.prove(i)
		} else if v.owner(l.from) {
			v.log.Info("a private message of an owner is ignored; the bridge answers only in the room")
		}
	case kindSystem:
		// It is for the bridge alone, so it is never one of the old lines.
		v.told, v.joined = true, true
		v.pace.answered(time.Now())
		if strings.HasPrefix(l.text, "Message rejected:") {
			v.rejected++
			v.pace.hold(time.Now())
			v.log.Warn("the server rejected a line", "reason", l.text)
		}
	case kindAnnounce:
		v.doubt, v.told = true, true
	}
}

// pass gives a line on when it is surely new.
func (v *visit) pass(said Said) {
	if !said.Fresh(v.clock()) {
		v.log.Warn("a line of an owner is dropped, because it can be old: the computer slept, or the network stood still")
		return
	}
	select {
	case v.heard <- said:
	default:
		v.log.Error("too many lines of owners wait, and one is dropped")
	}
}

// pause waits, and handles what comes.
func (v *visit) pause(ctx context.Context, d time.Duration) error {
	return v.await(ctx, d, new(bool))
}

// await is a pause that ends early when done is true.
func (v *visit) await(ctx context.Context, d time.Duration, done *bool) error {
	t := time.NewTimer(d)
	defer t.Stop()
	for !*done {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		case l, open := <-v.conn.lines:
			if !open {
				return v.conn.err
			}
			v.handle(l)
		}
	}
	return nil
}

// turn waits until a line of this size can go.
func (v *visit) turn(ctx context.Context, bytes int, answer bool) error {
	for {
		d := v.pace.wait(time.Now(), 1, bytes, answer)
		if d == 0 {
			return ctx.Err()
		}
		if err := v.pause(ctx, d); err != nil {
			return err
		}
	}
}

func (v *visit) send(text string) error {
	v.pace.add(time.Now(), len(text))
	_, err := v.conn.in.Write([]byte(text + "\n"))
	return err
}

// write sends one line when its time comes. began is false when nothing of it went
// out. An answer does not go out when the name came in doubt in the meantime.
func (v *visit) write(ctx context.Context, text string, answer bool) (began bool, err error) {
	if err = v.turn(ctx, len(text), answer); err != nil {
		return false, err
	}
	if answer && v.doubt {
		return false, errors.New("the name is in doubt")
	}
	return true, v.send(text)
}

// confirm writes the private message to the bridge's own name, and reports whether
// it came back.
func (v *visit) confirm(ctx context.Context) (bool, error) {
	v.word, v.back, v.told = rand.Text(), false, false
	defer func() { v.word = "" }()
	text := "/msg " + v.cfg.Name + " " + v.word
	if err := v.turn(ctx, len(text), false); err != nil {
		return false, err
	}
	// The time is from before the write, so that it is never too late. No more messages
	// than the pace allows can be on the way.
	v.asked = append(v.asked, asked{v.word, v.clock()})
	v.asked = v.asked[max(0, len(v.asked)-paceLines):]
	if err := v.send(text); err != nil {
		return false, err
	}
	err := v.await(ctx, v.confirmWait, &v.back)
	return v.back, err
}

// post writes a line between two confirms. The first proves the name, and the
// second that the server handled the line.
func (v *visit) post(ctx context.Context, text string) error {
	before := v.rejected
	ok, err := v.confirm(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	if !ok {
		if v.rejected == before {
			v.lose()
		}
		return ErrNotSent
	}
	before = v.rejected
	if began, err := v.write(ctx, text, true); !began {
		return fmt.Errorf("%w: %w", ErrNotSent, err)
	} else if err != nil {
		return fmt.Errorf("%w: %w", ErrUnknown, err)
	}
	// A stop of the bridge does not end this wait: the answer is on its way.
	ok, err = v.confirm(context.WithoutCancel(ctx))
	rejected := v.rejected - before
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrUnknown, err)
	case ok && rejected == 0:
		return nil
	case ok || rejected > 1:
		// The confirm came back, so the refusal was for the text. Or both were refused.
		return ErrRejected
	case rejected == 0:
		v.lose()
	}
	return ErrUnknown
}
