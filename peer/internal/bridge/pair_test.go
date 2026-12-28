package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
	"github.com/cortexobscura/orca-bridges/peer/internal/delta"
	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
	"github.com/cortexobscura/orca-bridges/peer/internal/hint"
)

// TestPairAndWork: from nothing to an answer in both directions, with only the commands.
func TestPairAndWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		one, two := w.a.order(), w.b.order()
		w.both(t, time.Minute)
		if !one() || !two() || w.a.reads.Load() != 1 || w.b.reads.Load() != 1 {
			t.Errorf("the orders got no answer:\n%s\n%s", &w.a.log, &w.b.log)
		}
		if texts := w.b.person.Texts(w.a.bot); len(texts) != 2 {
			t.Errorf("a person of the other side reads %q, and not an order and an answer", texts)
		}
		for _, s := range []*side{w.a, w.b} {
			if ok, err := s.f.Status(); ok || err != nil { // it does not run now
				t.Error(ok, err)
			}
			if !strings.Contains(s.shown.String(), code(s.pairing().keys(), fewRounds)) {
				t.Error("the owner did not see the code")
			}
			if _, err := s.f.ready(); err != nil {
				t.Error(err)
			}
			for _, secret := range linkForm.FindAllString(s.shown.String(), -1) {
				if s.logged(secret) || strings.Contains(s.out.String(), secret) {
					t.Error("a link is in the log or in the output")
				}
			}
			for _, name := range s.files(".") {
				raw, _ := os.ReadFile(s.f.in(name))
				if strings.Contains(string(raw), "secret0") {
					t.Errorf("%s has a link", name)
				}
			}
		}
		if err := w.a.pair(How{}); err != nil || !strings.Contains(w.a.out.String(), "paired already") {
			t.Errorf("pair again: %v", err)
		}
	})
}

// TestKillInPairing: a kill at each point, on each side, also inside of each save.
func TestKillInPairing(t *testing.T) {
	points := map[string][]string{
		"a": {"made", "saved the group", "added the owner", "made the link", "somebody joined", "withdrew the link", "showed the code", "began", "paired"},
		"b": {"has the link", "opened the link", "added the owner", "showed the code", "began", "paired"},
	}
	for name, all := range points {
		for n := range 6 {
			all = append(all, fmt.Sprint("save ", n+1))
		}
		for _, point := range all {
			inBubble(t, name+" "+point, func(t *testing.T) {
				w := newWorld(t)
				w.a.setup()
				w.b.setup()
				s := map[string]*side{"a": w.a, "b": w.b}[name]
				saves, killed := 0, false
				s.die = func(at string) bool {
					if at == "save" {
						saves++
						at = fmt.Sprint("save ", saves)
					}
					killed = killed || at == point
					return at == point
				}
				w.pairUp(t)
				if !killed && !strings.HasPrefix(point, "save") {
					t.Error("the point was never reached")
				}
				for _, s := range []*side{w.a, w.b} {
					s.write("jobs.json", list)
				}
				one, two := w.a.order(), w.b.order()
				w.both(t, time.Minute)
				if !one() || !two() {
					t.Error("they do not work together")
				}
			})
		}
	}
}

// TestNothingBeforeTheYes: until the own yes, the other side gets no answer, and run and
// ask are refused. An order that came before the yes, from the peer, is done after it.
func TestNothingBeforeTheYes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		for _, s := range []*side{w.a, w.b} {
			if err := s.run(time.Second); !errors.Is(err, errNotPaired) {
				t.Errorf("before setup: %v", err)
			}
			s.setup()
			s.write("jobs.json", list)
		}
		early := func() bool { return false }
		w.b.before = func() {
			time.Sleep(time.Hour)
			early = w.a.order()
			if err := w.a.run(time.Minute); err != nil {
				t.Error(err)
			}
			if len(w.a.bot.Texts(w.b.bot)) != 0 || w.b.reads.Load() != 0 || early() {
				t.Error("something went out before the yes")
			}
			if err := w.b.f.Ask("release-notes", []byte(`{"repo":"example/tool"}`)); !errors.Is(err, errNotPaired) {
				t.Errorf("ask before the yes: %v", err)
			}
			if err := w.b.run(time.Minute); !errors.Is(err, engine.ErrRunning) {
				t.Errorf("run beside pair: %v", err)
			}
		}
		w.pairUp(t)
		w.both(t, time.Minute)
		if !early() || w.b.reads.Load() != 1 {
			t.Error("the order from before the yes got no answer")
		}
	})
}

// TestOnlyTheGroup: only the group of the code that the question names is a yes to it, and
// nobody knows before which one that is.
func TestOnlyTheGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		shown := code(w.b.pairing().keys(), fewRounds)
		if err := w.b.f.Block(t.Context()); err != nil {
			t.Fatal(err)
		}
		words := []string{"YES", " yes", "y", "", shown, shown[:4], "0" + shown[:5], "0" + shown[30:]}
		for _, word := range append(words, slices.Repeat([]string{"other"}, 20)...) {
			w.b.say = word
			if err := w.b.pair(How{}); err == nil || !strings.Contains(err.Error(), "not this group of the code") || w.b.f.blocked().ID == "" {
				t.Errorf("%q: %v", word, err)
			}
		}
		if slices.Sort(w.b.asked); len(slices.Compact(w.b.asked)) < 2 {
			t.Error("it is always the same group")
		}
		w.b.say = "yes"
		if err := w.b.pair(How{}); err != nil {
			t.Error(err)
		}
	})
	seen := map[int]bool{}
	for range 1000 {
		n, err := anyGroup()
		if err != nil || n < 1 || n > codeGroups {
			t.Fatal(n, err)
		}
		seen[n] = true
	}
	if len(seen) != codeGroups {
		t.Errorf("only the groups %v", seen)
	}
}

// TestPaste: lines that came with the link answer nothing, also when they have a group of
// the code. Somebody in the middle can know all four keys before.
func TestPaste(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.a.setup()
		w.b.setup()
		shown := code(engine.Keys{Self: w.a.bot.Key, Peer: w.b.bot.Key, People: [2]string{w.a.person.Key, w.b.person.Key}}, fewRounds)
		w.b.paste = "\n\nyes\n" + strings.Repeat(shown[len(shown)-5:]+"\n", 5)
		w.b.say = "-" // nothing more
		go func() { _ = w.a.pair(How{}) }()
		if err := w.b.pair(How{Join: true}); err == nil || !strings.Contains(err.Error(), "was stopped") || w.b.pairing().complete() {
			t.Errorf("a paste answered the question about the code: %v", err)
		}
		if !strings.Contains(w.b.shown.String(), shown) {
			t.Error("there was no code")
		}
	})
}

// TestNoYes: any other word changes nothing, and no forgets the group.
func TestNoYes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.a.setup()
		w.b.setup()
		w.a.say, w.b.say = "y", "no"
		var all sync.WaitGroup
		for _, s := range []*side{w.a, w.b} {
			all.Go(func() {
				if s.pair(How{Join: s == w.b}) == nil {
					t.Error("paired with no yes")
				}
			})
		}
		all.Wait()
		if p := w.a.pairing(); p.complete() || p.Chat == 0 {
			t.Errorf("after another word: %+v", p)
		}
		if p := w.b.pairing(); p != (pairing{Version: 1, Self: w.b.bot.Key, Owner: w.b.person.Key, Contact: p.Contact}) {
			t.Errorf("after no: %+v", p)
		}
		w.a.say = "no"
		if w.a.pair(How{}) == nil {
			t.Error("paired after a no")
		}
		w.a.say, w.b.say = "yes", "yes"
		w.a.to.set("") // the owners do not use the old link again
		w.pairUp(t)
	})
}

// TestSomebodyElse: a change of the group before the yes ends the pairing, and one before
// the code does too.
func TestSomebodyElse(t *testing.T) {
	for name, early := range map[string]bool{"before the code": true, "before the yes": false} {
		inBubble(t, name, func(t *testing.T) {
			w := newWorld(t)
			w.a.setup()
			w.b.setup()
			guest, _ := w.net.Person("guest")
			enter := sync.OnceFunc(func() {
				if err := w.a.app.AddMember(t.Context(), 1, w.a.person.Group(), w.a.person.Contact(guest)); err != nil {
					t.Error(err)
				}
			})
			if early {
				w.a.f.point = func(point string) {
					if point == "withdrew the link" {
						enter()
					}
				}
			} else {
				w.a.before, w.b.before = enter, enter
			}
			var all sync.WaitGroup
			for _, s := range []*side{w.a, w.b} {
				all.Go(func() {
					if err := s.pair(How{Join: s == w.b}); !errors.Is(err, errMembers) {
						t.Errorf("got %v", err)
					}
				})
			}
			all.Wait()
			if w.a.pairing().complete() || w.b.pairing().complete() {
				t.Error("paired with a guest in the group")
			}
		})
	}
}

// TestManInTheMiddle: a false bot b between the two is in both groups. The codes are not
// the same.
func TestManInTheMiddle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		other := newWorld(t) // the group that the attacker makes for b
		other.net = w.net
		other.a = w.side(t, "middle a")
		m := w.side(t, "middle b")
		other.a.to, m.from = &way{}, w.a.to
		w.b.from = other.a.to
		for _, s := range []*side{w.a, w.b, other.a, m} {
			s.setup()
			s.say = "no"
		}
		var all sync.WaitGroup
		for _, s := range []*side{w.a, w.b, other.a, m} {
			all.Go(func() { _ = s.pair(How{Join: s == w.b || s == m}) })
		}
		all.Wait()
		find := func(s *side) string { return codeForm.FindString(s.shown.String()) }
		if one, two := find(w.a), find(w.b); one == "" || two == "" || one == two {
			t.Errorf("the codes are %q and %q", one, two)
		}
	})
}

// TestTwoWithTheLink: when two bots come in with the link, the pairing ends.
func TestTwoWithTheLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.a.setup()
		_, thief := w.net.Person("thief")
		_, second := w.net.Person("second")
		go func() {
			link, err := w.b.from.wait(t.Context())
			if err != nil {
				t.Error(err)
			}
			for _, c := range []interface {
				Join(context.Context, uint32, string) (uint32, error)
			}{thief, second} {
				if _, err := c.Join(t.Context(), 1, link); err != nil {
					t.Error(err)
				}
			}
		}()
		if err := w.a.pair(How{}); !errors.Is(err, errMembers) {
			t.Errorf("got %v", err)
		}
	})
}

// TestLinkIsWithdrawn: also when the owner ends the program. With a new start there is a
// link again.
func TestLinkIsWithdrawn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.a.setup()
		w.b.setup()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := w.a.f.Pair(ctx, w.a, How{}); err == nil || !strings.Contains(err.Error(), "to go on") {
			t.Errorf("got %v", err)
		}
		p := w.a.pairing()
		if p.Chat == 0 || w.a.bot.Open(p.Chat) || w.a.bot.Open(0) {
			t.Errorf("%+v, the link is open: %v", p, w.a.bot.Open(p.Chat))
		}
		w.pairUp(t) // b opens the old link first
		if w.a.pairing().Chat != p.Chat {
			t.Error("it made a second group")
		}
	})
}

// TestFresh: pair -new forgets a pairing after a yes, and the old group is nothing any more.
func TestFresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		old := w.a.pairing().Chat
		w.a.say = "no"
		if w.a.pair(How{Fresh: true}) == nil || !w.a.pairing().complete() {
			t.Fatal("a pairing went away with no yes")
		}
		w.a.say = "yes"
		w.a.to.set("")
		var all sync.WaitGroup
		for _, s := range []*side{w.a, w.b} {
			all.Go(func() {
				if err := s.pair(How{Fresh: true, Join: s == w.b}); err != nil {
					t.Error(err)
				}
			})
		}
		all.Wait()
		w.same(t)
		if w.a.pairing().Chat == old {
			t.Error("it is the old group")
		}
		one, two := w.a.order(), w.b.order()
		w.both(t, time.Minute)
		if !one() || !two() {
			t.Error("they do not work together")
		}
	})
}

// TestFreshWithdraws: a kill leaves the link open, and pair -new closes it.
func TestFreshWithdraws(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.a.setup()
		w.a.die = func(point string) bool { return point == "made the link" }
		if err := w.a.pair(How{}); err != errKilled {
			t.Fatal(err)
		}
		old := w.a.pairing().Chat
		if !w.a.bot.Open(old) {
			t.Fatal("there is no link")
		}
		w.a.open(w.a.f.dir)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		_ = w.a.f.Pair(ctx, w.a, How{Fresh: true})
		if now := w.a.pairing().Chat; w.a.bot.Open(old) || now == old || now == 0 {
			t.Errorf("the group %d after %d, or the old link is open", now, old)
		}
	})
}

// TestOwnerChanges: somebody else takes the place of the other owner after the code is
// shown. There are four again, and the yes was not for these.
func TestOwnerChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.a.setup()
		w.b.setup()
		guest, _ := w.net.Person("guest")
		w.a.before = func() {
			group, person := w.a.person.Group(), w.a.person
			if err := errors.Join(w.a.app.RemoveMember(t.Context(), 1, group, person.Contact(w.b.person)),
				w.a.app.AddMember(t.Context(), 1, group, person.Contact(guest))); err != nil {
				t.Error(err)
			}
		}
		go func() { _ = w.b.pair(How{Join: true}) }()
		if err := w.a.pair(How{}); !errors.Is(err, errMembers) || w.a.pairing().complete() {
			t.Errorf("got %v", err)
		}
	})
}

// TestBeforeTheYes: what happened in the group before the yes is no stop after it: a note
// that comes some moments after the members, and a guest who left before the yes.
func TestBeforeTheYes(t *testing.T) {
	for _, name := range []string{"a late note", "a guest who left"} {
		inBubble(t, name, func(t *testing.T) {
			w := newWorld(t)
			w.a.setup()
			w.b.setup()
			visit := func() {
				guest, _ := w.net.Person("guest")
				group, contact := w.a.person.Group(), w.a.person.Contact(guest)
				if err := errors.Join(w.a.app.AddMember(t.Context(), 1, group, contact), w.a.app.RemoveMember(t.Context(), 1, group, contact)); err != nil {
					t.Error(err)
				}
			}
			if name == "a late note" {
				w.a.f.point = func(point string) {
					if point == "four" {
						go func() { time.Sleep(noteWait / 2); w.a.app.Note(w.a.person.Group()) }()
					}
				}
			} else {
				w.a.before = sync.OnceFunc(visit)
			}
			w.pairUp(t)
			w.a.write("jobs.json", list)
			one := w.a.order()
			w.b.write("jobs.json", list)
			w.both(t, time.Minute)
			if w.a.logged("stopped") || name == "a late note" && !one() {
				t.Errorf("a stop for what the owner saw:\n%s", &w.a.log)
			}
		})
	}
}

// TestSetup: the owner is who sends the code, and nobody else. The invite is closed after
// it, and a second setup changes nothing.
func TestSetup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		s := w.a
		for _, c := range [][2]string{{"", "x"}, {"https://relay.example.org", "x"}, {"relay.example.org", ""}, {"relay.example.org", "a\nb"}} {
			if err := s.f.Setup(t.Context(), s, c[0], c[1]); err == nil {
				t.Errorf("%q", c)
			}
		}
		if err := s.pair(How{}); !errors.Is(err, errNoOwner) {
			t.Errorf("pair before setup: %v", err)
		}
		stranger, app := w.net.Person("stranger")
		terminal := &showTo{s, func(link, word string) {
			if !s.bot.Open(0) {
				t.Error("the invite is closed too early")
			}
			chat, err := app.Join(t.Context(), 1, link)
			if err == nil {
				_, err = app.Send(t.Context(), 1, chat, strings.Repeat("a", deltachat.MaxLine+1), 0)
			}
			if err == nil {
				_, err = app.Send(t.Context(), 1, chat, "hello", 0)
			}
			if err != nil {
				t.Error(err)
			}
			s.hello(link, " "+strings.ToLower(word)+" ")
		}}
		if err := s.f.Setup(t.Context(), terminal, "relay.example.org", "my bot"); err != nil {
			t.Fatal(err)
		}
		if p := s.pairing(); p.Owner != s.person.Key || p.Owner == stranger.Key || p.Self != s.bot.Key {
			t.Errorf("%+v", p)
		}
		if s.bot.Open(0) {
			t.Error("the invite is open")
		}
		before := s.shown.String()
		if err := s.f.Setup(t.Context(), s, "", ""); err != nil || s.shown.String() != before {
			t.Errorf("a second setup: %v", err)
		}
	})
}

// showTo gives the link and the code to somebody else.
type showTo struct {
	*side
	do func(link, word string)
}

func (s *showTo) Show(text string) error {
	s.do(linkForm.FindString(text), wordForm.FindStringSubmatch(text)[1])
	return nil
}

func TestNobodySendsTheCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		terminal := &showTo{w.a, func(string, string) {}}
		if err := w.a.f.Setup(t.Context(), terminal, "relay.example.org", "x"); err == nil || w.a.pairing().Owner != "" {
			t.Errorf("%v", err)
		}
		w.a.setup() // goes on with the account that is there
		if n := slices.Index(w.a.bot.Calls, "AddTransport"); n < 0 || slices.Contains(w.a.bot.Calls[n+1:], "AddTransport") {
			t.Error("the account was not made one time")
		}
	})
}

// TestSetupStopped: setup says that it downloads, and after a ctrl-c how to go on. The
// invite is closed then, and the account stays.
func TestSetupStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		ctx, stop := context.WithCancel(t.Context())
		terminal := &showTo{w.a, func(string, string) { stop() }}
		err := w.a.f.Setup(ctx, terminal, "relay.example.org", "my bot")
		if err == nil || !strings.Contains(err.Error(), "to go on, run orca-peer setup -relay relay.example.org -name 'my bot' : ") {
			t.Errorf("%v", err)
		}
		if w.a.bot.Open(0) {
			t.Error("the invite is open")
		}
		if out := w.a.out.String(); !strings.HasPrefix(out, "downloading the core of delta chat, v") {
			t.Errorf("it does not say what it does: %q", out)
		}
		w.a.setup()
		if n := slices.Index(w.a.bot.Calls, "AddTransport"); n < 0 || slices.Contains(w.a.bot.Calls[n+1:], "AddTransport") {
			t.Error("the account was not made one time")
		}
	})
}

// TestRelayAsLink: the error says the right form, and no account is made.
func TestRelayAsLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		for _, relay := range []string{"https://relay.example.org", "HTTPS://Relay.Example.org/", "https://me:secret@relay.example.org:443/a?b#c",
			"relay.example.org/", "relay.example.org:443", "me@relay.example.org", " relay.example.org"} {
			err := w.a.f.Setup(t.Context(), w.a, relay, "x")
			if err == nil || !strings.Contains(err.Error(), "only the host name") || !strings.HasSuffix(err.Error(), "write -relay relay.example.org") {
				t.Errorf("%q: %v", relay, err)
			}
		}
		for _, relay := range []string{"", "https://", "relay", "a b"} {
			if err := w.a.f.Setup(t.Context(), w.a, relay, "x"); err == nil || !strings.Contains(err.Error(), "such as -relay relay.example.org") {
				t.Errorf("%q: %v", relay, err)
			}
		}
		if slices.Contains(w.a.bot.Calls, "AddAccount") || slices.Contains(w.a.bot.Calls, "AddTransport") {
			t.Error("an account was made")
		}
	})
}

// TestFolderInHints: what the program shows on the whole way has the folder in each command.
func TestFolderInHints(t *testing.T) {
	hint.Folder("/my bot")
	t.Cleanup(func() { hint.Folder("") })
	const dir = " -dir '/my bot'"
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		a := w.a
		a.order()
		guest, _ := w.net.Person("guest")
		if err := a.app.AddMember(t.Context(), 1, a.person.Group(), a.person.Contact(guest)); err != nil {
			t.Fatal(err)
		}
		w.both(t, time.Minute)
		_, stop, err := engine.Stopped(a.f.dir)
		if err != nil || stop == "" {
			t.Fatalf("no stop: %v", err)
		}
		if _, err := a.f.Status(); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(a.f.Allow(stop), a.f.Block(t.Context())); err != nil {
			t.Fatal(err)
		}
		if _, err := a.f.Status(); err != nil {
			t.Fatal(err)
		}
		all := a.out.String()
		if want := "orca-peer allow" + dir + " " + stop; !strings.Contains(all, want) {
			t.Errorf("no %q in %s", want, all)
		}
		for _, want := range []string{"next: orca-peer pair", "and then orca-peer run", "to start it: orca-peer run",
			"to see that: orca-peer status", "the way back is orca-peer pair"} {
			if !strings.Contains(all, want+dir) {
				t.Errorf("no %q in %s", want+dir, all)
			}
		}
	})
	for _, err := range []error{errNoAccount, errNoOwner, errNotPaired, errBlocked, errMembers, delta.ErrNoBot, delta.ErrNoGroup} {
		if !strings.Contains(err.Error(), dir) {
			t.Errorf("%v", err)
		}
	}
}

// repeats is a core that repeats a link in its error, like the real one can.
type repeats struct{ Core }

func (r repeats) Join(_ context.Context, _ uint32, link string) (uint32, error) {
	return 0, fmt.Errorf("cannot open %s", link)
}

// TestLinkInError: the error goes to the terminal and can be copied, so it has no link.
func TestLinkInError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.a.setup()
		w.b.setup()
		link, err := w.a.bot.Start().InviteLink(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		w.a.to.set(link)
		w.b.f.start = func(string, string) (Core, error) { return repeats{w.b.bot.Start()}, nil }
		if err := w.b.pair(How{Join: true}); err == nil || !strings.Contains(err.Error(), "cannot open") || strings.Contains(err.Error(), link) {
			t.Errorf("got %v", err)
		}
	})
}

// oneWord answers one question, and then the owner closes the terminal.
type oneWord struct {
	*side
	word string
}

func (o *oneWord) Ask(context.Context, string) (string, error) {
	word := o.word
	if o.word = ""; word == "" {
		return "", errors.New("closed")
	}
	return word, nil
}

// TestOwnLink: the link of the own bot is not opened.
func TestOwnLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.b.setup()
		link, err := w.b.bot.Start().InviteLink(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		w.b.kill()
		err = w.b.f.Pair(t.Context(), &oneWord{w.b, link}, How{Join: true})
		if err == nil || !strings.Contains(w.b.out.String(), "link of your own bot") || w.b.pairing().Chat != 0 {
			t.Errorf("%v, %+v\n%s", err, w.b.pairing(), &w.b.out)
		}
	})
}

// TestCodeInAGroup: a code in a group makes nobody the owner, because others can read it.
func TestCodeInAGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		terminal := &showTo{w.a, func(link, word string) {
			ctx, app := t.Context(), w.a.app
			_, err := app.Join(ctx, 1, link)
			group, err2 := app.CreateGroup(ctx, 1, "x")
			_, err3 := app.Send(ctx, 1, group, "the first message makes the group", 0)
			err4 := app.AddMember(ctx, 1, group, w.a.person.Contact(w.a.bot))
			_, err5 := app.Send(ctx, 1, group, word, 0)
			if err := errors.Join(err, err2, err3, err4, err5); err != nil {
				t.Error(err)
			}
		}}
		err := w.a.f.Setup(t.Context(), terminal, "relay.example.org", "x")
		if err == nil || w.a.pairing().Owner != "" || !strings.Contains(w.a.out.String(), "not the code") {
			t.Errorf("%v\n%s", err, &w.a.out)
		}
	})
}

// TestOldInvite: each start closes an invite of the bot that a crash left open.
func TestOldInvite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := paired(t)
		if _, err := w.a.bot.Start().InviteLink(t.Context(), 1); err != nil || !w.a.bot.Open(0) {
			t.Fatal(err)
		}
		w.a.kill()
		if err := w.a.run(time.Minute); err != nil || w.a.bot.Open(0) {
			t.Errorf("%v, or the invite is open", err)
		}
	})
}

// TestNoSecondLink: when a bot is in, a new start makes no new link.
func TestNoSecondLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.a.setup()
		w.b.setup()
		w.a.die = func(point string) bool { return point == "somebody joined" }
		w.pairUp(t)
		if links := linkForm.FindAllString(w.a.shown.String(), -1); len(links) != 2 { // of the bot, and of the group
			t.Errorf("it showed %d links", len(links))
		}
	})
}
