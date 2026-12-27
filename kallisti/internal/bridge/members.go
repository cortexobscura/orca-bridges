package bridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/github"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
)

// A member's message becomes one of these values at once, and nothing after
// that has its text.
type command int

const (
	cmdOther command = iota
	cmdHelp
	cmdStatus
	cmdPulls
)

// What the bridge says to members.
const (
	sayHelp = "Commands: `help` shows this list. `status` shows if I run. `prs` shows the open pull requests of our public repositories.\n" +
		"Write one command after my name. I do not pass on other text."
	sayNoRepos    = "No public repositories are set up."
	sayMemberRate = "Too many commands. Please try again later."
)

const (
	// The public API gives 60 calls each hour to one address.
	pullsAge = 5 * time.Minute
	// After a failed refresh, older results are shown, with their time.
	pullsKeep = time.Hour
	pullsTime = time.Minute
	// Member traffic is dropped and never waits for long.
	maxMemberPosts = 16
	memberPostAge  = 5 * time.Minute
	memberRefusal  = time.Minute
	// A 429 can be the slow mode of the channel, which is an hour at most. It
	// counts all posts of the account.
	memberPause = time.Hour
	// The rate needs an hour, and an older message is never read again.
	memberHandledAge = 2 * time.Hour
	titleChars       = 60
)

// commandOf reads a member's text, which has no mention any more. Only a text
// that is exactly a command counts, after quoted lines, a greeting and the name.
func commandOf(text, name string) command {
	text = opening(text)
	if r, n := []rune(text), utf8.RuneCountInString(name); len(r) > n && strings.EqualFold(string(r[:n]), name) && (r[n] == ',' || r[n] == ':' || unicode.IsSpace(r[n])) {
		text = string(r[n+1:])
	}
	switch strings.ToLower(strings.Trim(text, " \t\n\r,:.?!`")) {
	case "", "help":
		return cmdHelp
	case "status":
		return cmdStatus
	case "prs", "pull requests":
		return cmdPulls
	}
	return cmdOther
}

// repoPulls is the newest good result for one repository.
type repoPulls struct {
	pulls []github.Pull
	more  bool
	at    time.Time
}

// memberDesk answers members inside the bridge. It has its own list of posts
// and its own waits, so that it cannot hold up or end the work for an owner.
// All of it is in memory: a stop loses at most a status reply.
type memberDesk struct {
	github  *github.Client
	started time.Time
	// seen has the newest message of each member, so that a message that the
	// rate refused is not answered later.
	seen    map[uint32]int64
	refused map[uint32]time.Time

	outbox    []post
	posting   bool
	postAfter time.Time
	fails     int
	// Until paused, members get no reply. pause is how long that takes.
	paused time.Time
	pause  time.Duration

	// waiting has the messages that asked for pull requests during a refresh.
	waiting  []int64
	fetching bool
	fetched  time.Time
	pulls    map[string]repoPulls
}

func newMemberDesk() memberDesk {
	return memberDesk{
		github: github.New(nil), started: time.Now(), pause: memberPause,
		seen: map[uint32]int64{}, refused: map[uint32]time.Time{}, pulls: map[string]repoPulls{},
	}
}

// acceptMember answers a member's message. It gets the command and not the
// text, so the text cannot go anywhere from here.
func (b *Bridge) acceptMember(message int64, user uint32, do command, now time.Time) error {
	d, s := &b.members, b.store
	if message <= d.seen[user] {
		return nil
	}
	d.seen[user] = message
	log := b.log.With("message", message, "user", user, "role", roleMember)
	if now.Before(d.paused) {
		log.Debug("command refused", "access", "refuse", "reason", "pause")
		return nil
	}
	if s.asked(user, now.Add(-time.Minute)) >= b.cfg.Limits.MemberPerMinute ||
		s.asked(user, now.Add(-time.Hour)) >= b.cfg.Limits.MemberPerHour {
		// Nothing is saved here, so a flood costs no disk work.
		if now.Sub(d.refused[user]) > memberRefusal {
			d.refused[user] = now
			log.Info("command refused", "access", "refuse", "reason", "rate")
			b.tellMember(message, now, sayMemberRate)
		} else {
			log.Debug("command refused", "access", "refuse", "reason", "rate")
		}
		return nil
	}
	s.remember(b.cfg, handled{Message: message, User: user, At: now, Asked: true})
	if err := s.save(); err != nil {
		return err
	}
	if do == cmdOther {
		log.Info("command refused", "access", "refuse", "reason", "no such command")
		b.tellMember(message, now, sayHelp)
		return nil
	}
	log.Info("command accepted", "access", "allow")
	b.command(message, do, now)
	return nil
}

// command answers one fixed command.
func (b *Bridge) command(message int64, do command, now time.Time) {
	d := &b.members
	switch {
	case do == cmdStatus:
		b.tellMember(message, now, "I am running, since "+clock(d.started)+".")
	case do == cmdPulls && len(b.cfg.Repositories) == 0:
		b.tellMember(message, now, sayNoRepos)
	case do == cmdPulls:
		if len(d.waiting) < maxMemberPosts {
			d.waiting = append(d.waiting, message)
		}
	default:
		b.tellMember(message, now, sayHelp)
	}
}

// pauseMembers keeps the turns of the account for the owner. Without it, a
// member could make each answer to an owner wait.
func (b *Bridge) pauseMembers() {
	d := &b.members
	if b.cfg.count(roleMember) == 0 {
		return
	}
	d.paused = time.Now().Add(d.pause)
	d.outbox, d.waiting = nil, nil
	b.log.Warn("too many posts for the server: members get no replies for a time", "until", d.paused.Format(time.RFC3339))
}

func clock(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

func (b *Bridge) tellMember(message int64, now time.Time, text string) {
	d := &b.members
	if len(d.outbox) >= maxMemberPosts {
		b.log.Warn("a reply to a member is dropped", "message", message, "reason", "too many wait")
		return
	}
	var s state
	s.enqueue(message, now, text)
	d.outbox = append(d.outbox, s.Outbox...)
}

// launchMembers starts the calls for members, one of each kind at a time.
func (b *Bridge) launchMembers(ctx context.Context) {
	d, now := &b.members, time.Now()
	if len(d.waiting) > 0 && !d.fetching {
		if now.Sub(d.fetched) < pullsAge {
			for _, m := range d.waiting {
				b.tellMember(m, now, pullsText(b.cfg.Repositories, d.pulls, now))
			}
			d.waiting = nil
		} else {
			b.fetchPulls(ctx)
		}
	}
	d.outbox = slices.DeleteFunc(d.outbox, func(p post) bool { return now.Sub(p.At) > memberPostAge })
	// Both use one account and its rate, so an owner's post goes first.
	if len(d.outbox) > 0 && !d.posting && !now.Before(d.postAfter) && len(b.store.Outbox) == 0 {
		b.postToMember(ctx, d.outbox[0])
	}
}

func (b *Bridge) postToMember(ctx context.Context, p post) {
	d := &b.members
	d.posting = true
	b.start(func() func() error {
		m, err := b.server.Post(ctx, b.cfg.Channel, p.Reply, p.Text, p.Nonce)
		return func() error {
			d.posting = false
			// The pause leaves room in the server's rate for the owner.
			d.postAfter = time.Now().Add(b.tick)
			code := kallisti.Status(err)
			if code == http.StatusTooManyRequests && b.cfg.count(roleMember) > 0 {
				b.pauseMembers()
				return nil
			}
			// With no member, this is a reply to an owner, and it is tried again.
			if err != nil && (code < 400 || code >= 500 || code == http.StatusRequestTimeout || code == http.StatusTooManyRequests) {
				wait := b.backoff(d.fails)
				d.fails++
				d.postAfter = time.Now().Add(wait)
				b.log.Warn("post to a member failed", "reply_to", p.Reply, "error", err, "retry_in", wait)
				return nil
			}
			d.fails = 0
			d.outbox = slices.DeleteFunc(d.outbox, func(o post) bool { return o.Nonce == p.Nonce })
			if err != nil {
				// No member can end the bridge. A token that is really refused
				// also ends the event stream, and that does.
				b.log.Error("the server refused a post to a member", "reply_to", p.Reply, "error", err)
				return nil
			}
			b.log.Info("posted to a member", "reply_to", p.Reply, "message", m.ID)
			b.store.postedToMember(m.ID)
			if err := b.store.save(); err != nil {
				return err
			}
			return b.checkOwnID(m)
		}
	})
}

// fetchPulls reads all repositories again. A failure waits as long as a
// success, so members cannot use up the rate limit.
func (b *Bridge) fetchPulls(ctx context.Context) {
	d := &b.members
	d.fetching = true
	b.start(func() func() error {
		ctx, cancel := context.WithTimeout(ctx, pullsTime)
		defer cancel()
		found, failed := map[string]repoPulls{}, map[string]error{}
		for _, repo := range b.cfg.Repositories {
			pulls, more, err := d.github.Pulls(ctx, repo)
			if err != nil {
				failed[repo] = err
				continue
			}
			found[repo] = repoPulls{pulls, more, time.Now()}
		}
		return func() error {
			d.fetching = false
			d.fetched = time.Now()
			for repo, r := range found {
				d.pulls[repo] = r
			}
			for repo, err := range failed {
				b.log.Warn("pull requests could not be read", "repository", repo, "error", err)
				if errors.Is(err, github.ErrNotPublic) {
					delete(d.pulls, repo) // It can be private now.
				}
			}
			return nil
		}
	})
}

var spaces = regexp.MustCompile(`\s+`)

// quoteTitle makes a title from GitHub harmless: one short line of code, which
// calls nobody and hides nothing. The server and the web client also look for
// links inside code, to make a preview card, and each link needs "://".
func quoteTitle(title string) string {
	title = strings.Map(func(r rune) rune {
		switch {
		case r == '`':
			return '\''
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(title, "\uFFFD"))
	r := []rune(strings.TrimSpace(spaces.ReplaceAllString(secrets.Redact(title), " ")))
	if len(r) > titleChars {
		r = append(r[:titleChars-1], '…')
	}
	if len(r) == 0 {
		return "(no title)"
	}
	return "`" + strings.NewReplacer("@", "@\u200b", "://", ":\u200b//").Replace(string(r)) + "`"
}

// pullsText is one chat message about the repositories. It never names one
// without a good result, because that one can be private.
func pullsText(repos []string, results map[string]repoPulls, now time.Time) string {
	var lines []string
	missing := 0
	for _, repo := range repos {
		r, ok := results[repo]
		if !ok || now.Sub(r.at) > pullsKeep {
			missing++
			continue
		}
		head := fmt.Sprintf("%s (%s): ", repo, clock(r.at))
		if len(r.pulls) == 0 {
			lines = append(lines, head+"no open pull requests")
			continue
		}
		lines = append(lines, head+"open pull requests")
		for _, p := range r.pulls {
			lines = append(lines, fmt.Sprintf("- %d %s: %s", p.Number, quoteTitle(p.Title), p.Checks))
		}
		if r.more {
			lines = append(lines, "- and more")
		}
	}
	const cut = "(the list is cut here)"
	text := ""
	for _, line := range lines {
		if utf8.RuneCountInString(text+line) > partChars-150 {
			text += cut + "\n"
			break
		}
		text += line + "\n"
	}
	if missing > 0 {
		text += fmt.Sprintf("Not available now: %d of %d repositories.", missing, len(repos))
	}
	return strings.TrimSpace(text)
}
