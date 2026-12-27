package bridge

import (
	"slices"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

func (x *fixture) has(id uint32) (there bool) {
	x.change(func(d *database) { there = slices.Contains(d.list, id) })
	return there
}

// A message disappears after the bot has it, and never while it waits.
func TestDisappearingMessages(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.db.timer = time.Minute
		x.ok(t, func() {
			first := x.says("hello")
			nap(3 * time.Minute)
			equal(t, "the message is there", x.has(first), false)
			x.orca.change(func() { x.orca.offline = true })
			second := x.says("wait")
			nap(time.Hour)
			equal(t, "the waiting message is there", x.has(second), true)
			x.orca.change(func() { x.orca.offline = false })
			nap(3 * time.Minute)
			equal(t, "the message is there after it was sent", x.has(second), false)
		})
		// The ones that an older version took disappear too.
		old := x.write(deltachat.Message{Text: "old"}, false)
		x.edit(t, func(s *state) { s.handle(old, x.db.messages[old].Timestamp) })
		x.ok(t, func() { nap(3 * time.Minute) })
		equal(t, "the old message is there", x.has(old), false)
		equal(t, "the questions", x.questions(t), [][]string{{"hello"}, {"wait"}})
		equal(t, "the taken back word", slices.Contains(x.phone(), sayTakenBack), false)
	})
}

// A question on its way to Orca can come back to the queue.
func TestNoTimerDuringTheSend(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.db.timer = time.Minute
		x.orca.fail["Send"] = offline()
		x.orca.at = func(point string) {
			if point == "before orca Send" {
				time.Sleep(50 * time.Second)
			}
		}
		x.ok(t, func() {
			x.says("hello")
			nap(10 * time.Minute)
			x.orca.change(func() { delete(x.orca.fail, "Send") })
			nap(3 * time.Minute)
		})
		equal(t, "the questions", x.questions(t), [][]string{{"hello"}})
	})
}

// A message can come just before the call that starts the timers. When its timer
// ends while it waits, the owner did not delete it, and the bot gets it.
func TestTimerThatStartsTooSoon(t *testing.T) {
	t.Parallel()
	for name, deleted := range map[string]bool{"expired": false, "deleted": true, "deleted, and the time of the timer is over": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			talk(t, func(t *testing.T, x *fixture) {
				x.db.timer = 5 * time.Minute
				var id uint32
				x.db.at = func(point string) {
					if point == "before Notice" && id == 0 {
						id = x.write(deltachat.Message{Text: "hello"}, false)
						x.orca.change(func() { x.orca.offline = true })
					}
				}
				x.ok(t, func() {
					nap(2 * time.Minute)
					if s := x.saved(t); len(s.Queue) != 1 || s.Queue[0].Expires == 0 {
						t.Errorf("the queue is %+v", s.Queue)
					}
					if deleted {
						x.change(func(d *database) { d.erase(id) })
						if name != "deleted" {
							nap(20 * time.Minute)
						}
					} else {
						nap(10 * time.Minute)
						equal(t, "the message is there", x.has(id), false)
					}
				})
				x.orca.offline = false
				want := [][]string{{"hello"}}
				if deleted {
					want = nil
				}
				x.ok(t, func() { nap(time.Minute) })
				equal(t, "the questions", x.questions(t), want)
				equal(t, "the word", slices.Contains(x.phone(), sayTakenBack), deleted)
			})
		})
	}
}

// An error stops nothing, and the next message tries it again.
func TestTimersThatDoNotStart(t *testing.T) {
	t.Parallel()
	talk(t, func(t *testing.T, x *fixture) {
		x.db.timer = time.Minute
		x.ok(t, func() {
			nap(time.Minute)
			x.change(func(*database) { x.fail()["Notice"] = rpc("disk I/O error") })
			first := x.says("one")
			nap(5 * time.Minute)
			equal(t, "the message is there", x.has(first), true)
			x.says("two")
			nap(5 * time.Minute)
			equal(t, "the message is there later", x.has(first), false)
		})
		equal(t, "the questions", x.questions(t), [][]string{{"one"}, {"two"}})
	})
}
