package room

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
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
)

// Room keeps the bridge in the room.
type Room struct {
	cfg   Config
	log   *slog.Logger
	heard chan string
	posts chan post
	ready atomic.Bool

	// Timing, which tests make short.
	confirmWait, claimWait, takeWait, retryMin, window time.Duration
}

type post struct {
	ctx  context.Context
	text string
	done chan error
}

// New prepares a room. Run connects.
func New(c Config, log *slog.Logger) *Room {
	return &Room{cfg: c, log: log, heard: make(chan string, maxHeard), posts: make(chan post),
		confirmWait: confirmWait, claimWait: claimWait, takeWait: takeWait, retryMin: retryMin, window: paceWindow}
}

// Heard gives the text of each new public line of an owner.
func (r *Room) Heard() <-chan string { return r.heard }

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
	// doubt is after a word of the server that can be about the bridge's name.
	doubt bool
}

func (r *Room) visit(ctx context.Context) error {
	c, err := dial(ctx, r.cfg, r.log, r.matters)
	if err != nil {
		return err
	}
	defer c.close()
	v := &visit{Room: r, conn: c, pace: pace{window: r.window}}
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
		if v.doubt {
			v.doubt = false
			before := v.rejected
			ok, err := v.confirm(ctx)
			if err != nil {
				return err
			}
			if !ok && v.rejected == before {
				v.lose()
			}
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case l, open := <-v.conn.lines:
			if !open {
				return v.conn.err
			}
			v.handle(l)
		case p := <-v.posts:
			p.done <- v.post(p.ctx, p.text)
		}
	}
}

// claim takes the name, which the bridge does not have after a login as Guest<N> or
// after a rename. When it has it already, the server only says so.
func (v *visit) claim(ctx context.Context, tries int) error {
	if tries > 0 {
		if err := v.pause(ctx, v.claimWait); err != nil {
			return err
		}
	}
	if _, err := v.write(ctx, "/nick "+v.cfg.Name, false); err != nil {
		return err
	}
	ok, err := v.confirm(ctx)
	if err != nil {
		return err
	}
	if ok {
		v.named, v.doubt = true, false
		v.ready.Store(true)
		v.log.Info("in the room", "name", v.cfg.Name)
		return nil
	}
	if tries%30 == 0 {
		v.log.Warn("the bridge does not have its name, so it neither hears nor answers; it tries again", "name", v.cfg.Name, "retry_in", v.claimWait)
	}
	return nil
}

func (v *visit) lose() {
	v.named = false
	v.ready.Store(false)
	v.log.Warn("the bridge lost its name", "name", v.cfg.Name)
}

// handle takes one line.
func (v *visit) handle(l line) {
	switch l.kind {
	case kindPublic:
		if !v.owner(l.from) {
			return
		}
		if !v.named {
			v.log.Debug("a line from before the bridge was there under its name is dropped")
			return
		}
		select {
		case v.heard <- l.text:
		default:
			v.log.Error("too many lines of owners wait, and one is dropped")
		}
	case kindPrivate:
		if v.word != "" && l.from == v.cfg.Key.Fingerprint() && l.text == v.word && strings.EqualFold(l.name, v.cfg.Name) {
			v.back = true
		} else if v.owner(l.from) {
			v.log.Info("a private message of an owner is ignored; the bridge answers only in the room")
		}
	case kindSystem:
		if strings.HasPrefix(l.text, "Message rejected:") {
			v.rejected++
			v.pace.hold(time.Now())
			v.log.Warn("the server rejected a line", "reason", l.text)
		}
	case kindAnnounce:
		v.doubt = true
	}
}

// pause waits, and handles what comes.
func (v *visit) pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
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
}

// write sends one line when its time comes. began is false when nothing of it went
// out.
func (v *visit) write(ctx context.Context, text string, answer bool) (began bool, err error) {
	for {
		d := v.pace.wait(time.Now(), len(text), answer)
		if d == 0 {
			break
		}
		if err = v.pause(ctx, d); err != nil {
			return false, err
		}
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	v.pace.add(time.Now(), len(text))
	_, err = v.conn.in.Write([]byte(text + "\n"))
	return true, err
}

// confirm writes the private message to the bridge's own name, and reports whether
// it came back.
func (v *visit) confirm(ctx context.Context) (bool, error) {
	v.word, v.back = rand.Text(), false
	defer func() { v.word = "" }()
	if _, err := v.write(ctx, "/msg "+v.cfg.Name+" "+v.word, false); err != nil {
		return false, err
	}
	t := time.NewTimer(v.confirmWait)
	defer t.Stop()
	for !v.back {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-t.C:
			return false, nil
		case l, open := <-v.conn.lines:
			if !open {
				return false, v.conn.err
			}
			v.handle(l)
		}
	}
	return true, nil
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
