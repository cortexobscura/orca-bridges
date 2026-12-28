package engine

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"testing"
)

const (
	keyA, keyB = "AAAA", "BBBB"
	keyP, keyQ = "PPPP", "QQQQ"
	keyGuest   = "GGGG"
)

// faults has how often something goes wrong, from 0 to 1.
type faults struct {
	stuck  float64 // the transport keeps a message and forgets to send it
	fail   float64 // the relay refuses a message
	gone   float64 // a message is deleted here before it went out, one time
	broken float64 // Send returns an error, with or without the message
	double float64
	late   int     // a message takes up to so many ticks, so they change places
	lost   float64 // the relay loses a message, and nobody knows
}

// group is the group of the four in memory. Each member has a view of its own.
type group struct {
	rand    *rand.Rand
	faults  faults
	members []string
	views   map[string]*view
	tick    int
	passed  []string // the texts that the relay did not lose
	past    []string // who was a member
}

// view is the transport of one member.
type view struct {
	*group
	key      string
	last     uint64
	messages map[uint64]Message
	coming   []coming
	gone     map[string]bool // the texts that were deleted
	bad      uint64          // a message that cannot be loaded
	down     bool            // the connection ended
}

type coming struct {
	at int
	Message
}

func newGroup() *group {
	g := &group{rand: rand.New(rand.NewPCG(1, 1)), members: []string{keyA, keyB, keyP, keyQ}, views: map[string]*view{}} // #nosec G404 -- a test
	for _, key := range []string{keyA, keyB, keyP, keyQ, keyGuest} {
		g.views[key] = &view{group: g, key: key, messages: map[uint64]Message{}, gone: map[string]bool{}}
	}
	return g
}

func (g *group) happens(chance float64) bool { return chance > 0 && g.rand.Float64() < chance }

// step is one tick of the network.
func (g *group) step() {
	g.tick++
	for _, key := range []string{keyA, keyB, keyP, keyQ, keyGuest} {
		v := g.views[key]
		v.coming = slices.DeleteFunc(v.coming, func(c coming) bool {
			if c.at > g.tick {
				return false
			}
			v.add(c.Message)
			return true
		})
	}
}

func (v *view) add(m Message) uint64 {
	v.last += 1 + uint64(v.rand.IntN(3)) // #nosec G115 -- a small number. other chats have ids too
	v.messages[v.last] = m
	return v.last
}

// post is what a member writes, or a note about a change. It goes to the members of
// now, and not to the writer.
func (g *group) post(from string, m Message) {
	if g.happens(g.faults.lost) {
		return
	}
	g.passed = append(g.passed, m.Text)
	m.Key, m.Ready = from, true
	for _, key := range g.members {
		if key == from && !m.Change {
			continue
		}
		copies := 1
		if g.happens(g.faults.double) {
			copies = 2
		}
		for range copies {
			g.views[key].coming = append(g.views[key].coming, coming{g.tick + g.rand.IntN(g.faults.late+1), m})
		}
	}
}

// change writes the note of a change at once into each view.
func (g *group) change() {
	for _, v := range g.views {
		v.add(Message{Change: true, Ready: true, Text: "somebody was added, and removed again"})
	}
}

// ended is the error of each call after the end of the connection.
func (v *view) ended() error {
	if v.down {
		return errBroken
	}
	return nil
}

func (v *view) Members(context.Context) ([]string, error) { return slices.Clone(v.members), v.ended() }

func (v *view) Past(context.Context) ([]string, error) { return slices.Clone(v.past), v.ended() }

func (v *view) Messages(_ context.Context, after uint64) ([]uint64, error) {
	var ids []uint64
	for id := range v.messages {
		if id > after {
			ids = append(ids, id)
		}
	}
	return ids, v.ended() // in any order
}

func (v *view) Message(_ context.Context, id uint64) (Message, error) {
	m, there := v.messages[id]
	if v.down {
		return m, errBroken
	}
	if !there {
		return m, ErrGone
	}
	if id == v.bad {
		return Message{}, ErrUnreadable
	}
	return m, nil
}

var errBroken = errors.New("the connection to the transport ended")

func (v *view) Send(_ context.Context, text string) (uint64, error) {
	broken := v.happens(v.faults.broken) || v.down
	if v.down || broken && v.happens(0.5) {
		return 0, errBroken
	}
	id := v.add(Message{Key: v.key, Text: text, Ready: true})
	if !v.happens(v.faults.stuck) {
		v.deliver(id)
	}
	if broken {
		return 0, errBroken
	}
	return id, nil
}

// deliver gives a message to the relay.
func (v *view) deliver(id uint64) {
	m := v.messages[id]
	if !v.gone[m.Text] && v.happens(v.faults.gone) {
		v.gone[m.Text] = true
		delete(v.messages, id)
		if v.happens(0.5) {
			v.post(v.key, Message{Text: m.Text})
		}
		return
	}
	m.Out = Delivered
	if v.happens(v.faults.fail) {
		m.Out = Failed
	} else {
		v.post(v.key, Message{Text: m.Text})
	}
	v.messages[id] = m
}

func (v *view) Resend(_ context.Context, id uint64) error {
	if _, there := v.messages[id]; !there || v.down {
		return errBroken
	}
	v.deliver(id)
	return nil
}

// inbox returns the texts that a member got from another one.
func (g *group) inbox(of, from string) []string {
	v := g.views[of]
	var texts []string
	for id := range v.last + 1 {
		if m, there := v.messages[id]; there && m.Key == from && !m.Change {
			texts = append(texts, m.Text)
		}
	}
	return texts
}

func must[T any](t testing.TB) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}
