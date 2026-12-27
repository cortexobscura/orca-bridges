package setup

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/bridge"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
)

const (
	codeTime = 10 * time.Minute
	// maxWrong ends the setup, so that nobody can try many codes.
	maxWrong = 5
	// maxPages bounds one look at the channel, with 100 messages for each page.
	maxPages = 10
)

var (
	errLate    = errors.New("nobody posted the code in time. run kali setup again for a new one")
	errWrong   = errors.New("too many wrong codes in the channel. run kali setup again for a new one")
	errRefused = errors.New("nothing was written, and the code is used up. run kali setup again for a new one")
)

// attempt is a message that tries to be a code. No other message counts.
var attempt = regexp.MustCompile(`(?i)^kali-\S+$`)

func newCode() string {
	r := rand.Text() // 40 random bits of it, in A-Z and 2-7
	return "kali-" + r[:4] + "-" + r[4:8]
}

// introduce posts one message, after a yes. Its stored form has the name and the
// id of the bridge's own account, proves that the token may post in the channel,
// and is the point after which a code counts.
func (s *Setup) introduce(ctx context.Context, server Server, channel kallisti.Channel) (kallisti.Message, error) {
	s.say("\nthe bridge now posts one message in %s. from it, it learns its own name and id, and that it may post there:\n  %s", quote(channel.Name), hello)
	if err := s.confirm(ctx, "post it?"); err != nil {
		return kallisti.Message{}, err
	}
	m, err := server.Post(ctx, channel.ID, 0, hello, rand.Text())
	if err != nil {
		return m, fmt.Errorf("the bridge cannot post in the channel: %w", explain(err))
	}
	if m.Channel != channel.ID || !m.Verified || m.AuthorID == nil || *m.AuthorID == 0 {
		return m, errors.New("the server did not say which registered account the token belongs to")
	}
	if !bridge.ValidUsername(m.Author) {
		return m, errors.New("the name of the bridge's account must have only letters, numbers, _ and -, and at most 64 of them")
	}
	s.say("the bridge is %s, id %d.", quote(m.Author), *m.AuthorID)
	return m, nil
}

// findOwner shows a code, waits for the registered id that posts it, and asks
// the person in the terminal about it.
func (s *Setup) findOwner(ctx context.Context, server Server, channel kallisti.Channel, self kallisti.Message) (uint32, error) {
	code, until := newCode(), s.now().Add(codeTime)
	s.say("\npost this code in %s, as the account that will be the owner. post nothing else with it:\n\n  %s\n", quote(channel.Name), code)
	s.say("the code works one time, until %s. if you post it in another channel, stop with ctrl-c and start again.", until.Format("15:04"))
	m, err := s.waitCode(ctx, server, self, code, until)
	if err != nil {
		return 0, err
	}
	s.say("\nthe code came from %s, registered id %d.", quote(m.Author), *m.AuthorID)
	s.say("the owner can order all work of the bot, which acts as you on this computer. a name proves nothing, the id counts.")
	if err = s.confirm(ctx, "is this you, and is it the owner?"); errors.Is(err, errNo) {
		return 0, errRefused
	}
	return *m.AuthorID, err
}

// waitCode returns the first message with the code. The code is used up by it,
// also when its author cannot be the owner: others can read it then.
func (s *Setup) waitCode(ctx context.Context, server Server, self kallisti.Message, code string, until time.Time) (kallisti.Message, error) {
	seen, wrong, failed := self.ID, 0, false
	for {
		messages, err := newer(ctx, server, self.Channel, seen)
		if ctx.Err() != nil {
			return kallisti.Message{}, ctx.Err()
		}
		if !s.now().Before(until) {
			return kallisti.Message{}, errLate
		}
		if code := kallisti.Status(err); code == 401 || code == 403 || code == 404 || errors.Is(err, errFlood) {
			return kallisti.Message{}, fmt.Errorf("the bridge cannot read the channel any more: %w", err)
		}
		if err != nil && !failed {
			s.say("the server does not answer. the bridge tries again.")
		}
		failed = err != nil
		for _, m := range messages {
			seen = max(seen, m.ID)
			text := strings.TrimSpace(m.Text)
			switch {
			case strings.EqualFold(text, code):
				if why := refuse(m, self); why != "" {
					return kallisti.Message{}, fmt.Errorf("the code came %s, so it is used up. run kali setup again for a new one", why)
				}
				return m, nil
			case attempt.MatchString(text):
				if wrong++; wrong >= maxWrong {
					return kallisti.Message{}, errWrong
				}
				s.say("a message came that is not the right code (%d of %d).", wrong, maxWrong)
			}
		}
		if err = s.pause(ctx); err != nil {
			return kallisti.Message{}, err
		}
	}
}

// refuse says why the author of a message with the code cannot be the owner, or
// "". Only what the server says about the account counts, and not the name.
func refuse(m, self kallisti.Message) string {
	switch {
	case m.Channel != self.Channel:
		return "in another channel"
	case m.Bot || m.Webhook != 0:
		return "from a program"
	case !m.Verified || m.AuthorID == nil || *m.AuthorID == 0:
		return "from an account that is not registered"
	case *m.AuthorID == *self.AuthorID:
		return "from the account of the bridge itself"
	case m.Edited != 0:
		return "in an edited message"
	}
	return ""
}

var errFlood = errors.New("too many messages at one time")

// newer returns the messages after an id, oldest first.
func newer(ctx context.Context, server Server, channel, after int64) ([]kallisti.Message, error) {
	var found []kallisti.Message
	before := int64(0)
	for range maxPages {
		page, more, err := server.History(ctx, channel, before)
		if err != nil {
			return nil, err
		}
		oldest := before
		for _, m := range page {
			if m.ID > after {
				found = append(found, m)
			}
			if oldest == 0 || m.ID < oldest {
				oldest = m.ID
			}
		}
		if !more || len(page) == 0 || oldest <= after || oldest == before {
			slices.SortStableFunc(found, func(a, b kallisti.Message) int { return cmp.Compare(a.ID, b.ID) })
			return found, nil
		}
		before = oldest
	}
	return nil, errFlood
}
