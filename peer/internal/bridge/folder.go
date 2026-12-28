// Package bridge is the program of one owner: its folder, the account of the bot, the
// pairing with the bot of somebody else, the block, and the run.
package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/peer/internal/delta"
	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
	"github.com/cortexobscura/orca-bridges/peer/internal/hint"
)

const (
	pairingFile = "pairing.json"
	blockedFile = "blocked"
	lockFile    = "program.lock"
)

// Core is the part of the client that the program uses.
type Core interface {
	delta.Core
	AccountIDs(ctx context.Context) ([]uint32, error)
	AddAccount(ctx context.Context) (uint32, error)
	IsConfigured(ctx context.Context, account uint32) (bool, error)
	SetConfig(ctx context.Context, account uint32, key, value string) error
	AddTransport(ctx context.Context, account uint32, link string) error
	StartIO(ctx context.Context, account uint32) error
	Connectivity(ctx context.Context, account uint32) (uint32, error)
	Events(ctx context.Context, account uint32) ([]deltachat.Event, error)
	Chat(ctx context.Context, account, contact uint32) (uint32, error)
	InviteLink(ctx context.Context, account uint32) (string, error)
	WithdrawInvites(ctx context.Context, account uint32) error
	CreateGroup(ctx context.Context, account uint32, name string) (uint32, error)
	AddMember(ctx context.Context, account, chat, contact uint32) error
	GroupLink(ctx context.Context, account, chat uint32) (string, error)
	WithdrawGroup(ctx context.Context, account, chat uint32) error
	Join(ctx context.Context, account uint32, link string) (uint32, error)
	Delete(ctx context.Context, account uint32, ids ...uint32) error
	Done() <-chan struct{}
	Kill()
	Stop()
}

// Terminal is where the owner reads secrets and says yes.
type Terminal interface {
	Show(text string) error
	// Ask shows a question and returns the line that the owner writes.
	Ask(ctx context.Context, question string) (string, error)
}

// Folder is the data folder. It is for one bot and one peer.
type Folder struct {
	dir string
	out io.Writer
	log *slog.Logger

	// These are what a test changes.
	fetch func(ctx context.Context, dir string) (string, error)
	start func(binary, accounts string) (Core, error)
	sync  func(*os.File) error
	point func(name string) // a place where a test kills the program
	web   http.RoundTripper
	// rounds is codeRounds.
	rounds int
	now    func() time.Time // the wall clock
}

// pairing is pairing.json. The keys in it are the only proof of who somebody is. The
// numbers of contacts and chats only mean something in the database of this account.
type pairing struct {
	Version int `json:"version"`
	// Self is the key of the bot, and Owner the one of its owner.
	Self    string `json:"self,omitempty"`
	Owner   string `json:"owner,omitempty"`
	Contact uint32 `json:"contact,omitempty"` // of the owner

	// Role is what this side does in the pairing that has begun: make the group, or join
	// it. It is "" before that.
	Role string `json:"role,omitempty"`
	Chat uint32 `json:"chat,omitempty"`
	// Closed says that the link of the group is withdrawn.
	Closed bool   `json:"closed,omitempty"`
	Peer   string `json:"peer,omitempty"` // the key of the other bot

	// PeerOwner and Paired are there only after the yes of the owner.
	PeerOwner string    `json:"peer_owner,omitempty"`
	Paired    time.Time `json:"paired,omitzero"`
	// ID is new with each yes. The state of the engine has it too.
	ID string `json:"id,omitempty"`
}

const (
	makes = "make"
	joins = "join"
)

func (p pairing) keys() engine.Keys {
	return engine.Keys{Self: p.Self, Peer: p.Peer, People: [2]string{p.Owner, p.PeerOwner}}
}

func (p pairing) complete() bool { return !p.Paired.IsZero() }

// again is the pairing from its start. The account and its owner stay.
func (p pairing) again() pairing {
	return pairing{Version: 1, Self: p.Self, Owner: p.Owner, Contact: p.Contact}
}

var (
	errNoAccount = hint.Error("there is no complete account yet: run %s", "setup")
	errNoOwner   = hint.Error("the bot does not know you yet: run %s", "setup")
	errNotPaired = hint.Error("the bot is not paired: run %s", "pair")
	errBlocked   = hint.Error("the peer is blocked. to end that, run %s and look at the code again", "pair")
)

// Open opens the folder. It changes nothing in it.
func Open(dir string, out io.Writer, log *slog.Logger) (*Folder, error) {
	syscall.Umask(0o077)
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s is not there: run %s", dir, hint.Command("setup"))
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be a folder that only you can open: run chmod 700 on it", dir)
	}
	return &Folder{dir: dir, out: out, log: log, fetch: deltachat.Fetch, sync: (*os.File).Sync, rounds: codeRounds, now: func() time.Time { return time.Now().Round(0) }, point: func(string) {},
		start: func(binary, accounts string) (Core, error) { return deltachat.Start(binary, accounts) }}, nil
}

func (f *Folder) in(name string) string { return filepath.Join(f.dir, name) }

func (f *Folder) coreDir() string { return filepath.Join(f.dir, "core", deltachat.Version()) }

func (f *Folder) say(format string, args ...any) { _, _ = fmt.Fprintf(f.out, format+"\n", args...) }

// lock keeps a second program away from the folder. ask, allow, block and status work
// without it.
func (f *Folder) lock() (func(), error) { return engine.Lock(f.in(lockFile)) }

func (f *Folder) load() (p pairing, err error) {
	raw, found, err := statefile.Read(f.in(pairingFile), pairingFile)
	if err != nil {
		return p, err
	}
	if !found {
		return pairing{Version: 1}, nil
	}
	if err := strict.Decode(raw, &p); err != nil {
		return p, fmt.Errorf("%s: %w", pairingFile, err)
	}
	if p.Version != 1 || p.complete() && (p.Chat == 0 || p.Self == "" || p.Owner == "" || p.Peer == "" || p.PeerOwner == "") {
		return p, errors.New(pairingFile + " is damaged, or from another version")
	}
	return p, nil
}

func (f *Folder) save(p pairing) error {
	return statefile.Writer{Sync: f.sync}.Save(f.in(pairingFile), p)
}

// block is the file of a block. A new block has a new id.
type block struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

// blocked returns the block of now. An id of "" is none. A file that cannot be read is a
// block too.
func (f *Folder) blocked() block {
	raw, err := strict.ReadFile(f.in(blockedFile), blockedFile, 1<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return block{}
	}
	var b block
	if err != nil || json.Unmarshal(raw, &b) != nil || b.ID == "" {
		b.ID = "unreadable"
	}
	return b
}

// link is one running core with the account of the bot.
type link struct {
	Core
	account uint32
	events  <-chan deltachat.Event
	end     func()
}

// open starts core and does not go online. It removes the invites of the account, so that
// a crash in setup leaves none. was is the id of the block that the caller knows. Each
// other one kills core at once.
func (f *Folder) open(ctx context.Context, was string) (*link, error) {
	binary, err := deltachat.Path(f.coreDir())
	if err != nil {
		return nil, err
	}
	c, err := f.start(binary, f.in("accounts"))
	if errors.Is(err, fs.ErrNotExist) {
		err = fmt.Errorf("%w: run %s", err, hint.Command("setup"))
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	l := &link{Core: c, end: func() { cancel(); c.Stop() }}
	go func() {
		for f.blocked().ID == was {
			select {
			case <-c.Done():
				return
			case <-time.After(blockLook):
			}
		}
		c.Kill()
	}()
	ids, err := c.AccountIDs(ctx)
	if err == nil && len(ids) > 1 {
		err = fmt.Errorf("the accounts folder has %d accounts and not one", len(ids))
	}
	if err == nil && len(ids) == 1 {
		l.account = ids[0]
		var ready bool
		if ready, err = c.IsConfigured(ctx, l.account); ready && err == nil {
			err = c.WithdrawInvites(ctx, l.account)
		}
	}
	if err != nil {
		l.end()
		return nil, err
	}
	return l, nil
}

// blockLook is how often a running program looks for a block. Each message also looks for
// itself, right before it goes to core.
const blockLook = 200 * time.Millisecond

// next waits for an event, or for some time. It fails when core or the program ends.
func (l *link) next(ctx context.Context, wait time.Duration) (e deltachat.Event, err error) {
	select {
	case <-ctx.Done():
		return e, ctx.Err()
	case <-l.Done():
		return e, errEnded
	case e, ok := <-l.events:
		if !ok {
			return e, errEnded
		}
		return e, nil
	case <-time.After(wait):
		return e, nil
	}
}

var errEnded = errors.New("core ended")

// listen passes the events of the account on, until core or ctx ends.
func (l *link) listen(ctx context.Context) {
	events := make(chan deltachat.Event, 1000)
	l.events = events
	go func() {
		defer close(events)
		for {
			batch, err := l.Events(ctx, l.account)
			if err != nil {
				return
			}
			for _, e := range batch {
				select {
				case events <- e:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
}

// online goes online and waits until core has read the inbox. It returns with what was
// changed while the bot was off. A new account would lose a handshake that comes before.
func (l *link) online(ctx context.Context, slow func()) error {
	l.listen(ctx)
	if err := l.StartIO(ctx, l.account); err != nil {
		return err
	}
	begin := time.Now()
	for {
		e, err := l.next(ctx, slowConnect)
		if err != nil {
			return err
		}
		if e.Kind == deltachat.ImapInboxIdle {
			return nil
		}
		if slow != nil && time.Since(begin) >= slowConnect {
			slow()
			slow = nil
		}
	}
}

const slowConnect = 30 * time.Second
