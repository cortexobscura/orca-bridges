package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/lab"
)

// A proof checks one group of facts. Each one makes accounts of its own.
type proof struct {
	name string
	run  func(ctx context.Context, h *home) error
	// alone is for a proof that stops the server, or counts for the whole program.
	alone bool
	// server is the only one for this proof, or nothing for all.
	server string
}

// A home is what one proof has.
type home struct {
	*lab.Lab
	version string // what the server says about itself
	lock    sync.Mutex
	notes   []string
	ends    []func()
	asIs    bool // leave the archive of new accounts as the server makes it
}

func (h *home) prosody() bool { return strings.Contains(h.version, "Prosody") }

// whole says that the times of the server are whole seconds.
func (h *home) whole() bool { return strings.Contains(h.version, "Prosody 0.12") }

func (h *home) note(format string, args ...any) {
	h.lock.Lock()
	defer h.lock.Unlock()
	h.notes = append(h.notes, fmt.Sprintf(format, args...))
}

// A person is an account with one connection.
type person struct {
	*chat.Session
	home    *home
	address string
	options chat.Options

	lock  sync.Mutex
	nodes []*chat.Node
	bell  chan struct{}
}

func (p *person) on(n *chat.Node) {
	p.lock.Lock()
	p.nodes = append(p.nodes, n)
	p.lock.Unlock()
	select {
	case p.bell <- struct{}{}:
	default:
	}
}

// got gives all that came until now.
func (p *person) got() []*chat.Node {
	p.lock.Lock()
	defer p.lock.Unlock()
	return append([]*chat.Node(nil), p.nodes...)
}

// login connects a person, in the way that change says.
func (h *home) login(ctx context.Context, address, resource string, change func(*chat.Options)) (*person, error) {
	p := &person{home: h, address: address, bell: make(chan struct{}, 1)}
	p.options = h.Options(address, resource, p.on)
	if change != nil {
		change(&p.options)
	}
	return p, p.again(ctx)
}

// again logs in with the same options as the last time.
func (p *person) again(ctx context.Context) error {
	s, err := chat.Login(ctx, p.options)
	if err != nil {
		return err
	}
	p.Session = s
	p.home.lock.Lock()
	p.home.ends = append(p.home.ends, s.Cut)
	p.home.lock.Unlock()
	if !p.home.prosody() || p.home.asIs {
		return nil
	}
	// prosody keeps nothing until the account asks for it.
	if err = s.Archive(ctx); errors.Is(err, chat.ErrArchiveOff) {
		return s.Enable(ctx)
	}
	return nil
}

// back is again, and online.
func (p *person) back(ctx context.Context) error {
	if err := p.again(ctx); err != nil {
		return err
	}
	return p.ready(ctx, 0)
}

// person makes an account and logs it in, online.
func (h *home) person(ctx context.Context, name, domain string) (*person, error) {
	address, err := h.Account(ctx, name, domain)
	if err != nil {
		return nil, err
	}
	p, err := h.login(ctx, address, "one", nil)
	if err != nil {
		return nil, err
	}
	return p, p.ready(ctx, 0)
}

// ready goes online, and waits until the server did it.
func (p *person) ready(ctx context.Context, priority int) error {
	if err := p.Online(priority); err != nil {
		return err
	}
	return p.Ping(ctx)
}

// people makes a bot and an owner.
func (h *home) people(ctx context.Context, domain string) (bot, owner *person, err error) {
	if bot, err = h.person(ctx, "bot", domain); err != nil {
		return nil, nil, err
	}
	owner, err = h.person(ctx, "owner", domain)
	return bot, owner, err
}

// patience is how long a stanza can need.
const patience = 20 * time.Second

// wait waits for a stanza.
func (p *person) wait(ctx context.Context, what string, is func(*chat.Node) bool) (*chat.Node, error) {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	for {
		for _, n := range p.got() {
			if is(n) {
				return n, nil
			}
		}
		select {
		case <-p.bell:
		case <-time.After(300 * time.Millisecond):
		case <-ctx.Done():
			return nil, fmt.Errorf("%s did not get %s", p.address, what)
		}
	}
}

// message waits for a message with this id.
func (p *person) message(ctx context.Context, id string) (*chat.Node, error) {
	return p.wait(ctx, "the message "+id, func(n *chat.Node) bool { return n.Name.Local == "message" && n.Attr["id"] == id })
}

// count says how many messages with this id came.
func (p *person) count(id string) (n int) {
	for _, one := range p.got() {
		if one.Name.Local == "message" && one.Attr["id"] == id {
			n++
		}
	}
	return n
}

// nothing fails when a stanza came that is like this. from sends a message after it, and
// that one must arrive, so the way is open and what was sent before is through.
func (p *person) nothing(ctx context.Context, from *person, what string, is func(*chat.Node) bool) error {
	id := chat.ID()
	if err := from.Send(ctx, p.address, id, "the last one"); err != nil {
		return err
	}
	if _, err := p.message(ctx, id); err != nil {
		return err
	}
	for _, n := range p.got() {
		if is(n) {
			return fmt.Errorf("%s got %s", p.address, what)
		}
	}
	return nil
}

func live(ctx context.Context, out io.Writer, path, only string) error {
	config, err := lab.ReadConfig(path)
	if err != nil {
		return err
	}
	l, err := lab.New(config)
	if err != nil {
		return err
	}
	if err = l.Closed(ctx); err != nil {
		return err
	}
	version, err := l.Ready(ctx)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(out, strings.TrimSpace(version))

	var (
		group         sync.WaitGroup
		lock          sync.Mutex
		number, wrong int
		slots         = make(chan bool, 8)
	)
	one := func(p proof) {
		ctx, cancel := context.WithTimeout(ctx, 100*time.Second)
		defer cancel()
		h := &home{Lab: l, version: version}
		start := time.Now()
		err := safely(func() error { return p.run(ctx, h) })
		for _, end := range h.ends {
			end()
		}
		lock.Lock()
		defer lock.Unlock()
		var b bytes.Buffer
		number++
		if err != nil {
			wrong++
			_, _ = fmt.Fprintf(&b, "FAIL %s: %v\n", p.name, err)
		} else {
			_, _ = fmt.Fprintf(&b, "ok   %-62s %.1fs\n", p.name, time.Since(start).Seconds())
		}
		for _, n := range h.notes {
			_, _ = fmt.Fprintln(&b, "       ", n)
		}
		text := b.String()
		if l.Told(text) {
			wrong++
			text = "FAIL the output of " + p.name + " has the password in it, so it is not here\n"
		}
		_, _ = io.WriteString(out, text)
	}
	wanted := func(p proof) bool {
		return strings.HasPrefix(p.name, only) && (p.server == "" || strings.Contains(strings.ToLower(version), p.server))
	}
	for _, p := range proofs {
		if !p.alone && wanted(p) {
			group.Go(func() {
				slots <- true
				defer func() { <-slots }()
				one(p)
			})
		}
	}
	group.Wait()
	for _, p := range proofs {
		if p.alone && wanted(p) {
			one(p)
		}
	}
	_, _ = fmt.Fprintf(out, "%d proofs, %d failed\n", number, wrong)
	if wrong > 0 || number == 0 {
		return errors.New("not proved")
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
