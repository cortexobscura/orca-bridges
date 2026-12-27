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
	// remindTime is the time between two words that the setup still waits.
	remindTime = time.Minute
	// maxWrong ends the setup, so that nobody can try many codes.
	maxWrong = 5
	// maxPages bounds one look at the channel, with 100 messages for each page.
	maxPages = 10
)

const again = "run kali setup again for a new one"

var (
	errLate    = errors.New("nobody posted the code in time. " + again)
	errWrong   = errors.New("too many wrong codes in the channel. " + again)
	errRefused = errors.New("nothing was written, and the codes are used up. " + again)
)

// attempt is a message that tries to be a code.
var attempt = regexp.MustCompile(`(?i)^kali-\S+$`)

// newCode has the form that bridge.SetupCode knows.
func newCode() string {
	return "kali-" + codePart() + "-" + codePart()
}

// codePart returns five random characters of A-Z and 2-7 with a digit in the
// middle. To draw again until one is there makes each such part equally likely:
// 6 * 32^4 of them, so a code has 45 random bits.
func codePart() string {
	for {
		if r := rand.Text(); r[2] >= '2' && r[2] <= '7' {
			return r[:5]
		}
	}
}

// bare keeps the letters and digits of a text, so that no mark hides a code.
func bare(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(text))
}

// leaks reports whether a message has the random part of the code anywhere, also
// with other marks in it or without the start of the code.
func leaks(m kallisti.Message, code string) bool {
	secret := strings.TrimPrefix(bare(code), "kali")
	return strings.Contains(bare(m.Text), secret) ||
		slices.ContainsFunc(m.Uploads, func(u kallisti.Upload) bool { return strings.Contains(bare(u.Name), secret) })
}

// introduce posts one message, after a yes. Its stored form has the name and the
// id of the bridge's own account, proves that the token may post in the channel,
// and is the point after which a code counts.
func (s *Setup) introduce(ctx context.Context, server Server, channel kallisti.Channel) (kallisti.Message, error) {
	s.say("the bridge now posts one message in this channel, to learn its own name and id:\n  %s", hello)
	if err := s.confirm(ctx, `post it? "no" goes back to the channel.`, "yes"); err != nil {
		return kallisti.Message{}, err
	}
	m, err := server.Post(ctx, channel.ID, 0, hello, rand.Text())
	if err != nil {
		// Only a clear refusal proves that nothing is there.
		if code := kallisti.Status(err); code < 400 || code >= 500 {
			s.left = "the message of the setup can be in the channel. look there, and delete it if you want."
		}
		return m, fmt.Errorf("the bridge cannot post in the channel: %w", explain(err))
	}
	s.left = "the messages of this setup stay in the channel: the one of the bridge, and the codes. you can delete them there."
	if m.Channel != channel.ID || !m.Verified || m.AuthorID == nil || *m.AuthorID == 0 {
		return m, errors.New("the server did not say which registered account the token belongs to")
	}
	if !bridge.ValidUsername(m.Author) {
		return m, errors.New("the name of the bridge's account must have only letters, numbers, _ and -, and at most 64 of them")
	}
	s.say("the account of the bridge: id %d, name %s.", *m.AuthorID, quote(m.Author))
	return m, nil
}

// findOwner takes the registered id that posts two codes. The second one is
// shown only when the first one was right, so an id that only repeats what it
// read in the channel never gets far enough. The person then confirms the id.
func (s *Setup) findOwner(ctx context.Context, server Server, channel kallisti.Channel, self kallisti.Message) (uint32, error) {
	w := watch{server: server, name: channel.Name, self: self, after: self.ID}
	s.say("\npost this code in %s, as the account that will be the owner. post only the code, with nothing else in the message:", quote(channel.Name))
	first, err := s.waitCode(ctx, &w)
	if err != nil {
		return 0, err
	}
	w.after, w.only = first.ID, *first.AuthorID
	s.say("\nthe first code was right. now post this second code, as the same account and in the same way:")
	if _, err = s.waitCode(ctx, &w); err != nil {
		return 0, err
	}
	s.last = w.last
	s.say("\nboth codes came from this registered account:\n\n  id %d\n  name %s\n", w.only, quote(first.Author))
	s.say("the owner can order all work of the bot, which acts as you on this computer. a name proves nothing, the id counts.")
	s.say("to compare the id: an admin of the server sees it after your name, as #%d, in the app under server settings, registered users. the app shows it nowhere else.", w.only)
	s.say("if you cannot see it, look that both of your messages with the codes are still in the channel.")
	if err = s.confirm(ctx, "is this you, and is it the owner?", "yes"); errors.Is(err, errNo) {
		return 0, errRefused
	}
	return w.only, err
}

// watch is a wait for one code.
type watch struct {
	server Server
	// name is the one of the channel.
	name string
	// self is the post of the bridge. Each look goes back to it.
	self kallisti.Message
	// Only a message after this id can have the code.
	after int64
	// only is the id that must post it, or 0 for each registered one.
	only uint32
	// last is the newest message that was seen.
	last int64
}

// waitCode shows a new code and returns the first message that has it. The code
// is used up by that message, also when it is not good: others can read the code
// then. Each look has all messages since the start, because an edit can bring
// the code into an old one.
func (s *Setup) waitCode(ctx context.Context, w *watch) (kallisti.Message, error) {
	code, until := newCode(), s.now().Add(codeTime)
	s.say("\n  %s\n", code)
	s.say("the code works one time, until %s. if you post it in another channel, stop with ctrl-c and start again.", until.Format("15:04"))
	wrong, failed := map[int64]string{}, false
	remind := s.now().Add(remindTime)
	tries := 0
	for {
		messages, err := since(ctx, w.server, w.self.Channel, w.self.ID)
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
			w.last = max(w.last, m.ID)
			text := strings.TrimSpace(m.Text)
			switch {
			case leaks(m, code):
				if why := w.refuse(m, code); why != "" {
					return kallisti.Message{}, fmt.Errorf("the code came %s, so it is used up. %s", why, again)
				}
				return m, nil
			case m.ID > w.after && attempt.MatchString(text) && wrong[m.ID] != text:
				wrong[m.ID] = text
				if tries++; tries >= maxWrong {
					return kallisti.Message{}, errWrong
				}
				s.say("a message came that is not the right code (%d of %d).", tries, maxWrong)
			}
		}
		if now := s.now(); !failed && !now.Before(remind) {
			s.say("still waiting for the code in %s.", quote(w.name))
			remind = now.Add(remindTime)
		}
		if err = s.pause(ctx); err != nil {
			return kallisti.Message{}, err
		}
	}
}

// refuse says why a message with the code does not count, or "". Only what the
// server says about the account counts, and not the name.
func (w *watch) refuse(m kallisti.Message, code string) string {
	switch {
	case m.Channel != w.self.Channel:
		return "in another channel"
	case m.Bot || m.Webhook != 0:
		return "from a program"
	case !m.Verified || m.AuthorID == nil || *m.AuthorID == 0:
		return "from an account that is not registered"
	case *m.AuthorID == *w.self.AuthorID:
		return "from the account of the bridge itself"
	case m.Edited != 0:
		return "in an edited message"
	case m.ID <= w.after:
		return "in an old message"
	case !strings.EqualFold(strings.TrimSpace(m.Text), code):
		return "with something else in the same message"
	case w.only != 0 && *m.AuthorID != w.only:
		return fmt.Sprintf("from id %d and not from id %d, which posted the first one", *m.AuthorID, w.only)
	}
	return ""
}

var errFlood = errors.New("too many messages since the start of the setup")

// since returns the messages after an id, oldest first, and those from before it
// that come on the same page.
func since(ctx context.Context, server Server, channel, after int64) ([]kallisti.Message, error) {
	var found []kallisti.Message
	before := int64(0)
	for range maxPages {
		page, more, err := server.History(ctx, channel, before)
		if err != nil {
			return nil, err
		}
		found = append(found, page...)
		oldest := before
		for _, m := range page {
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
