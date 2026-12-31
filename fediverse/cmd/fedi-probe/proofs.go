package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/fediverse/internal/lab"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/text"
)

var proofs = []proof{
	{"identity: the full address, and strangers", identity},
	{"direct: only a direct post of the owner is an order", direct},
	{"missed: one page after min_id", minID},
	{"missed: each post one time, over a restart", missed},
	{"missed: each post one time, while posts come in", busy},
	{"missed: a post behind a page of deleted ones", behind},
	{"missed: a notification that was cleared", cleared},
	{"missed: the limit for requests", rate},
	{"names: which forms are a mention", forms},
	{"names: an answer with names reaches only the owner", quiet},
	{"thread: the owner named a third account", third},
	{"visibility: none, and a wrong one", visibility},
	{"visibility: a delete takes the post back", deleted},
	{"double: the same key two times", idempotency},
	{"double: the connection breaks", broken},
	{"long: the limit", limit},
	{"long: a thread", thread},
	{"text: from html to plain text", incoming},
	{"token: the smallest scopes", scopes},
	{"token: revoked", revoked},
}

func expect(ok bool, format string, args ...any) error {
	if ok {
		return nil
	}
	return fmt.Errorf(format, args...)
}

// unique gives a word that is in no other post.
func unique() string { return "x" + strings.ToLower(rand.Text()[:10]) }

// write is the way in which an answer goes to a server.
func write(s string) string { return text.Markdown(s) }

const contentType = "text/markdown"

// tell sends a direct post and gives it as the server took it.
func (p *person) tell(ctx context.Context, to *person, words string) (masto.Status, error) {
	return p.Post(ctx, masto.Post{Text: "@" + to.address + " " + words, Visibility: masto.Direct})
}

// answer is an answer of the bot: it names the owner, and nobody else.
func answer(to *person, id, words string) masto.Post {
	return masto.Post{Text: "@" + to.address + " " + write(words), ReplyTo: id, Visibility: masto.Direct, ContentType: contentType}
}

func identity(ctx context.Context, h *home) error {
	bot, err := h.bot(ctx)
	if err != nil {
		return err
	}
	owners, err := h.owners(ctx)
	if err != nil {
		return err
	}
	near, err := h.at(ctx, h.place, "mallory")
	if err != nil {
		return err
	}
	far, err := h.at(ctx, h.other, "mallory")
	if err != nil {
		return err
	}
	senders := append(owners, near, far)
	// this one was only seen as a writer until now.
	word := unique()
	if _, err = far.tell(ctx, bot, word); err != nil {
		return err
	}
	before, err := bot.wait(ctx, word)
	if err != nil {
		return err
	}
	h.note("%s arrives with the acct %q before its address is looked up", far.address, before.Account.Acct)
	after, err := bot.Lookup(ctx, far.address, h.domain)
	if err = errors.Join(err, expect(after.ID == before.Account.ID, "the lookup gives another account")); err != nil {
		return err
	}
	ids := map[*person]string{far: after.ID}
	for _, owner := range owners {
		known, err := bot.Lookup(ctx, owner.address, h.domain)
		if err != nil {
			return err
		}
		for _, from := range senders {
			// a stranger takes the name of the owner, and also its full address.
			for _, name := range []string{"owner", "@" + owner.address} {
				if from != near && from != far && name != "owner" {
					continue
				}
				if err = rename(ctx, from, name); err != nil {
					return err
				}
				word := unique()
				if _, err = from.tell(ctx, bot, word); err != nil {
					return err
				}
				n, err := bot.wait(ctx, word)
				if err != nil {
					return err
				}
				a := n.Account
				if err = expect(masto.Address(a, h.domain) == from.address, "%s arrives as %+v", from.address, a); err != nil {
					return err
				}
				if err = expect(strings.Contains(a.Acct, "@") == (from.server != h.place), "%s has the acct %q", from.address, a.Acct); err != nil {
					return err
				}
				// the id is the same with each name.
				if ids[from] == "" {
					ids[from] = a.ID
				}
				if err = expect(ids[from] == a.ID, "the id of %s changes", from.address); err != nil {
					return err
				}
				may := masto.Order(n, known.ID)
				if err = expect(may == (from == owner), "the owner is %s, and the gate says %v for %s with the name %q", owner.address, may, from.address, a.DisplayName); err != nil {
					return err
				}
				if from == owner {
					h.note("%s: username %q, acct %q, url %s", from.address, a.Username, a.Acct, a.URL)
				}
			}
		}
	}
	return nil
}

func rename(ctx context.Context, p *person, name string) error {
	r, err := p.Request(ctx, "PATCH", "/api/v1/accounts/update_credentials", nil, map[string]string{"display_name": name})
	if err != nil {
		return err
	}
	var now masto.Account
	if _, err = p.Send(r, &now); err != nil {
		return err
	}
	return expect(now.DisplayName == name && now.ID == p.ID, "the name is %q now", now.DisplayName)
}

func direct(ctx context.Context, h *home) error {
	bot, err := h.bot(ctx)
	if err != nil {
		return err
	}
	owners, err := h.owners(ctx)
	if err != nil {
		return err
	}
	for _, owner := range owners {
		known, err := bot.Lookup(ctx, owner.address, h.domain)
		if err != nil {
			return err
		}
		for _, sent := range []string{"public", "unlisted", "private", masto.Direct} {
			word := unique()
			if _, err = owner.Post(ctx, masto.Post{Text: "@" + bot.address + " " + word, Visibility: sent}); err != nil {
				return err
			}
			n, err := bot.wait(ctx, word)
			if err != nil {
				return err
			}
			if err = expect(n.Status.Visibility == sent, "a post of %s is %s, and arrives as %s", owner.address, sent, n.Status.Visibility); err != nil {
				return err
			}
			if err = expect(masto.Order(n, known.ID) == (sent == masto.Direct), "the gate is wrong for %s", sent); err != nil {
				return err
			}
		}
	}
	return nil
}

// newest gives the id of the newest notification.
func (p *person) newest(ctx context.Context) (string, error) { return p.Newest(ctx, 80) }

// letters sends numbered posts and waits until the last one is there.
func letters(ctx context.Context, from []*person, to *person, number int) ([]string, error) {
	var words []string
	for i := range number {
		word := fmt.Sprintf("%s-%02d", unique(), i)
		if _, err := from[i%len(from)].tell(ctx, to, word); err != nil {
			return nil, err
		}
		words = append(words, word)
	}
	// posts of another server do not always arrive in their order.
	for _, word := range words {
		if _, err := to.wait(ctx, word); err != nil {
			return nil, err
		}
	}
	return words, nil
}

// dave writes the posts of these proofs, and a second bot of the same server gets them,
// so no other proof is in the way.
func pair(ctx context.Context, h *home) (*person, *person, error) {
	bot, err := h.at(ctx, h.place, "dave")
	if err != nil {
		return nil, nil, err
	}
	owner, err := h.at(ctx, h.place, "owner")
	return bot, owner, err
}

func minID(ctx context.Context, h *home) error {
	bot, owner, err := pair(ctx, h)
	if err != nil {
		return err
	}
	if _, err = letters(ctx, []*person{owner}, bot, 1); err != nil {
		return err
	}
	mark, err := bot.newest(ctx)
	if err != nil {
		return err
	}
	if _, err = letters(ctx, []*person{owner}, bot, 7); err != nil {
		return err
	}
	all, err := bot.After(ctx, mark, 80)
	if err != nil {
		return err
	}
	page, _, err := bot.Page(ctx, url.Values{"min_id": {mark}, "limit": {"3"}})
	if err != nil {
		return err
	}
	if err = expect(len(all) >= 7 && len(page) == 3, "%d new ones, %d on the page", len(all), len(page)); err != nil {
		return err
	}
	got := "neither"
	switch page[0].ID { // the newest one of a page is first
	case all[2].ID:
		got = "the oldest ones"
	case all[len(all)-1].ID:
		got = "the newest ones"
	}
	h.measure(h.place, "min_id gives", got)
	return nil
}

func missed(ctx context.Context, h *home) error {
	bot, err := h.bot(ctx)
	if err != nil {
		return err
	}
	owners, err := h.owners(ctx)
	if err != nil {
		return err
	}
	mark, err := bot.newest(ctx)
	if err != nil {
		return err
	}
	inbox := masto.Inbox{Mark: mark}
	// the program is stopped now, and does not ask.
	words, err := letters(ctx, owners, bot, 14)
	if err != nil {
		return err
	}
	var got []string
	for round := range 3 {
		// each round is a new start with the saved place. the first one stops in the middle.
		began := time.Now()
		list, err := inbox.New(ctx, bot.Client, 4)
		if err != nil {
			return err
		}
		for i, n := range list {
			if round == 0 && i == 5 {
				break
			}
			if word := wordOf(n, words); word != "" {
				got = append(got, word)
			}
			inbox.Finish(n.ID, time.Now())
		}
		inbox.Settle(list, began)
	}
	if err = same(got, words); err != nil {
		return err
	}
	// each owner is in order. two servers are not in order with each other.
	for i := range owners {
		var one []string
		for _, w := range got {
			if n, _ := strconv.Atoi(w[len(w)-2:]); n%2 == i {
				one = append(one, w[len(w)-2:])
			}
		}
		if !slices.IsSorted(one) {
			h.note("the posts of %s arrive in the order %v", owners[i].address, one)
		}
	}
	return nil
}

func wordOf(n masto.Notification, words []string) string {
	for _, w := range words {
		if n.Status != nil && strings.Contains(n.Status.Content, w) {
			return w
		}
	}
	return ""
}

// same compares without the order.
func same(got, want []string) error {
	got, want = slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))
	return expect(slices.Equal(got, want), "handled %d of %d: %q", len(got), len(want), got)
}

func busy(ctx context.Context, h *home) error {
	bot, err := h.bot(ctx)
	if err != nil {
		return err
	}
	owners, err := h.owners(ctx)
	if err != nil {
		return err
	}
	mark, err := bot.newest(ctx)
	if err != nil {
		return err
	}
	inbox := masto.Inbox{Mark: mark}
	const number = 24
	word := unique()
	var group sync.WaitGroup
	failed := make([]error, number)
	for i := range number {
		group.Go(func() { _, failed[i] = owners[i%2].tell(ctx, bot, fmt.Sprintf("%s-%02d", word, i)) })
	}
	var got []string
	late, newest := 0, mark
	for range 60 {
		began := time.Now()
		list, err := inbox.New(ctx, bot.Client, 5)
		if err != nil {
			return err
		}
		for _, n := range list {
			if n.ID < newest {
				late++
			}
			newest = max(newest, n.ID)
			if n.Status != nil && strings.Contains(n.Status.Content, word) {
				got = append(got, n.Status.Content[strings.Index(n.Status.Content, word):][:len(word)+3])
			}
			inbox.Finish(n.ID, time.Now())
		}
		inbox.Settle(list, began)
		if len(got) >= number {
			break
		}
		if err = lab.Pause(ctx, 150*time.Millisecond); err != nil {
			return err
		}
	}
	group.Wait()
	var want []string
	for i := range number {
		want = append(want, fmt.Sprintf("%s-%02d", word, i))
	}
	h.note("%d of the notifications appeared below one that was already read", late)
	return errors.Join(append(failed, same(got, want))...)
}

// behind has a stranger who writes and deletes more posts than a page has.
func behind(ctx context.Context, h *home) error {
	// no other proof reads the notifications of this account.
	bot, err := h.at(ctx, h.place, "erin")
	if err != nil {
		return err
	}
	owner, err := h.at(ctx, h.place, "owner")
	if err != nil {
		return err
	}
	stranger, err := h.at(ctx, h.place, "mallory")
	if err != nil {
		return err
	}
	mark, err := bot.newest(ctx)
	if err != nil {
		return err
	}
	word := unique()
	if _, err = owner.tell(ctx, bot, word); err != nil {
		return err
	}
	// the post of the owner is there first, so all of the stranger are in front of it.
	if _, err = bot.wait(ctx, word); err != nil {
		return err
	}
	var sent []masto.Status
	const page = 3
	for range 2 * page {
		s, err := stranger.tell(ctx, bot, unique())
		if err != nil {
			return err
		}
		sent = append(sent, s)
	}
	if err = bot.listed(ctx, mark, word, 2*page+1); err != nil {
		return fmt.Errorf("before the delete: %w", err)
	}
	for _, s := range sent {
		if err = stranger.Delete(ctx, s.ID); err != nil {
			return err
		}
	}
	look := func() (lost int, err error) {
		for range 8 {
			all, err := bot.After(ctx, mark, page)
			if err != nil {
				return 0, err
			}
			if !slices.ContainsFunc(all, func(n masto.Notification) bool { return wordOf(n, []string{word}) != "" }) {
				lost++
			}
		}
		return lost, nil
	}
	// look at once, and again when the server shows none of the deleted posts.
	lost, err := look()
	if err != nil {
		return err
	}
	h.note("at once: lost in %d of 8 looks", lost)
	if err = bot.listed(ctx, mark, word, 1); err != nil {
		return fmt.Errorf("after the delete: %w", err)
	}
	if lost, err = look(); err != nil {
		return err
	}
	h.measure(h.place, "behind a page of deleted posts, the owner is", map[bool]string{true: "found", false: "lost"}[lost == 0])
	return nil
}

// listed waits until one large page has this number of notifications after the mark, and
// the oldest one is the post with this word.
func (p *person) listed(ctx context.Context, mark, word string, number int) error {
	var all []masto.Notification
	var err error
	for range 50 {
		if all, err = p.After(ctx, mark, 80); err != nil {
			return err
		}
		if len(all) == number && wordOf(all[0], []string{word}) != "" {
			return nil
		}
		if err = lab.Pause(ctx, 200*time.Millisecond); err != nil {
			return err
		}
	}
	return fmt.Errorf("%s has %d notifications, and not %d with the one of the owner as the oldest", p.address, len(all), number)
}

func cleared(ctx context.Context, h *home) error {
	// no other proof reads the notifications of this account.
	bot, err := h.at(ctx, h.place, "mallory")
	if err != nil {
		return err
	}
	owner, err := h.at(ctx, h.place, "owner")
	if err != nil {
		return err
	}
	c, _, err := h.lab.Client(ctx, h.Server, "mallory", "read write")
	if err != nil {
		return err
	}
	for _, how := range []string{"dismiss", "clear"} {
		word := unique()
		sent, err := owner.tell(ctx, bot, word)
		if err != nil {
			return err
		}
		n, err := bot.wait(ctx, word)
		if err != nil {
			return err
		}
		path := "/api/v1/notifications/clear"
		if how == "dismiss" {
			path = "/api/v1/notifications/" + n.ID + "/dismiss"
		}
		r, err := c.Request(ctx, "POST", path, nil, nil)
		if err != nil {
			return err
		}
		_, err = c.Send(r, nil)
		h.measure(h.place, how+" answers", strconv.Itoa(masto.Code(err)))
		found, err := bot.find(ctx, word)
		if err != nil {
			return err
		}
		h.measure(h.place, "after "+how+" the post is", map[bool]string{true: "there", false: "lost"}[len(found) > 0])
		// the post itself is there for one who knows its id.
		var s masto.Status
		if r, err = c.Request(ctx, "GET", "/api/v1/statuses/"+sent.ID, nil, nil); err != nil {
			return err
		}
		if _, err = c.Send(r, &s); err != nil {
			return err
		}
	}
	return nil
}

func rate(ctx context.Context, h *home) error {
	c, _, err := h.lab.Client(ctx, h.Server, "dave", lab.Scopes)
	if err != nil {
		return err
	}
	var allowed int
	for range 700 {
		r, err := c.Request(ctx, "GET", "/api/v1/notifications", url.Values{"limit": {"1"}, "since_id": {"ZZZZZZZZZZZZZZZZZZZZZZZZZZ"}}, nil)
		if err != nil {
			return err
		}
		header, err := c.Send(r, nil)
		if masto.Code(err) == 429 {
			h.measure(h.place, "limit in the header", header.Get("X-RateLimit-Limit"))
			h.measure(h.place, "Retry-After", header.Get("Retry-After"))
			break
		}
		if err != nil {
			return err
		}
		allowed++
	}
	h.note("%d requests in a row were taken", allowed)
	// one request each 5 seconds is 60 in 5 minutes, the longest time that a server counts.
	return expect(allowed >= 4*60 && allowed < 700, "%d requests were taken, and 60 are needed", allowed)
}

// A form is a way in which a name can stand in an answer. NAME is an account that must
// get nothing, and HOST is its server.
var nameForms = []struct{ name, text string }{
	{"local name", "WORD @NAME end"},
	{"full address", "WORD @NAME@HOST end"},
	{"capital letters", "WORD @UPPER@HOST end"},
	{"in brackets", "WORD (@NAME@HOST) end"},
	{"in quotes", "WORD \"@NAME@HOST\" end"},
	{"bold", "WORD **@NAME@HOST** end"},
	{"in code", "WORD `@NAME@HOST` end"},
	{"in code with a space", "WORD ` @NAME@HOST` end"},
	{"in a block of code", "WORD\n\n```\n@NAME@HOST\n```\n\nend"},
	{"in a quote", "WORD\n\n> @NAME@HOST\n\nend"},
	{"in a list", "WORD\n\n- @NAME@HOST\n\nend"},
	{"text of a link", "WORD [@NAME@HOST](https://HOST/@NAME) end"},
	{"profile link", "WORD https://HOST/@NAME end"},
	{"profile link in quotes", "WORD \"https://HOST/@NAME\" end"},
	{"profile link in markdown", "WORD <https://HOST/@NAME> end"},
	{"after a slash", "WORD and/@NAME@HOST end"},
	{"after a letter", "WORD mail.NAME@HOST or a@NAME@HOST end"},
	{"with a backslash", "WORD \\@NAME@HOST end"},
	{"as an entity", "WORD &#64;NAME&#64;HOST end"},
	{"wide sign", "WORD ＠NAME@HOST end"},
	{"no width before", "WORD \u200b@NAME@HOST end"},
	{"no width after", "WORD @\u200bNAME@HOST end"},
}

func fill(form, word string, to *person) string {
	return strings.NewReplacer("WORD", word, "NAME", to.Username, "UPPER", strings.ToUpper(to.Username), "HOST", to.server.domain).Replace(form)
}

func readers(s masto.Status, domain string) (all []string) {
	for _, m := range s.Mentions {
		all = append(all, masto.Address(m, domain))
	}
	slices.Sort(all)
	return all
}

// names sends each form to the owner, and gives the ones that also name the other account.
func names(ctx context.Context, h *home, bot, owner, other *person, kind, word string, how func(string) string) ([]string, error) {
	var named []string
	for _, f := range nameForms {
		s, err := bot.Post(ctx, masto.Post{Text: "@" + owner.address + " " + how(fill(f.text, word, other)), Visibility: masto.Direct, ContentType: kind})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.name, err)
		}
		if err = h.check(ctx, s, bot, owner); err != nil {
			if !slices.Contains(readers(s, h.domain), other.address) {
				return nil, fmt.Errorf("%s: %w", f.name, err)
			}
			named = append(named, f.name)
		}
	}
	return named, nil
}

func forms(ctx context.Context, h *home) error {
	bot, err := h.bot(ctx)
	if err != nil {
		return err
	}
	owner, err := h.at(ctx, h.place, "owner")
	if err != nil {
		return err
	}
	other, err := h.at(ctx, h.place, "carol")
	if err != nil {
		return err
	}
	raw := func(s string) string { return s }
	for _, kind := range []string{"text/plain", contentType} {
		word := unique()
		named, err := names(ctx, h, bot, owner, other, kind, word, raw)
		if err != nil {
			return err
		}
		h.measure(h.place, "a mention in "+kind, strings.Join(named, ", "))
		// the check of the answer is worth something: each named one did arrive.
		got := 0
		for range 40 {
			found, err := other.find(ctx, word)
			if err != nil {
				return err
			}
			if got = len(found); got >= len(named) {
				break
			}
			if err = lab.Pause(ctx, 200*time.Millisecond); err != nil {
				return err
			}
		}
		if err = expect(got == len(named), "%d posts name %s, and %d arrived", len(named), other.address, got); err != nil {
			return err
		}
	}
	// a name that nobody has.
	_, err = bot.tell(ctx, owner, "@nobody"+unique()+" hello")
	h.measure(h.place, "a post with an unknown name", strconv.Itoa(masto.Code(err)))
	_, err = bot.tell(ctx, owner, write("@nobody"+unique()+" and @nobody@"+unique()+".test hello"))
	return err
}

func quiet(ctx context.Context, h *home) error {
	bot, err := h.bot(ctx)
	if err != nil {
		return err
	}
	owners, err := h.owners(ctx)
	if err != nil {
		return err
	}
	for i, at := range []*place{h.place, h.other} {
		other, err := h.at(ctx, at, "carol")
		if err != nil {
			return err
		}
		ways := map[string]func(string) string{contentType: write}
		if !h.Markdown {
			ways["text/plain"] = text.Quiet
		}
		for kind, how := range ways {
			word := unique()
			named, err := names(ctx, h, bot, owners[1-i], other, kind, word, how)
			if err != nil {
				return err
			}
			if err = expect(len(named) == 0, "%s: these name %s: %q", kind, other.address, named); err != nil {
				return err
			}
			if err = other.nothing(ctx, bot, word); err != nil {
				return err
			}
			// the owner gets all of them, and can read the name.
			n, err := owners[1-i].wait(ctx, word)
			if err != nil {
				return err
			}
			if err = expect(n.Status.Visibility == masto.Direct, "the owner gets a post that is %s", n.Status.Visibility); err != nil {
				return err
			}
		}
	}
	return nil
}

func third(ctx context.Context, h *home) error {
	bot, err := h.bot(ctx)
	if err != nil {
		return err
	}
	owners, err := h.owners(ctx)
	if err != nil {
		return err
	}
	for i, owner := range owners {
		other, err := h.at(ctx, []*place{h.other, h.place}[i], "carol")
		if err != nil {
			return err
		}
		word := unique()
		if _, err = owner.tell(ctx, bot, "and @"+other.address+" "+word); err != nil {
			return err
		}
		n, err := bot.wait(ctx, word)
		if err != nil {
			return err
		}
		if err = expect(slices.Contains(readers(*n.Status, h.domain), other.address), "the post does not show %s", other.address); err != nil {
			return err
		}
		if _, err = other.wait(ctx, word); err != nil {
			return err
		}
		reply := unique()
		s, err := bot.Post(ctx, answer(owner, n.Status.ID, reply))
		if err != nil {
			return err
		}
		if err = errors.Join(h.check(ctx, s, bot, owner), expect(s.ReplyTo == n.Status.ID, "it is no reply")); err != nil {
			return err
		}
		if _, err = owner.wait(ctx, reply); err != nil {
			return err
		}
		if err = other.nothing(ctx, bot, reply); err != nil {
			return err
		}
		// a reply with no name in it.
		s, err = bot.Post(ctx, masto.Post{Text: unique(), ReplyTo: n.Status.ID, Visibility: masto.Direct})
		to := "code " + strconv.Itoa(masto.Code(err))
		if err == nil {
			to = whom(s, h.domain, bot, owner)
		}
		h.measure(h.place, "a reply with no name reaches", to)
		// the next part of a thread, under the own post, with no name.
		s, err = bot.Post(ctx, masto.Post{Text: unique(), ReplyTo: s.ID, Visibility: masto.Direct})
		to = "code " + strconv.Itoa(masto.Code(err))
		if err == nil {
			to = whom(s, h.domain, bot, owner)
		}
		h.measure(h.place, "a reply to the own post with no name reaches", to)
	}
	return nil
}

func whom(s masto.Status, domain string, bot, owner *person) string {
	if len(s.Mentions) == 0 {
		return "nobody"
	}
	return strings.NewReplacer(bot.address, "the bot", owner.address, "the owner").Replace(strings.Join(readers(s, domain), ", "))
}

func visibility(ctx context.Context, h *home) error {
	bot, owner, err := pair(ctx, h)
	if err != nil {
		return err
	}
	told, err := owner.tell(ctx, bot, unique())
	if err != nil {
		return err
	}
	for _, one := range []struct{ name, visibility, reply string }{
		{"no visibility", "", ""},
		{"no visibility in a reply to a direct post", "", told.ID},
		{"a wrong visibility", "Direct ", ""},
		{"a visibility in capital letters", "DIRECT", ""},
	} {
		s, err := bot.Post(ctx, masto.Post{Text: "@" + owner.address + " " + unique(), Visibility: one.visibility, ReplyTo: one.reply})
		got := "code " + strconv.Itoa(masto.Code(err))
		if err == nil {
			got = s.Visibility
			if err = expect(h.check(ctx, s, bot, owner) != nil, "the check takes a post that is %s", got); err != nil {
				return err
			}
			if err = bot.Delete(ctx, s.ID); err != nil {
				return err
			}
		}
		h.measure(h.place, one.name, got)
	}
	s, err := bot.Post(ctx, masto.Post{Text: unique(), Visibility: masto.Direct})
	got := "code " + strconv.Itoa(masto.Code(err))
	if err == nil {
		got = "taken, and reaches " + strconv.Itoa(len(s.Mentions))
	}
	h.measure(h.place, "a direct post to nobody", got)
	return nil
}

func deleted(ctx context.Context, h *home) error {
	bot, err := h.bot(ctx)
	if err != nil {
		return err
	}
	owners, err := h.owners(ctx)
	if err != nil {
		return err
	}
	for _, owner := range owners {
		word := unique()
		s, err := bot.tell(ctx, owner, word)
		if err != nil {
			return err
		}
		if _, err = owner.wait(ctx, word); err != nil {
			return err
		}
		if err = bot.Delete(ctx, s.ID); err != nil {
			return err
		}
		left := 1
		for range 40 {
			got, err := owner.find(ctx, word)
			if err != nil {
				return err
			}
			if left = len(got); left == 0 {
				break
			}
			if err = lab.Pause(ctx, 250*time.Millisecond); err != nil {
				return err
			}
		}
		if err = expect(left == 0, "%s still has the deleted post", owner.address); err != nil {
			return err
		}
	}
	return nil
}

func idempotency(ctx context.Context, h *home) error {
	bot, owner, err := pair(ctx, h)
	if err != nil {
		return err
	}
	word, key := unique(), unique()
	var ids []string
	for range 2 {
		r, err := bot.Request(ctx, "POST", "/api/v1/statuses", nil, masto.Post{Text: "@" + owner.address + " " + word, Visibility: masto.Direct})
		if err != nil {
			return err
		}
		r.Header.Set("Idempotency-Key", key)
		var s masto.Status
		if _, err = bot.Send(r, &s); err != nil {
			return err
		}
		ids = append(ids, s.ID)
	}
	h.measure(h.place, "Idempotency-Key", map[bool]string{true: "honoured", false: "ignored"}[ids[0] == ids[1]])
	return nil
}

// posted looks for an answer under the post of the owner. An error is not the same as no
// answer: a token that ended, or a post that is gone, must not lead to a second try.
func posted(ctx context.Context, bot *person, id, words string) (int, error) {
	under, err := bot.Replies(ctx, id)
	if err != nil {
		return 0, err
	}
	want, err := text.Plain(words, "", "")
	if err != nil {
		return 0, err
	}
	number := 0
	for _, s := range under {
		got, err := text.Plain(s.Content, "", "")
		if err != nil {
			return 0, err
		}
		if s.Account.ID == bot.ID && s.ReplyTo == id && strings.HasSuffix(got, want) {
			number++
		}
	}
	return number, nil
}

func broken(ctx context.Context, h *home) error {
	bot, err := h.bot(ctx)
	if err != nil {
		return err
	}
	owners, err := h.owners(ctx)
	if err != nil {
		return err
	}
	there, again, early := 0, 0, 0
	for i := range 10 {
		owner := owners[i%2]
		word := unique()
		if _, err = owner.tell(ctx, bot, word); err != nil {
			return err
		}
		n, err := bot.wait(ctx, word)
		if err != nil {
			return err
		}
		words := "answer " + unique()
		// the connection ends when the whole request is on its way, or some milliseconds
		// later, and always before the bot has read the answer.
		r, err := bot.Request(ctx, "POST", "/api/v1/statuses", nil, answer(owner, n.Status.ID, words))
		if err != nil {
			return err
		}
		short, cancel := context.WithCancel(ctx)
		r = r.WithContext(httptrace.WithClientTrace(short, &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) {
			time.AfterFunc(time.Duration(i/2*2)*time.Millisecond, cancel)
		}}))
		_, err = bot.Send(r, nil)
		cancel()
		if err == nil {
			early++ // the answer was faster than the break. the program ends before it saves that
		} else if masto.Code(err) != 0 {
			return err
		}
		// the server can still work on it, so one look is not enough.
		found := 0
		for range 10 {
			if found, err = posted(ctx, bot, n.Status.ID, words); err != nil {
				return err
			}
			if found > 0 {
				break
			}
			if err = lab.Pause(ctx, 200*time.Millisecond); err != nil {
				return err
			}
		}
		if found > 0 {
			there++
		} else {
			again++
			if _, err = bot.Post(ctx, answer(owner, n.Status.ID, words)); err != nil {
				return err
			}
		}
		if _, err = owner.wait(ctx, words); err != nil {
			return err
		}
		found, err = posted(ctx, bot, n.Status.ID, words)
		if err = errors.Join(err, expect(found == 1, "the answer is there %d times", found)); err != nil {
			return err
		}
		got, err := owner.find(ctx, words)
		if err = errors.Join(err, expect(len(got) == 1, "the owner got the answer %d times", len(got))); err != nil {
			return err
		}
	}
	h.note("after 10 breaks the answer was there %d times, and was sent again %d times. %d breaks came too late", there, again, early)
	return expect(early < 10, "no break came before the answer of the server")
}

func limit(ctx context.Context, h *home) error {
	bot, owner, err := pair(ctx, h)
	if err != nil {
		return err
	}
	h.measure(h.place, "characters", strconv.Itoa(h.limit))
	name := "@" + owner.address + " "
	link := "https://" + h.domain + "/" + strings.Repeat("a", 60) + " "
	for what, start := range map[string]string{"ascii": name, "with a link": name + link} {
		for _, sign := range []string{"a", "é", "😀"} {
			room := h.limit - utf8.RuneCountInString(start)
			if _, err = bot.Post(ctx, masto.Post{Text: start + strings.Repeat(sign, room), Visibility: masto.Direct}); err != nil {
				return fmt.Errorf("%s: %d signs %s: %w", what, h.limit, sign, err)
			}
			_, err = bot.Post(ctx, masto.Post{Text: start + strings.Repeat(sign, room+1), Visibility: masto.Direct})
			if err = expect(masto.Code(err) == 400 || masto.Code(err) == 422, "%s: one sign %s too many: %v", what, sign, err); err != nil {
				return err
			}
		}
	}
	_, err = bot.Post(ctx, masto.Post{Text: name + strings.Repeat("a", h.limit), Visibility: masto.Direct})
	h.measure(h.place, "one character too many", strconv.Itoa(masto.Code(err)))
	return nil
}

// longText has what a real answer has, and is longer than two posts.
func longText(least int) string {
	var b strings.Builder
	for i := 0; utf8.RuneCountInString(b.String()) < least; i++ {
		fmt.Fprintf(&b, "Part %d: a *star*, an _under_score_, <b>html</b> & 1 < 2, @carol and #tag.\n", i)
		fmt.Fprintf(&b, "- a list\n1. a number\n    func f(x int) { return x[0] }  // two  spaces\n\n\nhttps://one.test/@carol/a_b_c?x=1&y=2 😀 é\n\n")
		if i%7 == 6 {
			b.WriteString(strings.Repeat("nospace", 60) + "\n\n")
		}
	}
	return strings.TrimSpace(b.String())
}

func thread(ctx context.Context, h *home) error {
	bot, err := h.bot(ctx)
	if err != nil {
		return err
	}
	owners, err := h.owners(ctx)
	if err != nil {
		return err
	}
	for _, owner := range owners {
		word := unique()
		if _, err = owner.tell(ctx, bot, word); err != nil {
			return err
		}
		n, err := bot.wait(ctx, word)
		if err != nil {
			return err
		}
		long := longText(h.limit * 2)
		room := h.limit - utf8.RuneCountInString("@"+owner.address+" "+write("(99/99)\n"))
		parts := text.Split(long, room, write)
		if err = expect(len(parts) >= 3, "%d parts", len(parts)); err != nil {
			return err
		}
		mark, err := owner.newest(ctx)
		if err != nil {
			return err
		}
		under := n.Status.ID
		for i, part := range parts {
			s, err := bot.Post(ctx, answer(owner, under, fmt.Sprintf("(%d/%d)\n%s", i+1, len(parts), part)))
			if err != nil {
				return err
			}
			if err = errors.Join(h.check(ctx, s, bot, owner), expect(s.ReplyTo == under, "it is under another post")); err != nil {
				return err
			}
			under = s.ID
		}
		// the owner gets all parts. the numbers in them give the order.
		got := map[int]string{}
		var order []int
		linked := 0
		for range 60 {
			all, err := owner.After(ctx, mark, 20)
			if err != nil {
				return err
			}
			clear(got)
			order, linked = nil, 0
			for _, a := range all {
				if a.Status == nil || !strings.HasPrefix(a.Account.URL, h.URL+"/") || a.Account.Username != "bot" {
					continue
				}
				shown, err := text.Plain(a.Status.Content, owner.Username, owner.server.host())
				if err != nil {
					return err
				}
				var i, of int
				head, rest, _ := strings.Cut(shown, "\n")
				if _, err = fmt.Sscanf(head, "(%d/%d)", &i, &of); err != nil || of != len(parts) {
					continue
				}
				// a line break that is not a <br> is only a space for the one who reads it.
				if breaks := strings.Count(a.Status.Content, "<br"); breaks < strings.Count(shown, "\n") {
					return fmt.Errorf("part %d has %d lines, and %d line breaks in its html", i, strings.Count(shown, "\n")+1, breaks)
				}
				got[i] = rest
				order = append(order, i)
				if a.Status.ReplyTo != "" {
					linked++
				}
			}
			if len(order) >= len(parts) {
				break
			}
			if err = lab.Pause(ctx, 300*time.Millisecond); err != nil {
				return err
			}
		}
		h.note("%d characters are %d parts for %s. they arrive in the order %v, and %d are a reply there", utf8.RuneCountInString(long), len(parts), owner.address, order, linked)
		if err = expect(len(order) == len(parts) && len(got) == len(parts), "%d parts were sent, and %d arrived", len(parts), len(order)); err != nil {
			return err
		}
		for i, want := range parts {
			shown := strings.ReplaceAll(strings.ReplaceAll(got[i+1], "\u200b", ""), "/%40", "/@")
			if shown != want {
				at := 0
				for at < min(len(shown), len(want)) && shown[at] == want[at] {
					at++
				}
				return fmt.Errorf("part %d differs at %d of %d: %q and not %q", i+1, at, len(want), cutAt(shown, at), cutAt(want, at))
			}
		}
	}
	return nil
}

func cutAt(s string, at int) string { return s[max(0, at-30):min(len(s), at+60)] }

func incoming(ctx context.Context, h *home) error {
	bot, err := h.bot(ctx)
	if err != nil {
		return err
	}
	owners, err := h.owners(ctx)
	if err != nil {
		return err
	}
	for _, owner := range owners {
		word := unique()
		lines := []string{
			word + " first line", "second line 1 < 2 & 3", "", "see https://example.org/a_b?c=1&d=2 and `x := a[0]`", "", "```", "func f() {", "    return", "}", "```", "", "end",
		}
		if _, err = owner.tell(ctx, bot, strings.Join(lines, "\n")); err != nil {
			return err
		}
		n, err := bot.wait(ctx, word)
		if err != nil {
			return err
		}
		h.note("from %s: %s", owner.address, n.Status.Content)
		got, err := text.Plain(n.Status.Content, bot.Username, bot.server.host())
		if err != nil {
			return err
		}
		if want := strings.Join(lines, "\n"); got != want {
			return fmt.Errorf("from %s: %q and not %q", owner.address, got, want)
		}
	}
	return nil
}

func scopes(ctx context.Context, h *home) error {
	owner, err := h.at(ctx, h.place, "owner")
	if err != nil {
		return err
	}
	all := strings.Fields(lab.Scopes)
	// without one of them, at least one call of the bot must fail.
	for left := -1; left < len(all); left++ {
		some := slices.Clone(all)
		name := "all"
		if left >= 0 {
			name = all[left]
			some = slices.Delete(some, left, left+1)
		}
		c, g, err := h.lab.Client(ctx, h.Server, "dave", strings.Join(some, " "))
		if err != nil {
			return err
		}
		calls := map[string]error{}
		_, calls["self"] = c.Self(ctx)
		_, calls["lookup"] = c.Lookup(ctx, owner.address, h.domain)
		_, _, calls["notifications"] = c.Page(ctx, url.Values{"limit": {"1"}})
		s, err := c.Post(ctx, masto.Post{Text: "@" + owner.address + " " + unique(), Visibility: masto.Direct})
		calls["post"] = err
		if err != nil { // a post to look at
			other, err := h.at(ctx, h.place, "dave")
			if err != nil {
				return err
			}
			if s, err = other.tell(ctx, owner, unique()); err != nil {
				return err
			}
		}
		_, calls["replies"] = c.Replies(ctx, s.ID)
		calls["delete"] = c.Delete(ctx, s.ID)
		var failed []string
		for call, err := range calls {
			if err != nil {
				failed = append(failed, fmt.Sprintf("%s %d", call, masto.Code(err)))
			}
		}
		slices.Sort(failed)
		if left < 0 {
			if err = expect(len(failed) == 0, "with %q these fail: %q", g.Scope, failed); err != nil {
				return err
			}
			continue
		}
		h.measure(h.place, "without "+name, strings.Join(failed, ", "))
	}
	return nil
}

func revoked(ctx context.Context, h *home) error {
	owner, err := h.at(ctx, h.place, "owner")
	if err != nil {
		return err
	}
	c, g, err := h.lab.Client(ctx, h.Server, "dave", lab.Scopes)
	if err != nil {
		return err
	}
	s, err := c.Post(ctx, masto.Post{Text: "@" + owner.address + " " + unique(), Visibility: masto.Direct})
	if err != nil {
		return err
	}
	if err = g.Revoke(ctx); err != nil {
		return err
	}
	_, self := c.Self(ctx)
	_, _, page := c.Page(ctx, nil)
	_, post := c.Post(ctx, masto.Post{Text: "@" + owner.address + " no", Visibility: masto.Direct})
	_, replies := c.Replies(ctx, s.ID)
	for name, err := range map[string]error{"self": self, "notifications": page, "post": post, "replies": replies} {
		if err == nil {
			return fmt.Errorf("a revoked token still works for %s", name)
		}
		h.measure(h.place, "revoked: "+name, strconv.Itoa(masto.Code(err)))
	}
	return nil
}
