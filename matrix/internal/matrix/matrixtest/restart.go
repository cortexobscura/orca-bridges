package matrixtest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/cortexobscura/orca-bridges/matrix/internal/bridge"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

// These proofs end the whole bridge in order, as launchd and systemd do with SIGTERM,
// and start it again. Nothing is lost, nothing comes two times, and after such an end
// the bridge is never unsure if the bot has a question.
func (e Env) restartProofs() []Proof {
	list := []Proof{
		{Name: "11 the bridge restarted while the bot works, and the answer comes between", Run: e.restartedAtWork},
		{Name: "11 the bridge stopped while the homeserver takes an answer", Run: e.stoppedSending},
		{Name: "11 the homeserver is off at the start", Run: e.offAtStart},
		{Name: "11 the homeserver refuses the login one time", Run: e.refusedOneTime},
		{Name: "11 the homeserver has ended the login", Run: e.refusedForGood},
		{Name: "11 the bridge stopped in the pause after a refused login", Run: e.stoppedRefused},
	}
	for _, c := range crashes {
		list = append(list, Proof{Name: "11 the bridge stopped " + c.when, Run: func(ctx context.Context) error { return e.stoppedAnswering(ctx, c) }})
	}
	return list
}

// childStops makes the child end itself with SIGTERM at its step, and not with a kill.
const (
	childStops = "MATRIX_PROOF_STOPS"
	stopsNow   = "SIGTERM at the step"
)

// stopper sends the signal and lets the step go on, when the program knows of it.
func stopper() func(string) {
	nth, _ := strconv.Atoi(os.Getenv(childNth))
	return func(name string) {
		if name != os.Getenv(childStep) {
			return
		}
		if nth--; nth == 0 {
			fmt.Println(stopsNow)
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
			time.Sleep(200 * time.Millisecond)
		}
	}
}

// stopsAt runs the bridge in a process of its own until it stops itself at a step.
func (x *place) stopsAt(ctx context.Context, step string, nth int) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, self) // #nosec G204 -- this program again
	cmd.Env = append(os.Environ(), childStops+"=1", childDir+"="+x.dir, childStep+"="+step, childNth+"="+strconv.Itoa(nth))
	cmd.Env = append(cmd.Env, x.env("loop", "")...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("a stop in order must end with code 0: %w: %s", err, out)
	}
	if !strings.Contains(string(out), stopsNow) {
		return errors.New("the bridge never came to the step")
	}
	return nil
}

func (e Env) stoppedAnswering(ctx context.Context, c crash) error {
	x, _, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	if err = x.orca(func(s *orcaState) { s.Answers = map[string]string{"one": "answer"} }); err != nil {
		return err
	}
	one, err := x.owner.tell(ctx, room, x.bot.UserID, "one")
	if err != nil {
		return err
	}
	if err = x.stopsAt(ctx, c.step, c.nth); err != nil {
		return err
	}
	stop, err := x.runs(ctx, nil)
	if err != nil {
		return err
	}
	return errors.Join(x.gets(ctx, room, eyes(one), seen{"m.text", "answer", one, false}), stop(), x.questions(1))
}

func (e Env) restartedAtWork(ctx context.Context) error {
	c, err := NewChat(ctx, e)
	if err != nil {
		return err
	}
	defer c.End()
	stop, err := c.x.runs(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	one, err := c.Say(ctx, "one")
	if err == nil {
		err = c.Works(ctx)
	}
	if err = errors.Join(err, stop()); err != nil {
		return err
	}
	if err = c.Answer("answer"); err != nil {
		return err
	}
	two, err := c.Say(ctx, "two")
	if err == nil {
		err = c.x.orca(func(s *orcaState) { s.Answers = map[string]string{"two": "answer two"} })
	}
	if err != nil {
		return err
	}
	if stop, err = c.x.runs(ctx, nil); err != nil {
		return err
	}
	// the answer to the first one and the 👀 on the second one can come in any order.
	last := func() (bool, error) {
		list, err := c.x.sees(ctx, c.room)
		return len(list) >= 5, err
	}
	if err = named("both answers", until(ctx, last)); err != nil {
		return err
	}
	time.Sleep(time.Second)
	list, err := c.x.sees(ctx, c.room)
	if err != nil {
		return err
	}
	count := map[seen]int{}
	for _, s := range list[1:] {
		count[s]++
	}
	for _, want := range []seen{eyes(one), eyes(two), {"m.text", "answer", one, false}, {"m.text", "answer two", two, false}} {
		if count[want] != 1 || len(list) != 5 {
			return fmt.Errorf("the owner has %d events, and %q %d times", len(list), want.text, count[want])
		}
	}
	return errors.Join(stop(), c.x.questions(2))
}

// stoppedSending ends the bridge when the homeserver has an answer, and the bridge
// has not heard of that yet.
func (e Env) stoppedSending(ctx context.Context) error {
	x, p, room, end, err := e.coupled(ctx)
	defer end()
	if err != nil {
		return err
	}
	if err = x.orca(func(s *orcaState) { s.Answers = map[string]string{"one": "answer"} }); err != nil {
		return err
	}
	held := p.hold("/send/m.room.encrypted/")
	stop, err := x.runs(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	one, err := x.owner.tell(ctx, room, x.bot.UserID, "one")
	if err != nil {
		return err
	}
	select {
	case <-held:
	case <-time.After(30 * time.Second):
		return errors.New("the bridge sent no answer")
	}
	if err = stop(); err != nil {
		return err
	}
	l, err := x.listened()
	if err != nil || l.told("answer") != 1 {
		return fmt.Errorf("the answer does not wait for the next start: %w", orNil(err))
	}
	if stop, err = x.runs(ctx, nil); err != nil {
		return err
	}
	return errors.Join(x.gets(ctx, room, eyes(one), seen{"m.text", "answer", one, false}), stop(), x.questions(1))
}

// offAtStart is a login at the computer before there is a network.
func (e Env) offAtStart(ctx context.Context) error {
	c, err := NewChat(ctx, e)
	if err != nil {
		return err
	}
	defer c.End()
	if err = c.x.orca(func(s *orcaState) { s.Answers = map[string]string{"one": "answer"} }); err != nil {
		return err
	}
	one, err := c.Say(ctx, "one")
	if err != nil {
		return err
	}
	c.Off(true)
	log := &session{}
	c.x.log = log
	stop, err := c.x.runs(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	if err = until(ctx, func() (bool, error) { return strings.Count(log.shown(), "no good sync") >= 2, nil }); err != nil {
		return named("two tries", err)
	}
	c.Off(false)
	return errors.Join(c.Got(ctx, one, "answer"), stop())
}

// refusing is a bridge that works, with these pauses after a refused login, and its log.
func (c *Chat) refusing(ctx context.Context, waits ...time.Duration) (stop func() error, log *session, err error) {
	log = &session{}
	c.x.log = log
	stop, err = c.x.goes(ctx, bridge.Options{TokenWaits: waits})
	if err == nil {
		err = named("a sync", until(ctx, func() (bool, error) { return len(c.p.calls("/sync")) > 0, nil }))
	}
	return stop, log, err
}

// Refuse is a homeserver with a fault: it refuses the login of the bot at each sync,
// and the login is still good.
func (c *Chat) Refuse(refuse bool) {
	c.p.refuse("/sync", map[bool]int{true: http.StatusUnauthorized}[refuse])
}

// Requests counts what the bot asked the homeserver.
func (c *Chat) Requests() int { return len(c.p.calls("")) }

const refusedLogin = "refused the login of the bot"

func (e Env) refusedOneTime(ctx context.Context) error {
	c, err := NewChat(ctx, e)
	if err != nil {
		return err
	}
	defer c.End()
	if err = c.x.orca(func(s *orcaState) { s.Answers = map[string]string{"one": "answer"} }); err != nil {
		return err
	}
	c.Refuse(true)
	stop, log, err := c.refusing(ctx, 2*time.Second, time.Minute)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	if err = until(ctx, func() (bool, error) { return strings.Contains(log.shown(), refusedLogin), nil }); err != nil {
		return named("a refusal", err)
	}
	c.Refuse(false)
	one, err := c.Say(ctx, "one")
	if err != nil {
		return err
	}
	return errors.Join(c.Got(ctx, one, "answer"), stop())
}

func (e Env) refusedForGood(ctx context.Context) error {
	c, err := NewChat(ctx, e)
	if err != nil {
		return err
	}
	defer c.End()
	if err = c.EndLogin(ctx); err != nil {
		return err
	}
	f, err := c.x.open(bridge.Options{TokenWaits: []time.Duration{200 * time.Millisecond, 400 * time.Millisecond}})
	if err != nil {
		return err
	}
	before := len(c.p.calls("/sync"))
	err = f.Run(ctx, slog.New(slog.DiscardHandler))
	if !errors.As(err, new(bridge.Stop)) || !errors.Is(err, matrix.ErrToken) {
		return fmt.Errorf("the bridge ended with: %w", orNil(err))
	}
	list := c.p.calls("/sync")[before:]
	if len(list) != 3 || list[1].at.Sub(list[0].at) < 200*time.Millisecond || list[2].at.Sub(list[1].at) < 400*time.Millisecond {
		return fmt.Errorf("the bridge made %d tries, or too early", len(list))
	}
	return nil
}

func (e Env) stoppedRefused(ctx context.Context) error {
	c, err := NewChat(ctx, e)
	if err != nil {
		return err
	}
	defer c.End()
	c.Refuse(true)
	stop, log, err := c.refusing(ctx, time.Hour)
	if err != nil {
		return err
	}
	defer func() { _ = stop() }()
	if err = until(ctx, func() (bool, error) { return strings.Contains(log.shown(), refusedLogin), nil }); err != nil {
		return named("a refusal", err)
	}
	begin := time.Now()
	if err = stop(); err != nil {
		return fmt.Errorf("a stop in order is no error: %w", err)
	}
	if took := time.Since(begin); took > 5*time.Second {
		return fmt.Errorf("the stop took %v", took)
	}
	return nil
}

// Chat is an owner and a bot that are paired, with a data folder and a fake orca. It
// is for the tests of the program and of its service.
type Chat struct {
	x    *place
	p    *proxy
	room id.RoomID
	end  func()
}

// NewChat pairs the two. The program that calls it must call Child first.
func NewChat(ctx context.Context, e Env) (*Chat, error) {
	x, p, room, end, err := e.coupled(ctx)
	if err != nil {
		end()
		return nil, err
	}
	return &Chat{x, p, room, end}, nil
}

// End removes the folder.
func (c *Chat) End() { c.end() }

// Dir is the data folder, and Shared the one for the locks of the accounts.
func (c *Chat) Dir() string    { return c.x.dir }
func (c *Chat) Shared() string { return c.x.shared }

// Off takes the homeserver away from the bot, or gives it back.
func (c *Chat) Off(off bool) { c.p.off.Store(off) }

// EndLogin is the homeserver that does not know the login of the bot any more.
func (c *Chat) EndLogin(ctx context.Context) error {
	bot, err := c.x.client()
	if err == nil {
		_, err = bot.Logout(ctx)
	}
	return err
}

// Say writes to the bot, and returns the name of the event.
func (c *Chat) Say(ctx context.Context, text string) (string, error) {
	return c.x.owner.tell(ctx, c.room, c.x.bot.UserID, text)
}

// Works waits until the bot has a question, and the bridge waits for its answer.
func (c *Chat) Works(ctx context.Context) error {
	return named("a question that waits for its answer", until(ctx, func() (bool, error) {
		waits, err := c.x.waits()
		return len(waits) > 0, err
	}))
}

// Answer is the bot that answers the first question.
func (c *Chat) Answer(text string) error { return c.x.answers(text) }

// Got waits until the owner has one 👀 and one answer to this message, and nothing
// else. The bot must have got one question.
func (c *Chat) Got(ctx context.Context, event, answer string) error {
	return errors.Join(c.x.gets(ctx, c.room, eyes(event), seen{"m.text", answer, event, false}), c.x.questions(1))
}
