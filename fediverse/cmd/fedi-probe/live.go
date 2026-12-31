package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cortexobscura/orca-bridges/fediverse/internal/lab"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
)

// A proof checks one group of facts, for a bot that lives on one server.
type proof struct {
	name string
	run  func(ctx context.Context, h *home) error
}

// A person is an account of the lab with its client.
type person struct {
	*masto.Client
	masto.Account
	address string // the full one
	server  *place
}

// A place is one server.
type place struct {
	lab.Server
	domain string
	limit  int
}

func (p *place) host() string { return strings.TrimPrefix(p.URL, "https://") }

// A home is the server of the bot, with the people of one proof. They sign in when the
// proof first asks for them.
type home struct {
	*place
	other  *place
	lab    *lab.Lab
	people map[string]*person
	ids    map[string]string
	notes  []string
	wrong  []error
}

func (h *home) note(format string, args ...any) {
	h.notes = append(h.notes, fmt.Sprintf(format, args...))
}

// measure notes a result that can differ between servers, and compares it with the one
// of the config. The proof goes on, so one run shows all that is wrong.
func (h *home) measure(on *place, name, got string) {
	h.note("%s: %s = %s", on.domain, name, got)
	if want, ok := on.Expect[name]; !ok || want != got {
		h.wrong = append(h.wrong, fmt.Errorf("%s: %s is %q, and the config expects %q", on.domain, name, got, want))
	}
}

// at gives an account, with the scopes of the bot and the ones to change its name.
func (h *home) at(ctx context.Context, p *place, name string) (*person, error) {
	key := name + "@" + p.domain
	if one := h.people[key]; one != nil {
		return one, nil
	}
	scopes := lab.Scopes
	if name != "bot" {
		scopes += " write:accounts write:follows"
	}
	c, _, err := h.lab.Client(ctx, p.Server, name, scopes)
	if err != nil {
		return nil, err
	}
	a, err := c.Self(ctx)
	if err != nil {
		return nil, err
	}
	one := &person{Client: c, Account: a, address: masto.Address(a, p.domain), server: p}
	if one.address != key {
		return nil, fmt.Errorf("%s is signed in as %s", key, one.address)
	}
	h.people[key] = one
	return one, nil
}

// check is masto.Check with the id that the bot has for the owner.
func (h *home) check(ctx context.Context, s masto.Status, bot, owner *person) error {
	key := bot.address + " " + owner.address
	if h.ids[key] == "" {
		a, err := bot.Lookup(ctx, owner.address, h.domain)
		if err != nil {
			return err
		}
		h.ids[key] = a.ID
	}
	return masto.Check(s, bot.ID, h.ids[key])
}

func (h *home) bot(ctx context.Context) (*person, error) { return h.at(ctx, h.place, "bot") }

// owners gives the owner on the server of the bot and the one on the other server.
func (h *home) owners(ctx context.Context) ([]*person, error) {
	near, err := h.at(ctx, h.place, "owner")
	if err != nil {
		return nil, err
	}
	far, err := h.at(ctx, h.other, "owner")
	return []*person{near, far}, err
}

func live(ctx context.Context, out io.Writer, path, only string) error {
	config, err := lab.ReadConfig(path)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "fedi-probe-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	l, err := lab.New(config, dir)
	if err != nil {
		return err
	}
	if err = l.Closed(ctx); err != nil {
		return err
	}
	places := make([]*place, len(config.Servers))
	for i, s := range config.Servers {
		if places[i], err = ready(ctx, l, s); err != nil {
			return err
		}
	}

	if err = introduce(ctx, l, places, out); err != nil {
		return err
	}

	var (
		group         sync.WaitGroup
		lock          sync.Mutex
		number, wrong int
		slots         = make(chan bool, 6)
	)
	for _, p := range proofs {
		for i, at := range places {
			if !strings.HasPrefix(p.name, only) {
				continue
			}
			group.Go(func() {
				slots <- true
				defer func() { <-slots }()
				ctx, cancel := context.WithTimeout(ctx, 100*time.Second)
				defer cancel()
				h := &home{place: at, other: places[1-i], lab: l, people: map[string]*person{}, ids: map[string]string{}}
				start := time.Now()
				err := errors.Join(append([]error{safely(func() error { return p.run(ctx, h) })}, h.wrong...)...)
				lock.Lock()
				defer lock.Unlock()
				var b bytes.Buffer
				number++
				if err != nil {
					wrong++
					_, _ = fmt.Fprintf(&b, "FAIL %-50s %s: %v\n", p.name, at.domain, err)
				} else {
					_, _ = fmt.Fprintf(&b, "ok   %-50s %s %.1fs\n", p.name, at.domain, time.Since(start).Seconds())
				}
				for _, n := range h.notes {
					_, _ = fmt.Fprintln(&b, "       ", n)
				}
				text := b.String()
				if l.Told(text) {
					wrong++
					text = "FAIL the output of " + p.name + " has a secret in it, so it is not here\n"
				}
				_, _ = io.WriteString(out, text)
			})
		}
	}
	group.Wait()
	_, _ = fmt.Fprintf(out, "%d proofs, %d failed\n", number, wrong)
	if wrong > 0 || number == 0 {
		return errors.New("not proved")
	}
	return nil
}

// introduce lets the people of the two servers write to each other one time. The first
// post to a new server can come much later than the next ones: that server must first ask
// for the key of the sender, and can refuse posts until it has it.
func introduce(ctx context.Context, l *lab.Lab, places []*place, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	for i, at := range places {
		h := &home{place: at, other: places[1-i], lab: l, people: map[string]*person{}, ids: map[string]string{}}
		to, err := h.at(ctx, h.other, "dave")
		if err != nil {
			return err
		}
		start := time.Now()
		for _, name := range []string{"owner", "bot", "mallory", "dave", "carol"} {
			from, err := h.at(ctx, at, name)
			if err != nil {
				return err
			}
			word := unique()
			if _, err = from.Post(ctx, masto.Post{Text: "@" + to.address + " " + word, Visibility: masto.Direct}); err != nil {
				return err
			}
			if _, err = to.wait(ctx, word); err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintf(out, "first posts of 5 accounts from %s to %s: %.1fs\n", at.domain, h.other.domain, time.Since(start).Seconds())
	}
	return nil
}

func safely(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return f()
}

// ready waits for a server, and asks for its domain and its limit.
func ready(ctx context.Context, l *lab.Lab, s lab.Server) (*place, error) {
	c := masto.New(s.URL, "", l.HTTP())
	var err error
	for range 80 {
		var i masto.Instance
		if i, err = c.Instance(ctx); err == nil {
			u, _ := url.Parse(s.URL)
			if i.Domain != u.Hostname() && !strings.HasSuffix(u.Hostname(), "."+i.Domain) {
				return nil, fmt.Errorf("%s says that its domain is %q", s.URL, i.Domain)
			}
			return &place{Server: s, domain: i.Domain, limit: i.Configuration.Statuses.MaxCharacters}, nil
		}
		if err := lab.Pause(ctx, 500*time.Millisecond); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("%s is not ready: %w", s.URL, err)
}

// wait asks for the notifications of someone until one has this text in it.
func (p *person) wait(ctx context.Context, text string) (masto.Notification, error) {
	for range 90 {
		n, err := p.find(ctx, text)
		if err != nil || len(n) > 0 {
			return first(n), err
		}
		if err = lab.Pause(ctx, 400*time.Millisecond); err != nil {
			break
		}
	}
	return masto.Notification{}, fmt.Errorf("%s got no post with %q", p.address, text)
}

func first(n []masto.Notification) masto.Notification {
	if len(n) == 0 {
		return masto.Notification{}
	}
	return n[0]
}

// find gives the mentions of someone that have this text in them.
func (p *person) find(ctx context.Context, text string) ([]masto.Notification, error) {
	all, err := p.After(ctx, "", 80)
	return slices.DeleteFunc(all, func(n masto.Notification) bool {
		return n.Type != "mention" || n.Status == nil || !strings.Contains(n.Status.Content, text)
	}), err
}

// nothing fails when someone got a post with this text. Other posts are sent to them
// after it, and all of them must arrive, so the way to them works. Posts to another server
// arrive in any order, so there it takes more of them, and a longer wait after the last
// one. A post that comes even later is not seen.
func (p *person) nothing(ctx context.Context, by *person, text string) error {
	number, more := 1, time.Second
	if p.server != by.server {
		number, more = 5, 4*time.Second
	}
	var sent []string
	for range number {
		word := "sentinel" + unique()
		if _, err := by.Post(ctx, masto.Post{Text: "@" + p.address + " " + word, Visibility: masto.Direct}); err != nil {
			return err
		}
		sent = append(sent, word)
	}
	for _, word := range sent {
		if _, err := p.wait(ctx, word); err != nil {
			return err
		}
	}
	if err := lab.Pause(ctx, more); err != nil {
		return err
	}
	got, err := p.find(ctx, text)
	if err == nil && len(got) > 0 {
		err = fmt.Errorf("%s got %q", p.address, got[0].Status.Content)
	}
	return err
}
