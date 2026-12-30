package bridge

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/irc/internal/chat"
	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
)

// steps is a bridge whose Run does not run. A test does each step by hand, so it decides
// what comes between a call and its result.
type steps struct {
	*Bridge
	w   *world
	ctx context.Context
}

// byHand opens the state file, and makes a connection.
func (w *world) byHand() *steps {
	w.t.Helper()
	b := newBridge(w.cfg, password, w.room, w.orca, w.logger())
	b.retryMin = 0
	var err error
	if b.store, err = openStore(w.cfg); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(b.store.close)
	s := &steps{b, w, w.t.Context()}
	w.room.connect()
	s.must(b.hear())
	return s
}

func (s *steps) must(err error) {
	s.w.t.Helper()
	if err != nil {
		s.w.t.Fatal(err)
	}
}

// result waits for the end of the call that f starts. It is not applied yet.
func (s *steps) result(f func(context.Context) error) (apply func()) {
	s.w.t.Helper()
	s.must(f(s.ctx))
	if s.pending != 1 {
		s.w.t.Fatalf("%d calls", s.pending)
	}
	end := <-s.results
	s.pending--
	return func() { s.w.t.Helper(); s.must(end()) }
}

// page reads one page with the next owner, and applies it.
func (s *steps) page() { s.w.t.Helper(); s.result(s.read)() }

// queue has the questions that wait. A star is for one that waits for older ones.
func (s *steps) queue() string {
	var all []string
	for _, q := range s.store.Queue {
		if q.Early {
			q.Text += "*"
		}
		all = append(all, q.Text)
	}
	return strings.Join(all, " / ")
}

func (s *steps) wantQueue(want string) {
	s.w.t.Helper()
	if got := s.queue(); got != want {
		s.w.t.Errorf("the queue is %q, and not %q", got, want)
	}
}

func message(owner, text string, at time.Time) mail.Mail {
	return mail.Mail{Account: owner, Nick: owner, To: "kali", Text: text, ID: "id of " + text, Time: at.Truncate(time.Millisecond)}
}

// Something that the connection told before the last page came counts before that page.
func TestWhatWaitsAtTheLastPage(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		waits chat.Event
		want  string
	}{
		"nothing":           {want: "new"},
		"a lost line":       {chat.Event{Lost: true}, "new*"},
		"an older message":  {chat.Event{Mail: new(message("alice", "old", now.Add(-time.Minute)))}, "old / new"},
		"a new connection":  {chat.Event{Online: &chat.Info{Start: "one", History: chat.OnDisk}}, "new*"},
		"the end of it all": {chat.Event{Offline: chat.ErrOffline}, "new*"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.save(state{})
			s := w.byHand()
			w.room.event(chat.Event{Mail: new(message("bob", "new", now))})
			s.must(s.hear())
			s.page()
			s.wantQueue("new*")
			apply := s.result(s.read)
			if c.waits != (chat.Event{}) {
				w.room.event(c.waits)
			}
			apply()
			s.wantQueue(c.want)
		})
	}
}

// While the bridge looks for the bot, an older question can come.
func TestAnOlderOneComesBeforeTheSend(t *testing.T) {
	now := time.Now()
	old := message("alice", "old", now.Add(-time.Minute))
	for name, c := range map[string]struct {
		comes func(s *steps)
		open  string
		queue string
	}{
		"nothing comes":       {func(*steps) {}, "new", ""},
		"live, not heard yet": {func(s *steps) { s.w.room.event(chat.Event{Mail: &old}) }, "old", "new"},
		"from the history":    {func(s *steps) { s.w.room.history = append(s.w.room.history, old); s.all(false); s.page() }, "", "old* / new"},
		"live and early":      {func(s *steps) { s.in.behind = true; s.w.room.event(chat.Event{Mail: &old}) }, "", "old* / new"},
		"a younger one, early": {func(s *steps) {
			s.in.behind = true
			s.w.room.event(chat.Event{Mail: new(message("bob", "last", now.Add(time.Second)))})
		}, "new", "last*"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.save(state{})
			s := w.byHand()
			s.page()
			s.page()
			w.room.event(chat.Event{Mail: new(message("bob", "new", now))})
			s.must(s.hear())
			apply := s.result(func(ctx context.Context) error { s.ask(ctx); return nil })
			c.comes(s)
			apply()
			open := ""
			if s.store.Open != nil {
				open = s.store.Open.Text
				s.must((<-s.results)()) // the send of it
			}
			if open != c.open {
				t.Errorf("%q goes to the bot, and not %q", open, c.open)
			}
			s.wantQueue(c.queue)
		})
	}
}

// While the first question waits for older ones, nobody looks for the bot.
func TestNoLookForTheBotTooEarly(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{Queue: []question{{N: 1, Owner: "alice", Text: "x", At: time.Now(), Early: true}}})
	s := w.byHand()
	for range 10 {
		s.must(s.work(s.ctx))
	}
	if s.pending != 0 || s.bot.asking {
		t.Errorf("%d calls", s.pending)
	}
	s.store.Queue[0].Early = false
	s.result(s.work)()
	if n := w.orca.looks; n == 0 {
		t.Error("nobody looks for the bot later")
	}
}

// Also a read from time to time goes from owner to owner. What it finds with the first
// one can be younger than what the next one wrote.
func TestALaterReadKeepsTheOrder(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{})
	s := w.byHand()
	s.page()
	s.page()
	now := time.Now()
	w.room.history = []mail.Mail{message("bob", "a", now.Add(-time.Second)), message("alice", "b", now)}
	s.all(false)
	s.page()
	s.wantQueue("b*")
	s.page()
	s.wantQueue("a / b")
}

// All owners must be read, also when the read of one of them fails.
func TestOneOwnerCannotBeRead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{})
	now := time.Now()
	w.room.history = []mail.Mail{message("bob", "old", now.Add(-time.Second)), message("alice", "new", now)}
	w.room.read = func(owner string) error {
		if owner == "bob" {
			return chat.ErrOffline
		}
		return nil
	}
	w.start()
	w.untilLog("the history cannot be read")
	if q := w.state().Queue; len(q) != 1 || q[0].Text != "new" || !q[0].Early {
		t.Errorf("the queue is %+v", q)
	}
	if got := w.orca.texts(); got != "" {
		t.Errorf("the bot has %s", got)
	}
	w.room.set(func() { w.room.read = nil })
	w.untilAsked("old / new")
}

// A send does not make the outbox larger, so it drops no answer.
func TestASendDropsNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var all []answer
	const count = maxOutboxBytes / maxAnswer
	for i := range int64(count) {
		all = append(all, answer{N: i + 1, Owner: "alice", Text: strings.Repeat("x", maxAnswer), At: time.Now()})
	}
	w.save(state{Outbox: all})
	s := w.byHand()
	for range 3 {
		apply := s.result(s.post)
		if n := len(s.store.Outbox); n != count {
			t.Fatalf("%d answers while one is on its way", n)
		}
		apply()
		if n := len(s.store.Outbox); n != count {
			t.Fatalf("%d answers after a part of one", n)
		}
	}
	if got := len(s.store.Outbox[0].Text); got != maxAnswer-3*800 {
		t.Errorf("%d bytes are left", got)
	}
	s.store.say("alice", count+1, strings.Repeat("x", maxAnswer))
	if s.must(s.save()); len(s.store.Outbox) != count || s.store.Outbox[0].N != 2 {
		t.Errorf("the limit does not hold: %d answers", len(s.store.Outbox))
	}
}

// The server can say that an owner is back before the bridge handles that a send found
// them away. Only that owner is tried again at once.
func TestBackDuringASend(t *testing.T) {
	for back, away := range map[string]bool{"Alice": false, "bob": true} {
		t.Run(back, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.room.send = func(sent) (bool, error) { return false, chat.ErrAway }
			w.save(state{Outbox: []answer{{N: 1, Owner: "alice", Text: "x", At: time.Now()}}})
			s := w.byHand()
			apply := s.result(s.post)
			w.room.event(chat.Event{Back: back})
			s.must(s.hear())
			apply()
			if _, got := s.out.away["alice"]; got != away {
				t.Errorf("away is %v", got)
			}
			// It counts for one send only.
			delete(s.out.away, "alice")
			s.result(s.post)()
			if _, got := s.out.away["alice"]; !got {
				t.Error("the next send finds nobody, and the owner is not away")
			}
		})
	}
}

// What is known cannot grow for ever, and what is forgotten does not count as new.
func TestKnownHasALimit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{})
	s := w.byHand()
	start := time.Now().Add(-time.Minute)
	one := func(i int) mail.Mail {
		return message("alice", fmt.Sprint(i), start.Add(time.Duration(i)*time.Millisecond))
	}
	for i := range maxKnown + 1 {
		s.take(one(i), true)
	}
	if n := len(s.place("alice").Known); n != maxKnown/2 {
		t.Errorf("%d are known", n)
	}
	last := s.store.Last
	for i := range maxKnown + 1 {
		s.take(one(i), false)
	}
	if s.store.Last != last {
		t.Errorf("%d are new again", s.store.Last-last)
	}
	s.must(s.save())
	if !strings.Contains(w.log.String(), "too many messages are known") {
		t.Error("the log does not say it")
	}
}

// A history in memory loses its messages one after the other. That is one word, until
// nothing is missing any more.
func TestMoreGoesMissing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	now := time.Now()
	first, second := message("alice", "1", now.Add(-20*time.Minute)), message("alice", "2", now.Add(-10*time.Minute))
	w.save(state{Places: map[string]*place{"alice": {Place: mail.Place{Floor: now.Add(-time.Hour), Known: map[string]time.Time{first.ID: first.Time, second.ID: second.Time}}}}})
	s := w.byHand()
	words := 0
	for i, history := range [][]mail.Mail{{second}, {}, {first}, {first, second}} {
		w.room.history = history
		s.all(i%2 == 0)
		s.page()
		s.page()
		words += len(s.store.Outbox)
		s.store.Outbox = nil // it was sent
	}
	if words != 1 || s.store.Last != 0 {
		t.Errorf("%d words, and %d questions", words, s.store.Last)
	}
}
