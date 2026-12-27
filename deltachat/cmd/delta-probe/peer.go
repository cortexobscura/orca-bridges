package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const peerUsage = `usage: delta-probe peer <command> -dir folder [-core file]
  setup              makes five accounts on the relay in TEST_RELAY: two bots, two
                     people and a guest. the first four are in one group
  jobs               both bots run. bot-a orders -repo and each -link from bot-b,
                     on the real github and with the runner of -model
  load               -orders orders with an answer each, with kills. bot-b is off
                     for -off in the middle. no real web and no real model
  guest              a person adds the guest while the bots work, -trials times
  hostile            bot-b is a hostile peer of bot-a. it uses the runner of -model
  bot                runs the bot -name. the other commands start it
  yes                the word of the person for the bot -name after a stop

-model is claude:<name> or local:<name>@<address of the chat completions>.
the folder has private keys. it must be outside of a repository.
`

const (
	botA, botB       = "bot-a", "bot-b"
	personA, personB = "person-a", "person-b"
	guestName        = "guest"
)

var fourNames = []string{botA, botB, personA, personB}

// group is what setup leaves for the other commands. The ids are the ones in the
// account of the name.
type group struct {
	Chats map[string]uint32 `json:"chats"`
	Keys  map[string]string `json:"keys"`
	Guest uint32            `json:"guest"` // the contact, in the account of person-a
}

// botConfig is the file of one bot.
type botConfig struct {
	Chat  uint32      `json:"chat"`
	Floor uint32      `json:"floor"`
	Keys  keys        `json:"keys"`
	List  jobList     `json:"list"`
	Model modelConfig `json:"model"`
	Pages string      `json:"pages"` // a file in the place of the web
}

// peerRun has the choices of the operator.
type peerRun struct {
	settings
	name   string
	repo   string
	links  []string
	model  modelConfig
	orders int
	off    time.Duration
	trials int
	only   string
}

func peer(ctx context.Context, args []string) error {
	commands := map[string]func(context.Context, peerRun) error{
		"setup": peerSetup, "bot": peerBot, "yes": peerYes, "jobs": peerJobs,
		"load": peerLoad, "guest": peerGuest, "hostile": peerHostile,
	}
	if len(args) == 0 || commands[args[0]] == nil {
		return errors.New("name a command\n" + peerUsage)
	}
	r := peerRun{}
	var model string
	flags := flag.NewFlagSet("peer "+args[0], flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprint(os.Stderr, peerUsage) }
	flags.StringVar(&r.binary, "core", "", "")
	flags.StringVar(&r.dir, "dir", "", "")
	flags.StringVar(&r.name, "name", "", "")
	flags.StringVar(&r.repo, "repo", "", "")
	flags.Func("link", "", func(s string) error { r.links = append(r.links, s); return nil })
	flags.StringVar(&model, "model", "", "")
	flags.IntVar(&r.orders, "orders", 100, "")
	flags.DurationVar(&r.off, "off", 62*time.Minute, "")
	flags.IntVar(&r.trials, "trials", 5, "")
	flags.StringVar(&r.only, "only", "", "")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if r.dir == "" || flags.NArg() > 0 {
		return errors.New("-dir is missing, or there are too many arguments\n" + peerUsage)
	}
	syscall.Umask(0o077)
	var err error
	if r.dir, err = filepath.Abs(r.dir); err != nil {
		return err
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil { // #nosec G703 -- the operator names the folder
		return err
	}
	if model != "" {
		kind, name, _ := strings.Cut(model, ":")
		name, address, _ := strings.Cut(name, "@")
		r.model = modelConfig{Kind: kind, Name: name, Address: address}
	}
	if r.binary == "" {
		if r.binary, err = deltachat.Fetch(ctx, r.dir); err != nil {
			return err
		}
	}
	return commands[args[0]](ctx, r)
}

func readFile(path string, into any) error {
	raw, err := strict.ReadFile(path, filepath.Base(path), maxReply)
	if err != nil {
		return err
	}
	return strict.Decode(raw, into)
}

func writeFile(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func (r peerRun) party(name string) *party {
	return &party{settings: r.in(name), name: strings.ReplaceAll(name, "-", " "), bot: strings.HasPrefix(name, "bot")}
}

// configure changes the file of a bot. The bot reads it at its next start.
func (r peerRun) configure(name string, change func(*botConfig)) error {
	path := filepath.Join(r.dir, name, "bot.json")
	var c botConfig
	if err := readFile(path, &c); err != nil {
		return err
	}
	change(&c)
	return writeFile(path, c)
}

// peerSetup pairs each account with person-a by a link, and then person-a makes
// the group. The bots get the four keys from here: on one computer we can read
// all of them at their own account.
func peerSetup(ctx context.Context, r peerRun) error {
	if r.relay = os.Getenv("TEST_RELAY"); r.relay == "" {
		return errors.New("set TEST_RELAY to the host name of the relay")
	}
	g := group{Chats: map[string]uint32{}, Keys: map[string]string{}}
	parties := map[string]*party{}
	for _, name := range append(slices.Clone(fourNames), guestName) {
		p := r.party(name)
		parties[name] = p
		defer p.stop()
		if err := p.start(ctx); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	host := parties[personA]
	contacts := map[string]uint32{}
	var seen [][2]string
	for _, name := range []string{botA, botB, personB, guestName} {
		p := parties[name]
		link, err := p.InviteLink(ctx, p.account)
		if err != nil {
			return err
		}
		chat, _, err := host.join(ctx, link, "hello "+name)
		if err != nil {
			return fmt.Errorf("pairing with %s: %w", name, deltachat.Hide(err, link))
		}
		if err := p.WithdrawInvites(ctx, p.account); err != nil {
			return err
		}
		with, err := host.Members(ctx, host.account, chat)
		if err != nil {
			return err
		}
		if len(with) != 1 {
			return errors.New("a direct chat does not have one contact")
		}
		contacts[name] = with[0]
		pair, err := host.Fingerprints(ctx, host.account, with[0])
		if err != nil {
			return err
		}
		seen = append(seen, pair)
	}
	// The key that is in each pair is the one of person-a.
	own := seen[0][0]
	if !slices.Contains(seen[1][:], own) {
		own = seen[0][1]
	}
	g.Keys[personA] = own
	for i, name := range []string{botA, botB, personB, guestName} {
		g.Keys[name] = seen[i][0]
		if seen[i][0] == own {
			g.Keys[name] = seen[i][1]
		}
	}
	g.Guest = contacts[guestName]

	chat, err := host.CreateGroup(ctx, host.account, "peer probe")
	if err != nil {
		return err
	}
	g.Chats[personA] = chat
	for _, name := range []string{botA, botB, personB} {
		if err := host.AddMember(ctx, host.account, chat, contacts[name]); err != nil {
			return err
		}
	}
	const ready = "the group is ready"
	if _, err := host.say(ctx, chat, ready, 0); err != nil {
		return err
	}
	for _, name := range []string{botA, botB, personB} {
		p := parties[name]
		err := p.event(ctx, "the group", func(e deltachat.Event) bool {
			m, err := p.Message(ctx, p.account, e.MsgID)
			if err != nil || m.Text != ready {
				return false
			}
			g.Chats[name] = m.ChatID
			return true
		})
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if err := sleep(ctx, quiet); err != nil {
		return err
	}
	for _, name := range []string{botA, botB} {
		p := parties[name]
		ids, err := p.MessageIDs(ctx, p.account, g.Chats[name])
		if err != nil {
			return err
		}
		other := botB
		if name == botB {
			other = botA
		}
		c := botConfig{
			Chat: g.Chats[name], Floor: slices.Max(ids),
			Keys: keys{Self: g.Keys[name], Peer: g.Keys[other], People: [2]string{g.Keys[personA], g.Keys[personB]}},
		}
		b := bot{core: p.Client, account: p.account, chat: c.Chat, keys: c.Keys}
		if equal, err := b.four(ctx); err != nil || !equal {
			return errors.Join(err, fmt.Errorf("%s does not see the four keys in the group", name))
		}
		if err := writeFile(filepath.Join(r.dir, name, "bot.json"), c); err != nil {
			return err
		}
	}
	fmt.Println("ok: the group has two bots and two people, and both bots see the four keys")
	return writeFile(filepath.Join(r.dir, "group.json"), g)
}

// peerYes leaves a file for the running bot, with the id of the stop of now.
func peerYes(_ context.Context, r peerRun) error {
	var st state
	raw, found, err := statefile.Read(filepath.Join(r.dir, r.name, "state.json"), "the state")
	if err == nil && found {
		err = strict.Decode(raw, &st)
	}
	if err != nil {
		return err
	}
	if st.Stopped == "" {
		return errNotStopped
	}
	fmt.Println("yes to", r.name, "after:", st.Stopped)
	path := filepath.Join(r.dir, r.name, "yes")
	if err := os.WriteFile(path+".tmp", []byte(st.Stop), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

var errNotStopped = errors.New("the bot is not stopped")

// peerBot runs one bot until something fails. Who started it starts it again.
func peerBot(ctx context.Context, r peerRun) error {
	dir := filepath.Join(r.dir, r.name)
	var c botConfig
	if err := readFile(filepath.Join(dir, "bot.json"), &c); err != nil {
		return err
	}
	p := r.party(r.name)
	defer p.stop()
	log := &journal{path: filepath.Join(dir, "log.jsonl")}
	b := &bot{chat: c.Chat, floor: c.Floor, keys: c.Keys, dir: dir, now: time.Now, note: log.note, pause: p.pause}
	b.point = func(name string) { crashPoint(dir, name, p, log.note) }
	b.jobs = jobs{list: c.List, web: directWeb()}
	if c.Pages != "" {
		web := &pages{note: log.note}
		if err := readFile(c.Pages, &web.all); err != nil {
			return err
		}
		b.jobs.web = web
	}
	var err error
	if b.jobs.model, err = c.Model.runner(log.note); err != nil {
		return err
	}
	if err := b.load(); err != nil {
		return err
	}
	log.note("start", nil)
	// The first look at the inbox brings what was changed while the bot was off.
	if err := p.start(ctx); err != nil {
		return err
	}
	b.core, b.account = p.Client, p.account
	log.note("online", nil)
	network := time.Now()
	for {
		if err := b.round(ctx); err != nil {
			return err
		}
		if err := b.hear(ctx); err != nil {
			return err
		}
		if time.Since(network) > time.Minute {
			network = time.Now()
			if err := p.MaybeNetwork(ctx); err != nil {
				return err
			}
		}
		if len(b.st.Jobs) > 0 && b.st.Stopped == "" {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-p.events:
			if !ok {
				return errors.New("core ended")
			}
		case <-time.After(time.Second):
		}
	}
}

// journal is the evidence of a run. A kill of the process loses no line of it.
type journal struct {
	mu   sync.Mutex
	path string
}

func (j *journal) note(event string, more fields) {
	j.mu.Lock()
	defer j.mu.Unlock()
	line := fields{"at": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), "event": event}
	for k, v := range more {
		line[k] = v
	}
	raw, err := json.Marshal(line)
	if err != nil {
		return
	}
	f, err := os.OpenFile(j.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 -- own folder
	if err != nil {
		return
	}
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
}

// crashPoint kills this process, when the file "crash" names the point. "self"
// leaves core to end by itself, "both" kills core first, "soon" kills both in the
// next 3 ms, and "hold" only waits, so that something else can happen there.
func crashPoint(dir, name string, p *party, note func(string, fields)) {
	path := filepath.Join(dir, "crash")
	raw, err := os.ReadFile(path) // #nosec G304 -- own folder
	if err != nil {
		return
	}
	how, where, _ := strings.Cut(string(raw), " ")
	if where != name || os.Remove(path) != nil {
		return
	}
	note("crash", fields{"point": name, "how": how})
	die := func() { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL); select {} }
	switch how {
	case "self":
		die()
	case "both":
		p.Kill()
		die()
	case "soon":
		time.AfterFunc(rand.N(3*time.Millisecond), func() { // #nosec G404 -- not a secret
			p.Kill()
			die()
		})
	case "hold":
		time.Sleep(20 * time.Second)
	}
}

// page is one answer of the web in a rehearsal.
type page struct {
	Status   int    `json:"status"`
	Type     string `json:"type"`
	Location string `json:"location,omitempty"`
	Body     string `json:"body"`
	Repeat   int    `json:"repeat,omitempty"` // the body so many times
	WaitMS   int    `json:"wait_ms,omitempty"`
}

// pages is in the place of the network only. The checks of hosts, redirects, types
// and sizes are the real ones. It notes each request that they let out.
type pages struct {
	all  map[string]page
	note func(event string, more fields)
}

func (p *pages) RoundTrip(r *http.Request) (*http.Response, error) {
	p.note("web", fields{"url": r.URL.String()})
	page, ok := p.all[r.URL.String()]
	if !ok {
		page.Status = http.StatusNotFound
	}
	select {
	case <-time.After(time.Duration(page.WaitMS) * time.Millisecond):
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	h := http.Header{"Content-Type": {page.Type}}
	if page.Location != "" {
		h.Set("Location", page.Location)
	}
	return &http.Response{
		StatusCode: page.Status, Header: h, Request: r, ProtoMajor: 1, ProtoMinor: 1,
		Body: readCloser{strings.NewReader(strings.Repeat(page.Body, max(1, page.Repeat)))},
	}, nil
}

type readCloser struct{ *strings.Reader }

func (readCloser) Close() error { return nil }
