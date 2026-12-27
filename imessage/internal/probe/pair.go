package probe

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb"
	"github.com/cortexobscura/orca-bridges/imessage/internal/gate"
)

const (
	pairTime = 10 * time.Minute
	maxTries = 5
)

// Pairer pairs one person with the bot.
type Pairer struct {
	Dir        string
	DB         chatdb.Reader
	Owner, Bot string
	In         io.Reader
	Out        io.Writer
	// Poll is the time between two looks, and Now is the clock.
	Poll time.Duration
	Now  func() time.Time
}

// Run shows a code, waits until the owner sends it from the phone, and asks at
// the computer if this is right. It writes nothing before that, and it never
// answers in the chat.
func (p Pairer) Run(ctx context.Context) error {
	owner, bot := gate.Address(p.Owner), gate.Address(p.Bot)
	if owner == "" || bot == "" {
		return errors.New("an address is one email address, or a number such as +15555550100")
	}
	if owner == bot {
		return errors.New("the bot needs an account of its own")
	}
	free, err := lockDir(p.Dir)
	if err != nil {
		return err
	}
	defer free()
	if _, err = os.Stat(statePath(p.Dir)); err == nil {
		return errors.New("this folder is paired already. use a new folder")
	}
	info, err := p.DB.Check(ctx)
	if err != nil {
		return err
	}
	p.DB.File, p.DB.Least = info.File, info.High

	// The wall clock counts, because the other one stands still in a sleep.
	until := p.Now().Round(0).Add(pairTime)
	ctx, cancel := context.WithTimeout(ctx, pairTime)
	defer cancel()
	code := rand.Text()[:8] // 40 random bits, in A-Z and 2-7
	p.say("send this code from %s to %s, as an iMessage, in the next 10 minutes:\n\n  %s\n", owner, bot, code)
	row, err := p.await(ctx, gate.Pairing{Owner: owner, Bot: bot, Row: info.High}, code, until)
	if err != nil {
		return err
	}
	p.say("the code came from %s to %s, over iMessage, in a chat with nobody else.\n"+
		"did you send it yourself just now? type yes to pair:", owner, bot)
	line, err := readLine(ctx, p.In)
	if err != nil {
		return fmt.Errorf("not paired: %w", err)
	}
	if strings.TrimSpace(line) != "yes" || !p.Now().Round(0).Before(until) {
		return errors.New("not paired")
	}
	// All that came up to now is not for the bot.
	_, high, err := p.DB.Rows(ctx, row.ID)
	if err != nil {
		return err
	}
	s := state{Version: version, File: info.File, High: high, After: high,
		Pairing: gate.Pairing{Owner: owner, Bot: bot, Chat: row.Chat, Row: high, Date: row.Date}}
	if err = s.save(p.Dir); err != nil {
		return err
	}
	p.say("paired.")
	return nil
}

func (p Pairer) say(format string, args ...any) { _, _ = fmt.Fprintf(p.Out, format+"\n", args...) }

// await waits for the row with the code. Each row must pass the same gate as an
// order, with the chat that it is in.
func (p Pairer) await(ctx context.Context, pairing gate.Pairing, code string, until time.Time) (none chatdb.Row, err error) {
	late := errors.New("nobody sent the code in time")
	seen, done, tries := watch{}, map[int64]bool{}, 0
	for ; ; pause(ctx, p.Poll) {
		if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return none, errors.New("the pairing was stopped")
		}
		if ctx.Err() != nil || !p.Now().Round(0).Before(until) {
			return none, late
		}
		rows, _, err := p.DB.Rows(ctx, pairing.Row)
		if errors.Is(err, chatdb.ErrSchema) || errors.Is(err, chatdb.ErrReplaced) {
			return none, err
		} else if err != nil {
			continue
		}
		now := p.Now()
		for _, row := range rows {
			if done[row.ID] {
				continue
			}
			known := gate.Known{Pairing: pairing}
			known.Pairing.Chat = row.Chat
			known.Same, known.Age, _ = seen.look(row, now)
			no := gate.Check(row, known)
			if no.Waits() {
				continue
			}
			done[row.ID] = true
			if !no.Passed() {
				p.say("a message does not count: %s", no)
				continue
			}
			if strings.EqualFold(strings.TrimSpace(row.Text), code) {
				return row, nil
			}
			// Only the owner gets here, so a stranger cannot use the tries up.
			if tries++; tries == maxTries {
				return none, errors.New("too many wrong codes. start again")
			}
			p.say("this is not the code")
		}
	}
}

func pause(ctx context.Context, wait time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(wait):
	}
}

func readLine(ctx context.Context, in io.Reader) (string, error) {
	type result struct {
		line string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		line, err := bufio.NewReader(io.LimitReader(in, 4096)).ReadString('\n')
		got <- result{line, err}
	}()
	select {
	case r := <-got:
		return r.line, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
