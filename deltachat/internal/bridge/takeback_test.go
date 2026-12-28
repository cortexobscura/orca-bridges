package bridge

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
)

// erase is the owner who deletes messages for everyone, and rewrite the one who
// edits a message. The bridge hears of neither.
func (d *database) erase(ids ...uint32) {
	d.list = slices.DeleteFunc(d.list, func(id uint32) bool { return slices.Contains(ids, id) })
	for _, id := range ids {
		delete(d.messages, id)
	}
}

func (d *database) rewrite(id uint32, text string) {
	m := d.messages[id]
	m.Text, m.IsEdited = text, true
	d.messages[id] = m
}

// idle is core after it has read the relay.
func (x *fixture) idle() { x.current().events <- deltachat.Event{Kind: deltachat.ImapInboxIdle} }

// An order that waits behind a question or an outage can be taken back.
func TestTakenBack(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]func(d *database, id uint32){
		"deleted": func(d *database, id uint32) { d.erase(id) },
		"edited":  func(d *database, id uint32) { d.rewrite(id, "do not deploy") },
	} {
		for _, wait := range []string{"question", "outage", "restart"} {
			t.Run(name+" "+wait, func(t *testing.T) {
				t.Parallel()
				talk(t, func(t *testing.T, x *fixture) {
					want := [][]string{{"hello"}}
					if x.orca.offline = wait != "question"; x.orca.offline {
						want = nil
					}
					var id uint32
					write := func() {
						x.orca.reply = nil
						if wait == "question" {
							x.says("hello")
							nap(10 * time.Second)
						}
						x.says("before")
						nap(10 * time.Second)
						id = x.says("deploy production")
						nap(10 * time.Second)
						x.says("after")
						nap(10 * time.Second)
					}
					end := func() {
						if wait == "question" {
							x.orca.answer(x.orca.questions[0], "done")
						}
						x.orca.change(func() { x.orca.offline = false })
						nap(time.Minute)
					}
					if wait == "restart" {
						x.ok(t, write)
						x.change(func(d *database) { back(d, id) })
						x.ok(t, end)
					} else {
						x.ok(t, func() {
							write()
							x.change(func(d *database) { back(d, id) })
							nap(time.Minute)
							end()
						})
					}
					equal(t, "the questions", x.questions(t), append(want, []string{"before", "after"}))
					equal(t, "the number of words", strings.Count(strings.Join(x.phone(), "\n"), sayTakenBack), 1)
					if log := x.log.String(); !strings.Contains(log, "changed or deleted") || strings.Contains(log, "deploy") {
						t.Errorf("the log is %s", log)
					}
					if s := x.saved(t); len(s.Queue) != 0 || s.Outage != nil {
						t.Errorf("the state is %+v", s)
					}
				})
			})
		}
	}
}

// What was written within seconds is one thought. The word answers a part that is
// still there. When nothing is left, nothing goes to the bot, and the outage ends.
func TestTakenBackThought(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.orca.offline = true
		x.db.relay = "away" // so the word stays in the outbox
		x.ok(t, func() {
			first := x.says("deploy")
			nap(2 * time.Second)
			second := x.says("but only to staging")
			nap(time.Minute)
			x.change(func(d *database) { d.erase(second) })
			x.orca.change(func() { x.orca.offline = false })
			nap(time.Minute)
			s := x.saved(t)
			equal(t, "the number of questions", len(x.questions(t)), 0)
			if len(s.Outbox) != 1 || s.Outbox[0].Text != sayTakenBack || s.Outbox[0].Reply != first || s.Outage != nil {
				t.Errorf("the state is %+v", s)
			}
			x.says("next")
			nap(time.Minute)
		})
		equal(t, "the questions", x.questions(t), [][]string{{"next"}})
	})
}

// The owner deletes an order while the bridge is down or the machine sleeps.
// Core hears of it only when it has read the relay again.
func TestTakenBackWhileAway(t *testing.T) {
	t.Parallel()
	for name, hears := range map[string]bool{"core hears of it": true, "no network": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			talk(t, func(t *testing.T, x *fixture) {
				x.orca.offline = true
				var id uint32
				x.ok(t, func() {
					id = x.says("deploy production")
					nap(10 * time.Second)
				})
				x.orca.offline = false
				x.fail()["StartIO"] = errDead // no word that the relay was read
				var asleep time.Duration
				err := x.running(t, func(b *Bridge) {
					now := b.now
					b.now = func() time.Time {
						x.db.mu.Lock()
						defer x.db.mu.Unlock()
						return now().Add(asleep)
					}
				}, func() {
					nap(50 * time.Second)
					equal(t, "the questions before the relay was read", len(x.questions(t)), 0)
					if !hears {
						nap(20 * time.Second)
						equal(t, "the questions", x.questions(t), [][]string{{"deploy production"}})
						return
					}
					x.change(func(d *database) { d.erase(id) })
					x.idle()
					nap(20 * time.Second)
					equal(t, "the questions", len(x.questions(t)), 0)

					// The same for a sleep.
					x.orca.change(func() { x.orca.offline = true })
					id = x.says("deploy again")
					nap(20 * time.Second)
					x.orca.change(func() { x.orca.offline = false })
					x.change(func(*database) { asleep += time.Hour })
					nap(30 * time.Second)
					x.change(func(d *database) { d.erase(id) })
					x.idle()
					nap(20 * time.Second)
					equal(t, "the questions after a sleep", len(x.questions(t)), 0)
				})
				if err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// A message that cannot be read again is never sent unchecked.
func TestRereadFails(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(d *database, id uint32)
		repair bool
		word   bool
		want   [][]string
	}{
		"for a moment":  {func(d *database, id uint32) { d.broken[id] = rpc("disk I/O error") }, true, false, [][]string{{"one", "two"}}},
		"for 4 minutes": {func(d *database, id uint32) { d.broken[id] = rpc("database is locked") }, true, false, [][]string{{"one", "two"}}},
		"for good":      {func(d *database, id uint32) { d.broken[id] = rpc("bad row") }, false, true, [][]string{{"two"}}},
		"too long":      {func(d *database, id uint32) { d.broken[id] = errLong }, false, true, [][]string{{"two"}}},
		"core hangs":    {func(d *database, _ uint32) { d.hang = "Message" }, true, false, [][]string{{"one", "two"}}},
		"another id": {func(d *database, id uint32) {
			m := d.messages[id]
			m.Text, m.Timestamp = "new", m.Timestamp+1
			d.messages[id] = m
		}, true, true, [][]string{{"two"}}},
		"download ends": {func(d *database, id uint32) { m := d.messages[id]; m.Text = "one, all of it"; d.messages[id] = m }, true, false, [][]string{{"one", "two"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			talk(t, func(t *testing.T, x *fixture) {
				x.orca.offline = true
				x.ok(t, func() {
					id := x.says("one")
					nap(10 * time.Second)
					x.says("two")
					nap(10 * time.Second)
					x.change(func(d *database) { c.change(d, id) })
					x.orca.change(func() { x.orca.offline = false })
					nap(2 * time.Second)
					if name == "for 4 minutes" {
						nap(4 * time.Minute)
						equal(t, "the questions before", len(x.questions(t)), 0)
					}
					if c.repair {
						x.change(func(d *database) { d.hang = ""; clear(d.broken) })
					}
					nap(10 * time.Minute)
				})
				equal(t, "the questions", x.questions(t), c.want)
				equal(t, "the word", slices.Contains(x.phone(), sayTakenBack), c.word)
			})
		})
	}
}

// The machine sleeps while the bridge asks Orca and core. What core said before
// the sleep counts no more.
func TestTakenBackInASleepDuringAsk(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"before orca CheckTerminal", "before Message"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			talk(t, func(t *testing.T, x *fixture) {
				var asleep time.Duration
				armed := false
				sleep := func(point string) {
					x.change(func(*database) {
						if armed && point == at {
							armed = false
							asleep += 8 * time.Hour
						}
					})
				}
				x.orca.at, x.db.at = sleep, sleep
				var id uint32
				err := x.running(t, func(b *Bridge) {
					now := b.now
					b.now = func() time.Time {
						x.db.mu.Lock()
						defer x.db.mu.Unlock()
						return now().Add(asleep)
					}
				}, func() {
					nap(5 * time.Second)
					id = x.says("deploy production")
					nap(2 * time.Second)
					x.change(func(*database) { armed = true })
					nap(8 * time.Second)
					equal(t, "the machine will sleep", armed, false)
					x.change(func(d *database) { d.erase(id) })
					x.idle()
					nap(time.Minute)
				})
				if err != nil {
					t.Error(err)
				}
				equal(t, "the questions", len(x.questions(t)), 0)
				equal(t, "the word", slices.Contains(x.phone(), sayTakenBack), true)
			})
		})
	}
}

// An owner who writes without a pause does not hold the send, and still nothing
// goes to the bot unchecked.
func TestNoPauseWhileOrcaIsSlow(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.orca.at = func(point string) {
			if point == "before orca Chats" {
				time.Sleep(4 * time.Second)
			}
		}
		x.ok(t, func() {
			var want []string
			for n := range 60 {
				want = append(want, fmt.Sprint("m", n))
				x.says(want[n])
				nap(2 * time.Second)
				if n == 12 { // 26 seconds
					equal(t, "the number of questions", len(x.questions(t)), 1)
				}
			}
			nap(time.Minute)
			equal(t, "all messages", slices.Concat(x.questions(t)...), want)
		})
	})
}

// Core refuses to read a message, then Orca is away, and then core still refuses
// for a moment. Only refusals in a row count, and while Orca is away nobody looks.
// So the message is not gone.
func TestRefusalsWithOrcaAwayBetween(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		away := func(is bool) { x.orca.change(func() { x.orca.offline = is }) }
		x.orca.offline = true
		x.ok(t, func() {
			id := x.says("one")
			nap(10 * time.Second)
			x.change(func(d *database) { d.broken[id] = rpc("database is locked") })
			away(false)
			nap(time.Minute)
			if !strings.Contains(x.log.String(), "could not be read again") {
				t.Error("core did not refuse")
			}
			away(true)
			nap(refusedFor + time.Minute)
			away(false)
			nap(time.Minute)
			equal(t, "the number of questions while core refuses", len(x.questions(t)), 0)
			x.change(func(d *database) { clear(d.broken) })
			nap(time.Minute)
		})
		equal(t, "the questions", x.questions(t), [][]string{{"one"}})
		equal(t, "the word", slices.Contains(x.phone(), sayTakenBack), false)
	})
}
