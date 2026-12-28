package engine

import "slices"

// FakeGroup gives the false network to the tests that are in no package of the engine.
func FakeGroup() (t Transport, self, peer, guest string, write func(key, text string, note bool), visit func(in, note bool), remove, spoil func(uint64), end func()) {
	g := newGroup()
	v := g.views[keyA]
	write = func(key, text string, note bool) { v.add(Message{Key: key, Text: text, Change: note, Ready: true}) }
	visit = func(in, note bool) {
		g.members, g.past = slices.Clone(four), nil
		if in {
			g.members = append(g.members, keyGuest)
		} else {
			g.past = []string{keyGuest}
		}
		if note {
			write(keyP, "a note", true)
		}
	}
	remove = func(id uint64) { delete(v.messages, id) }
	spoil = func(id uint64) { v.bad = id }
	return v, keyA, keyB, keyGuest, write, visit, remove, spoil, func() { v.down = true }
}
