package bridge

import (
	"context"
	"fmt"
	"strings"
	"sync"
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
	end func()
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
	s := &steps{b, w, w.t.Context(), sync.OnceFunc(func() {
		close(b.dead) // for the calls whose result nobody wants
		b.calls.Wait()
		b.store.close()
	})}
	w.t.Cleanup(s.end)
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
				s.pending--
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
	s.store.say(route{Owner: "alice"}, count+1, strings.Repeat("x", maxAnswer))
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

// fullPlace is an owner with as many known messages as there can be, and a history that
// was away for some time. The first known message, K, is there again, with some that the
// bridge never saw. at says when these were, in milliseconds after K.
func fullPlace(w *world, at ...int) (want string) { return somePlace(w, maxKnown, at...) }

// somePlace is the same with another number of known messages.
func somePlace(w *world, count int, at ...int) (want string) {
	start := time.Now().Add(-43 * time.Minute)
	k := message("alice", "K", start)
	known := map[string]time.Time{k.ID: k.Time}
	w.room.history = []mail.Mail{k}
	var texts []string
	for i, ms := range at {
		m := message("alice", "new"+fmt.Sprint(i), start.Add(time.Duration(ms)*time.Millisecond))
		w.room.history = append(w.room.history, m)
		texts = append(texts, m.Text)
	}
	for i := range count - 1 {
		m := message("alice", fmt.Sprint(i), start.Add(20*time.Minute+time.Duration(i)*time.Millisecond))
		w.room.history = append(w.room.history, m)
		known[m.ID] = m.Time
	}
	w.save(state{Places: map[string]*place{"alice": {Place: mail.Place{Floor: start.Add(-time.Minute), Known: known}, Told: map[string]bool{k.ID: true}}}})
	return strings.Join(texts, " / ")
}

// readAll reads the history with both owners to the end.
func (s *steps) readAll() {
	s.w.t.Helper()
	for n := 0; len(s.in.due) > 0; n++ {
		if s.page(); n > 3*maxKnown {
			s.w.t.Fatal("no end")
		}
		s.wantBound()
	}
}

func (s *steps) wantBound() {
	s.w.t.Helper()
	if n := len(s.place("alice").Known); n > maxLive+10 {
		s.w.t.Fatalf("%d are known", n)
	}
}

// When too many messages are known, the place does not go over one that was not handled.
func TestAFullPlaceLosesNothing(t *testing.T) {
	for name, at := range map[string][]int{
		"two":                         {60_000, 120_000},
		"one time":                    {60_000, 60_000, 60_000, 60_000, 60_000},
		"one time, and that of K":     {0, 0, 0, 1, 1, 1, 2, 2},
		"each millisecond after K":    {1, 2, 3, 4, 5, 6, 7},
		"one time after another time": {5, 6, 6, 6, 6, 6, 7},
	} {
		for page := 2; page <= 5; page++ {
			for _, how := range []string{"alone", "with a live one", "with another start"} {
				t.Run(fmt.Sprint(name, ", ", page, " in a page, ", how), func(t *testing.T) {
					t.Parallel()
					w := newWorld(t)
					want := fullPlace(w, at...)
					w.room.page = page
					s := w.byHand()
					apply := s.result(s.read)
					if how == "with a live one" {
						w.room.set(func() {
							live := message("alice", "live", time.Now())
							w.room.history = append(w.room.history, live)
							w.room.tell(chat.Event{Mail: &live})
						})
						want += " / live"
					}
					apply()
					if how == "with another start" {
						for range 2 { // after the first page, and after the second
							s.end()
							s = w.byHand()
							s.page()
						}
					}
					w.room.set(func() { w.room.page = 500 })
					s.readAll()
					s.all(false) // a live one can need another read
					s.readAll()
					s.wantQueue(want)
				})
			}
		}
	}
}

// The live messages go over the soft limit, and wait like others. What the bridge never
// saw goes before them when the history is there again.
func TestAFullPlaceWithNoRead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	fullPlace(w, 60_000)
	w.room.page = 500
	w.room.read = func(string) error { return chat.ErrRefused }
	s := w.byHand()
	var want []string
	for i := range 20 {
		s.live(fmt.Sprint("live", i), i, true)
		if len(s.in.due) > 0 {
			s.page()
		}
		want = append(want, fmt.Sprint("live", i))
	}
	if got := strings.ReplaceAll(s.queue(), "*", ""); got != strings.Join(want, " / ") {
		t.Errorf("the queue is %q", got)
	}
	w.room.read = nil
	s.all(false)
	s.readAll()
	s.wantQueue(strings.Join(append([]string{"new0"}, want...), " / "))
	if !strings.Contains(w.log.String(), "the oldest are forgotten") {
		t.Error("the log does not say what is given up")
	}
}

// live is a new message of alice, some milliseconds from now. The history can be late.
func (s *steps) live(text string, ms int, stored bool) mail.Mail {
	s.w.t.Helper()
	m := message("alice", text, s.room.Now().Add(time.Duration(ms)*time.Millisecond))
	if stored {
		s.w.room.history = append(s.w.room.history, m)
	}
	s.w.room.event(chat.Event{Mail: &m})
	s.must(s.hear())
	return m
}

// The history can have a live message later than others. It is not lost then, it runs
// one time, and it goes first, with any number of known messages.
func TestALateHistoryAtAFullPlace(t *testing.T) {
	for _, count := range []int{maxKnown - 1, maxKnown, maxKnown + 1} {
		for _, lag := range []time.Duration{time.Second, 170 * time.Second} {
			t.Run(fmt.Sprint(count, " known, late by ", lag), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
				somePlace(w, count)
				w.room.page = 500
				s := w.byHand()
				// The known ones are all from the last minute before the first new one.
				s.readAll()
				a := s.live("A", 0, false)
				s.all(false)
				s.readAll()
				w.room.ahead = lag / 2
				s.all(false)
				s.readAll()
				w.room.ahead = lag
				b := s.live("B", 0, true)
				s.all(false)
				s.readAll()
				s.wantQueue("A / B")
				w.room.history = append(w.room.history[:len(w.room.history)-1], a, b)
				s.end()
				s = w.byHand()
				s.live("C", 0, true)
				s.readAll()
				s.all(false)
				s.readAll()
				s.wantQueue("A / B / C")
				if s.store.Last != 3 {
					t.Errorf("%d questions", s.store.Last)
				}
			})
		}
	}
}

// The live messages have a limit too. Those over it come from the history, one time and
// in order, and the owner hears of it one time.
func TestTheLimitOfLiveMessages(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	somePlace(w, maxLive-5, 60_000)
	w.room.page = 500
	w.room.read = func(string) error { return chat.ErrRefused }
	s := w.byHand()
	want := []string{"new0"}
	words := 0
	for i := range 20 {
		if i == 12 { // it holds also after another start
			s.end()
			s = w.byHand()
		}
		s.live(fmt.Sprint("live", i), i, true)
		if n := len(s.place("alice").Known); n > maxLive {
			t.Fatalf("%d are known", n)
		}
		want = append(want, fmt.Sprint("live", i))
		for _, a := range s.store.Outbox {
			if a.Text == sayFull && a.Owner == "alice" {
				words++
			}
		}
		s.store.Outbox = nil // it was sent
	}
	if n := len(s.store.Queue); n != 5 || words != 1 {
		t.Errorf("%d questions, and %d words", n, words)
	}
	if !s.in.lost || !s.in.behind {
		t.Error("nobody asks the history for those that were not taken")
	}
	if n := strings.Count(w.log.String(), "too many messages are known, so new ones wait"); n != 1 {
		t.Errorf("%d lines in the log", n)
	}
	w.room.read = nil
	s.all(false)
	s.readAll()
	s.wantQueue(strings.Join(want, " / "))
	if p := s.place("alice"); p.Full || len(p.Known) > maxKnown {
		t.Errorf("%d are known, and full is %v", len(p.Known), p.Full)
	}
}

// Many messages can have the same time, more than a page has. They go over the soft
// limit for one read, and none is lost, also with another start in the middle.
func TestManyOfOneTimeAtAFullPlace(t *testing.T) {
	const same = 120
	for _, again := range []bool{false, true} {
		t.Run(fmt.Sprint("another start: ", again), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			at := make([]int, same)
			for i := range at {
				at[i] = 60_000
			}
			fullPlace(w, at...)
			w.room.page = 50
			s := w.byHand()
			s.page()
			s.page()
			if again {
				s.end()
				s = w.byHand()
			}
			s.readAll()
			if s.store.Last != same || len(s.store.Queue) != maxQueue || s.store.Queue[maxQueue-1].Text != "new99" {
				t.Errorf("%d questions, and the queue is %s", s.store.Last, s.queue())
			}
			if n := len(s.place("alice").Known); n > maxKnown {
				t.Errorf("%d are known after the read", n)
			}
		})
	}
}

// With no history, no read can bring a message later. So each live one is taken.
func TestAFullPlaceWithNoHistory(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.room.info.History = chat.NoHistory
	fullPlace(w)
	s := w.byHand()
	for i := range 20 {
		w.room.event(chat.Event{Mail: new(message("alice", fmt.Sprint("live", i), time.Now()))})
		s.must(s.hear())
		s.wantBound()
	}
	if n := len(s.store.Queue); n != 20 {
		t.Errorf("%d questions", n)
	}
}

// A missing message that is forgotten for its number is a hole too.
func TestAFullPlaceTellsOfAHole(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	fullPlace(w, 60_000)
	w.room.history = w.room.history[1:] // K is not there
	s := w.byHand()
	w.room.page = 500
	clear(s.place("alice").Told)
	s.readAll()
	if all := s.store.Outbox; len(all) != 1 || all[0].Text != sayHole {
		t.Errorf("the owner hears %+v", all)
	}
	// What is forgotten does not hold the place any more.
	if p := s.place("alice"); p.Floor.Before(w.room.history[len(w.room.history)-1].Time.Add(-mail.Overlap)) {
		t.Errorf("the place stays at %v", p.Floor)
	}
}

// A question can get too old while the bridge looks for the bot.
func TestTooOldBeforeTheSend(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{Last: 2, Queue: []question{{N: 1, Owner: "alice", Text: "old", At: time.Now()}, {N: 2, Owner: "bob", Text: "new", At: time.Now()}}})
	s := w.byHand()
	for _, want := range []string{"new", ""} {
		apply := s.result(func(ctx context.Context) error { s.ask(ctx); return nil })
		s.store.Queue[0].At = time.Now().Add(-queueAge - time.Second)
		apply()
		open := ""
		if s.store.Open != nil {
			open = s.store.Open.Text
			s.must((<-s.results)())
			s.pending--
			s.store.Queue, s.store.Open = append(s.store.Queue, *s.store.Open), nil
		}
		if open != want {
			t.Errorf("%q goes to the bot, and not %q", open, want)
		}
	}
	if n := len(s.store.Outbox); n != 2 || s.store.Outbox[0].Text != sayOld {
		t.Errorf("the owners hear %+v", s.store.Outbox)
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
