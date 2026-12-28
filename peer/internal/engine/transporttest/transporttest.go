// Package transporttest has the tests that each engine.Transport must pass: the false one
// of the engine and the one over Delta Chat.
package transporttest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
)

// Group is a group of the four and what a test can do to it from the outside.
type Group struct {
	engine.Transport
	Self, Peer, Guest string // keys
	// Write makes another member write a text, or a note about a change.
	Write func(key, text string, note bool)
	// Visit makes the guest come, and go when in is false. With no note, all notes about
	// it are gone.
	Visit func(in, note bool)
	// Delete removes a message, and Spoil makes it one that cannot be loaded.
	Delete, Spoil func(id uint64)
	// End breaks the connection.
	End func()
}

// Run runs all tests. open makes a new group for each one.
func Run(t *testing.T, open func(t *testing.T) Group) {
	for name, test := range map[string]func(*testing.T, Group){
		"members": members, "messages": messages, "own": own, "changes": changes, "errors": errs, "end": end,
	} {
		t.Run(name, func(t *testing.T) { test(t, open(t)) })
	}
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func last(t *testing.T, g Group) uint64 {
	t.Helper()
	ids := must[[]uint64](t)(g.Messages(t.Context(), 0))
	if len(ids) == 0 {
		return 0
	}
	return slices.Max(ids)
}

func members(t *testing.T, g Group) {
	four := must[[]string](t)(g.Members(t.Context()))
	if len(four) != 4 || !slices.Contains(four, g.Self) || !slices.Contains(four, g.Peer) || slices.Contains(four, "") {
		t.Fatalf("the members are %q", four)
	}
	g.Visit(true, true)
	if five := must[[]string](t)(g.Members(t.Context())); len(five) != 5 || !slices.Contains(five, g.Guest) {
		t.Errorf("with a guest: %q", five)
	}
}

// messages: a new one has a higher id than all before it, also a note.
func messages(t *testing.T, g Group) {
	for n := range 6 {
		before := last(t, g)
		g.Write(g.Peer, "text", n%2 == 1)
		ids := must[[]uint64](t)(g.Messages(t.Context(), before))
		if len(ids) != 1 || ids[0] <= before {
			t.Fatalf("after %d there are %d", before, ids)
		}
		m := must[engine.Message](t)(g.Message(t.Context(), ids[0]))
		if m.Key != g.Peer || !m.Ready || m.Altered || m.Change != (n%2 == 1) || !m.Change && m.Text != "text" {
			t.Errorf("got %+v", m)
		}
	}
}

// own: a message is there at once, with exactly its text, and later with a relay.
func own(t *testing.T, g Group) {
	for _, text := range []string{"one line", "two\nlines \t ", `a \u0041 b`, "ü 🎈\u202e", strings.Repeat("long ", 10_000)} {
		before := last(t, g)
		id := must[uint64](t)(g.Send(t.Context(), text))
		if ids := must[[]uint64](t)(g.Messages(t.Context(), before)); !slices.Equal(ids, []uint64{id}) {
			t.Fatalf("the message %d is not alone in %d", id, ids)
		}
		m := must[engine.Message](t)(g.Message(t.Context(), id))
		if m.Key != g.Self || m.Text != text || !m.Ready || m.Change || m.Out != engine.Delivered {
			t.Errorf("got %+v for %q", m, text)
		}
		if err := g.Resend(t.Context(), id); err != nil {
			t.Error(err)
		}
	}
}

func changes(t *testing.T, g Group) {
	if past := must[[]string](t)(g.Past(t.Context())); len(past) != 0 {
		t.Fatalf("former members: %q", past)
	}
	before := last(t, g)
	g.Visit(true, false)
	g.Visit(false, false)
	if ids := must[[]uint64](t)(g.Messages(t.Context(), before)); len(ids) != 0 {
		t.Errorf("notes: %d", ids)
	}
	if past := must[[]string](t)(g.Past(t.Context())); !slices.Equal(past, []string{g.Guest}) {
		t.Errorf("former members: %q", past)
	}
	g.Visit(true, true)
	if past := must[[]string](t)(g.Past(t.Context())); len(past) != 0 {
		t.Errorf("a member is a former one: %q", past)
	}
	ids := must[[]uint64](t)(g.Messages(t.Context(), before))
	if len(ids) != 1 || !must[engine.Message](t)(g.Message(t.Context(), ids[0])).Change {
		t.Errorf("the guest left the notes %d", ids)
	}
}

func errs(t *testing.T, g Group) {
	g.Write(g.Peer, "one", false)
	one := last(t, g)
	g.Write(g.Peer, "two", false)
	two := last(t, g)
	g.Write(g.Peer, "three", false)
	g.Delete(one)
	g.Spoil(two)
	if _, err := g.Message(t.Context(), one); !errors.Is(err, engine.ErrGone) || errors.Is(err, engine.ErrUnreadable) {
		t.Errorf("a deleted message: %v", err)
	}
	if _, err := g.Message(t.Context(), two); !errors.Is(err, engine.ErrUnreadable) || errors.Is(err, engine.ErrGone) {
		t.Errorf("a broken message: %v", err)
	}
	if m, err := g.Message(t.Context(), last(t, g)); err != nil || m.Text != "three" {
		t.Errorf("the next one: %+v, %v", m, err)
	}
}

func end(t *testing.T, g Group) {
	g.Write(g.Peer, "one", false)
	id := last(t, g)
	g.End()
	for name, call := range map[string]func(context.Context) error{
		"Members":  func(ctx context.Context) error { _, err := g.Members(ctx); return err },
		"Past":     func(ctx context.Context) error { _, err := g.Past(ctx); return err },
		"Messages": func(ctx context.Context) error { _, err := g.Messages(ctx, 0); return err },
		"Message":  func(ctx context.Context) error { _, err := g.Message(ctx, id); return err },
		"Send":     func(ctx context.Context) error { _, err := g.Send(ctx, "x"); return err },
		"Resend":   func(ctx context.Context) error { return g.Resend(ctx, id) },
	} {
		if err := call(t.Context()); err == nil || errors.Is(err, engine.ErrGone) || errors.Is(err, engine.ErrUnreadable) {
			t.Errorf("%s with no connection: %v", name, err)
		}
	}
}
