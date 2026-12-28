package bridge

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
)

func texts(queue []message) []string {
	var all []string
	for _, m := range queue {
		all = append(all, m.Text)
	}
	return all
}

func equal(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

// bubble runs a test with a fake clock and a paired fixture.
func bubble(t *testing.T, f func(t *testing.T, x *fixture)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { f(t, paired(t)) })
}

func (x *fixture) ok(t *testing.T, f func()) {
	t.Helper()
	if err := x.running(t, nil, f); err != nil {
		t.Errorf("the bridge ended with %v", err)
	}
}

func rpc(text string) error {
	return fmt.Errorf("call: %w", &deltachat.RPCError{Code: -1, Message: text})
}

func TestInbox(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.write(deltachat.Message{Text: "while it was down"}, false)
		var file, other uint32
		x.ok(t, func() {
			nap(time.Second)
			equal(t, "the queue after the start", texts(x.saved(t).Queue), []string{"while it was down"})
			x.write(deltachat.Message{Text: "with an event"}, true)
			nap(time.Second)
			equal(t, "the queue after an event", texts(x.saved(t).Queue), []string{"while it was down", "with an event"})
			x.write(deltachat.Message{Text: "the event is lost"}, false)
			nap(lookEach + time.Second)

			// A late message gets a high id and an early place in the list.
			id := x.write(deltachat.Message{Text: "late"}, false)
			x.change(func(d *database) { d.list = slices.Insert(d.list[:len(d.list)-1], 1, id) })
			x.write(deltachat.Message{Text: " forwarded ", IsForwarded: true, Quote: &deltachat.Quote{Text: "before"}}, false)
			file = x.write(deltachat.Message{ViewType: "Image"}, false)
			x.write(deltachat.Message{ViewType: "File", Text: "read this"}, false)

			// None of these is for the bot.
			x.write(deltachat.Message{ChatID: 111, FromID: 11, IsInfo: true, Text: "timer changed"}, false)
			x.write(deltachat.Message{ChatID: 111, FromID: 12, Text: "not the owner"}, false)
			other = x.write(deltachat.Message{ChatID: 112, FromID: 12, Text: "a stranger"}, true)
			x.write(deltachat.Message{ChatID: 50, FromID: 11, Text: "the owner in a group"}, true)
			nap(lookEach + 30*time.Second)
		})
		s := x.saved(t)
		equal(t, "the queue", texts(s.Queue), []string{"while it was down", "with an event", "the event is lost", "late", "forwarded", "read this"})
		if q := s.Queue[4]; !q.Forwarded || q.Quote != "before" || q.Partial || !s.Queue[5].Partial {
			t.Errorf("the marks are wrong: %+v", s.Queue[4:])
		}
		d := x.db
		equal(t, "the phone", d.phone, []string{sayTextOnly})
		for _, q := range s.Queue {
			equal(t, "the reaction on "+q.Text, d.emoji[q.ID], received)
		}
		equal(t, "the number of reactions", len(d.emoji), len(s.Queue))
		if d.emoji[file] != "" || d.emoji[other] != "" || len(s.Outbox) != 0 {
			t.Errorf("a wrong reaction, or the outbox is not empty: %v, %v", d.emoji, s.Outbox)
		}
		if s.LastMessage.IsZero() || s.LastDelivery.IsZero() {
			t.Error("the times for the status are missing")
		}
		if !strings.Contains(x.log.String(), "contact=12") {
			t.Error("the log does not have the stranger")
		}
		x.quiet(t)
	})
}

// quiet checks that the log has no text and nothing that core said.
func (x *fixture) quiet(t *testing.T) {
	t.Helper()
	log := x.log.String()
	for _, m := range x.db.messages {
		if m.Text != "" && strings.Contains(log, m.Text) {
			t.Errorf("%q is in the log", m.Text)
		}
	}
	for _, private := range []string{"KEY11", "BOT", "relay.example.org", "AUTHTOKEN"} {
		if strings.Contains(log, private) {
			t.Errorf("%q is in the log", private)
		}
	}
}

func TestOldMessages(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		at := func(age time.Duration) int64 { return time.Now().Add(-age).Unix() }
		one := x.write(deltachat.Message{Text: "very old", Timestamp: at(25 * time.Hour)}, false)
		x.write(deltachat.Message{Text: "not too old", Timestamp: at(23 * time.Hour)}, false)
		x.ok(t, func() {
			nap(time.Minute)
			equal(t, "the phone", x.phone(), []string{sayOld})
			x.write(deltachat.Message{Text: "old 1", Timestamp: at(50 * time.Hour)}, false)
			x.write(deltachat.Message{Text: "old 2", Timestamp: at(49 * time.Hour)}, false)
			nap(time.Minute)
		})
		equal(t, "the phone", x.phone(), []string{sayOld, sayOldMore})
		equal(t, "the queue", texts(x.saved(t).Queue), []string{"not too old"})
		equal(t, "the reaction on an old one", x.db.emoji[one], "")
	})
}

// A call is a message with a text of core. It is no order.
func TestCall(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.ok(t, func() {
			id := x.write(deltachat.Message{ViewType: "Call", Text: "Incoming audio call"}, false)
			nap(time.Minute)
			// The text changes when nobody answers.
			x.change(func(d *database) { m := d.messages[id]; m.Text = "Missed call"; d.messages[id] = m })
			nap(time.Minute)
		})
		equal(t, "the queue", len(x.saved(t).Queue), 0)
		equal(t, "the phone", x.phone(), []string{sayTextOnly})
	})
}

func TestDownload(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.ok(t, func() {
			slow := x.write(deltachat.Message{Text: "half", DownloadState: "InProgress"}, true)
			never := x.write(deltachat.Message{Text: "never", DownloadState: "Failure"}, true)
			x.write(deltachat.Message{DownloadState: "Failure"}, true)
			after := x.write(deltachat.Message{Text: "after"}, true)
			nap(time.Minute)
			s := x.saved(t)
			equal(t, "the queue", texts(s.Queue), []string{"after"})
			if s.Floor >= slow {
				t.Errorf("the floor %d passed a message that waits", s.Floor)
			}
			x.change(func(d *database) {
				m := d.messages[slow]
				m.Text, m.DownloadState = "all of it", deltachat.DownloadDone
				d.messages[slow] = m
			})
			nap(time.Minute)
			equal(t, "the queue", texts(x.saved(t).Queue), []string{"after", "all of it"})
			nap(downloadTime)
			s = x.saved(t)
			equal(t, "the queue", texts(s.Queue), []string{"after", "all of it", "never"})
			equal(t, "the marks", []bool{s.Queue[0].Partial, s.Queue[1].Partial, s.Queue[2].Partial}, []bool{false, false, true})
			equal(t, "the ids", []uint32{s.Queue[0].ID, s.Queue[1].ID, s.Queue[2].ID}, []uint32{after, slow, never})
		})
		equal(t, "the phone", x.phone(), []string{sayTextOnly})
	})
}

func TestMessageThatCannotBeRead(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.ok(t, func() {
			x.change(func(d *database) {
				d.broken[d.last+1], d.broken[d.last+2], d.broken[d.last+3] = rpc("a"), rpc("b"), rpc("c")
			})
			back := x.write(deltachat.Message{Text: "readable later"}, false)
			gone := x.write(deltachat.Message{Text: "deleted"}, false)
			x.write(deltachat.Message{Text: "never readable"}, false)
			x.write(deltachat.Message{Text: "good"}, true)
			nap(time.Second)
			equal(t, "the queue", texts(x.saved(t).Queue), []string{"good"})
			x.change(func(d *database) {
				delete(d.broken, back)
				d.list = slices.DeleteFunc(d.list, func(id uint32) bool { return id == gone })
			})
			nap(5 * time.Minute)
		})
		equal(t, "the queue", texts(x.saved(t).Queue), []string{"good", "readable later"})
		equal(t, "the phone", x.phone(), []string{sayUnread})
		// After the next start it stays given up.
		x.db.broken = map[uint32]error{}
		x.ok(t, func() { nap(time.Minute) })
		equal(t, "the queue", len(x.saved(t).Queue), 2)
	})
}

// errLong is the error of the client for a message over its limit.
var errLong = fmt.Errorf("get_message: %w: it has more than 16 MB", deltachat.ErrAnswer)

// After a crash in a send, the bridge looks for its own message in the chat. A message of
// the owner that is too long does not stop the answers then.
func TestLongMessageAfterACrash(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.edit(t, func(s *state) {
			s.enqueue(0, time.Now(), "answer")
			s.Outbox[0].Tried, s.Outbox[0].Above = true, x.db.last
		})
		x.db.broken[x.write(deltachat.Message{Text: "far too long"}, false)] = errLong
		x.ok(t, func() { nap(10 * time.Minute) })
		if n := len(x.saved(t).Outbox); n != 0 || !slices.Contains(x.phone(), "answer") {
			t.Errorf("%d wait, and the phone has %q", n, x.phone())
		}
	})
}

// A message of which each read is too slow must not hold back the others.
func TestReadWithNoAnswer(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.db.broken[21] = fmt.Errorf("get_message: %w", errDeadline)
		x.write(deltachat.Message{Text: "too long"}, false)
		x.write(deltachat.Message{Text: "good"}, false)
		x.ok(t, func() { nap(5 * time.Minute) })
		equal(t, "the queue", texts(x.saved(t).Queue), []string{"good"})
		equal(t, "the phone", x.phone(), []string{sayUnread})
	})
}

// After a power cut core has forgotten its last messages, and gives their ids to
// new ones.
func TestIDsAfterAPowerCut(t *testing.T) {
	t.Parallel()
	for name, event := range map[string]bool{"after a start": false, "after an event": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(t *testing.T, x *fixture) {
				x.write(deltachat.Message{Text: "one"}, false)
				// The id between them belongs to another chat.
				x.write(deltachat.Message{ChatID: 112, FromID: 12, Text: "stranger"}, false)
				x.write(deltachat.Message{Text: "two"}, false)
				cut := func(d *database) {
					d.list, d.last = d.list[:2], d.last-2
				}
				write := func() {
					nap(5 * time.Second)
					x.write(deltachat.Message{Text: "three"}, false)
					x.write(deltachat.Message{Text: "four"}, event)
				}
				x.ok(t, func() {
					nap(time.Minute)
					if event {
						x.change(cut)
						write()
						nap(time.Second)
						equal(t, "the queue", texts(x.saved(t).Queue), []string{"one", "two", "three", "four"})
					}
				})
				if !event {
					x.change(cut)
					write()
					x.ok(t, func() { nap(time.Second) })
				}
				equal(t, "the queue", texts(x.saved(t).Queue), []string{"one", "two", "three", "four"})
				// An edit changes the text but not the time.
				x.change(func(d *database) {
					m := d.messages[21]
					m.Text = "edited"
					d.messages[21] = m
				})
				x.ok(t, func() { nap(time.Minute) })
				equal(t, "the queue after an edit", texts(x.saved(t).Queue), []string{"one", "two", "three", "four"})
			})
		})
	}
}

func TestFloor(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		first := x.write(deltachat.Message{Text: "waits", DownloadState: "InProgress"}, false)
		for range 3 * keepHandled {
			x.write(deltachat.Message{ChatID: 111, FromID: deltachat.SelfID, Text: "own"}, false)
		}
		x.ok(t, func() {
			nap(time.Minute)
			if s := x.saved(t); s.Floor != 20 || len(s.Handled) != 3*keepHandled {
				t.Errorf("the floor is %d with %d messages above it", s.Floor, len(s.Handled))
			}
			x.change(func(d *database) {
				m := d.messages[first]
				m.DownloadState = deltachat.DownloadDone
				d.messages[first] = m
			})
			nap(time.Minute)
		})
		s := x.saved(t)
		// The reaction made no message.
		if want := first + 3*keepHandled - keepHandled; s.Floor != want || len(s.Handled) != keepHandled || len(s.Queue) != 1 {
			t.Errorf("the floor is %d, not %d, with %d messages above it", s.Floor, want, len(s.Handled))
		}
	})
}

// The bridge stops at each save and at each side of each call to core, one
// after the other. Core loses its jobs each time. No message of the owner may be
// lost or taken two times, and no answer may be lost or arrive two times.
func TestCrashAtEachStep(t *testing.T) {
	t.Parallel()
	for _, relay := range []string{"", "away"} {
		steps := crashAt(t, relay, 0) // it counts them, and never crashes
		for _, p := range []string{"before a save", "after a save", "before Send", "after Send", "before MessageIDs", "before Message", "after React"} {
			if !slices.Contains(steps, p) {
				t.Errorf("no crash comes %s", p)
			}
		}
		for n, step := range steps {
			t.Run(fmt.Sprintf("relay %s/%d %s", relay, n+1, step), func(t *testing.T) {
				t.Parallel()
				crashAt(t, relay, n+1)
			})
		}
	}
}

// crashAt runs the bridge with a crash at step n, and then again with none. It
// returns the steps of the first run.
func crashAt(t *testing.T, relay string, n int) (steps []string) {
	bubble(t, func(t *testing.T, x *fixture) {
		// Core takes such a character out.
		x.db.strip = func(s string) string { return strings.ReplaceAll(s, "\u202e", "") }
		x.db.relay = relay
		x.write(deltachat.Message{Text: "one"}, false)
		x.write(deltachat.Message{Text: "two"}, false)
		x.edit(t, func(s *state) { s.enqueue(20, time.Now(), "a\u202enswer", "same", "same") })

		steps = x.crash(t, n)
		x.change(func(d *database) { d.relay = "" })
		x.ok(t, func() { nap(2 * time.Minute) })

		s := x.saved(t)
		equal(t, "the queue", texts(s.Queue), []string{"one", "two"})
		equal(t, "the phone", x.phone(), []string{"answer", "same", "same"})
		equal(t, "the messages of core", len(x.db.list), 6)
		equal(t, "the outbox", len(s.Outbox), 0)
	})
	return steps
}

// crash runs the bridge for two minutes, with a crash at step n: nothing is
// saved after it. It returns the steps.
func (x *fixture) crash(t *testing.T, n int) (steps []string) {
	t.Helper()
	crashed := false
	at := func(point string) error { // with the mutex of the database
		if steps = append(steps, point); len(steps) == n {
			crashed = true
			x.stop()
		}
		if crashed {
			return errCrash
		}
		return nil
	}
	hook := func(point string) { x.change(func(*database) { _ = at(point) }) }
	x.db.at, x.orca.at = hook, hook
	err := x.running(t, func(b *Bridge) {
		save := b.save
		b.save = func(s state) (err error) {
			x.change(func(*database) {
				if err = at("before a save"); err == nil {
					if err = save(s); err == nil {
						err = at("after a save")
					}
				}
			})
			return err
		}
	}, func() { nap(2 * time.Minute) })
	if err != nil && !errors.Is(err, errCrash) {
		t.Fatal(err)
	}
	x.db.at, x.orca.at = nil, nil
	return steps
}

// send_msg gives no answer in time, and core finishes it later or never.
func TestSendWithNoAnswer(t *testing.T) {
	t.Parallel()
	for name, finishes := range map[string]bool{"core has it": true, "core does not have it": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(t *testing.T, x *fixture) {
				x.edit(t, func(s *state) { s.enqueue(20, time.Now(), "answer") })
				x.db.hang = "Send"
				x.ok(t, func() {
					first := x.current()
					nap(20 * time.Second)
					x.change(func(d *database) {
						d.hang = ""
						if finishes {
							d.add(deltachat.Message{ChatID: 111, FromID: deltachat.SelfID, Text: "answer", State: deltachat.StatePending})
						}
					})
					nap(2 * time.Minute)
					if x.current() == first {
						t.Error("core was not replaced")
					}
				})
				equal(t, "the phone", x.phone(), []string{"answer"})
				equal(t, "the messages of core", len(x.db.list), 2)
			})
		})
	}
}

// Core kept the message but has no job for it, and tells nobody.
func TestWaitingMessageAfterAStart(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.db.relay = "away"
		x.edit(t, func(s *state) { s.enqueue(0, time.Now(), "answer") })
		count := func() int {
			n := 0
			x.change(func(d *database) {
				for _, c := range d.calls {
					if c == "Resend" {
						n++
					}
				}
			})
			return n
		}
		x.ok(t, func() { nap(10 * time.Minute) })
		equal(t, "resends in the run that sent it", count(), 0)
		for start := 1; start <= 2; start++ {
			x.ok(t, func() { nap(10 * time.Minute) })
			equal(t, "resends after more starts", count(), start)
		}
		x.ok(t, func() {
			nap(time.Minute)
			x.current().Kill() // a new core is a new start too
			nap(time.Minute)
			equal(t, "resends after the end of core", count(), 4)
			x.change(func(d *database) { d.relay = ""; d.work() })
			nap(time.Minute)
		})
		equal(t, "the phone", x.phone(), []string{"answer"})
		equal(t, "the outbox", len(x.saved(t).Outbox), 0)
	})
}

func TestMessageThatCoreGaveUp(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]time.Duration{"the relay comes back": 5 * time.Hour, "it never does": 1000 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(t *testing.T, x *fixture) {
				x.db.relay = "errors"
				x.edit(t, func(s *state) { s.enqueue(0, time.Now(), "answer", "next") })
				begin := time.Now()
				// A restart must not begin the day again.
				for time.Since(begin) < 26*time.Hour {
					x.ok(t, func() {
						nap(2 * time.Hour)
						if time.Since(begin) > back {
							x.change(func(d *database) { d.relay = "" })
						}
					})
				}
				s, d := x.saved(t), x.db
				resends := 0
				for _, c := range d.calls {
					if c == "Resend" {
						resends++
					}
				}
				equal(t, "the outbox", len(s.Outbox), 0)
				if back < 24*time.Hour {
					equal(t, "the phone", d.phone, []string{"answer", "next"})
					equal(t, "given up", s.GivenUp, 0)
					return
				}
				equal(t, "given up", s.GivenUp, 2)
				if resends < 2*40 || resends > 2*48 {
					t.Errorf("%d resends in a day", resends)
				}
				x.out.Reset()
				if _, err := x.Status(t.Context(), &x.out); err != nil || !strings.Contains(x.out.String(), "2 for the owner that could not be delivered") {
					t.Errorf("the status is %v, %s", err, x.out.String())
				}
			})
		})
	}
}

// relayLines counts the warnings about the relay, the lines that it takes
// messages again, and the lines that nothing waits any more.
func (x *fixture) relayLines() (n [3]int) {
	for i, line := range []string{"the relay does not take it", "the relay takes messages again", "no message waits in core any more"} {
		n[i] = strings.Count(x.log.String(), line)
	}
	return n
}

// sleeps moves the clock of a bridge forward by asleep, which the mutex of the
// database guards.
func (x *fixture) sleeps(asleep *time.Duration) func(*Bridge) {
	return func(b *Bridge) {
		now := b.now
		b.now = func() time.Time {
			x.db.mu.Lock()
			defer x.db.mu.Unlock()
			return now().Add(*asleep)
		}
	}
}

// Core was away and not the relay, so the log must not blame the relay.
func TestNoWarningWhileCoreIsDown(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		down, start := false, x.start
		x.start = func(binary, accounts string) (Core, error) {
			c, err := start(binary, accounts)
			x.db.mu.Lock()
			dead := down
			x.db.mu.Unlock()
			if dead {
				c.Kill()
			}
			return c, err
		}
		x.db.relay = "away"
		x.edit(t, func(s *state) { s.enqueue(0, time.Now(), "answer") })
		x.ok(t, func() {
			nap(time.Minute)
			x.change(func(d *database) { down, d.relay = true, "" })
			x.current().Kill()
			nap(20 * time.Minute)
			equal(t, "the phone", len(x.phone()), 0)
			x.change(func(*database) { down = false })
			nap(5 * time.Minute)
		})
		equal(t, "the phone", x.phone(), []string{"answer"})
		equal(t, "the lines", x.relayLines(), [3]int{})
	})
}

// An event wakes the bridge before the tick that finds the sleep.
func TestNoWarningAtAnEventAfterASleep(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.db.relay = "away"
		x.edit(t, func(s *state) { s.enqueue(0, time.Now(), "answer") })
		var asleep time.Duration
		if err := x.running(t, x.sleeps(&asleep), func() {
			nap(time.Minute + 100*time.Millisecond)
			x.change(func(*database) { asleep = 8 * time.Hour })
			x.write(deltachat.Message{Text: "hello"}, true)
			nap(9 * time.Minute)
			equal(t, "the queue", len(x.saved(t).Queue), 1)
			equal(t, "the lines after the sleep", x.relayLines(), [3]int{})
			nap(2 * time.Minute)
			equal(t, "the lines after 11 minutes awake", x.relayLines(), [3]int{1})
		}); err != nil {
			t.Error(err)
		}
	})
}

// The relay is still bad when the bridge gives up on the last message.
func TestLineAtAGiveUp(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.db.relay = "errors"
		x.edit(t, func(s *state) { s.enqueue(0, time.Now(), "answer") })
		x.ok(t, func() { nap(26 * time.Hour) })
		equal(t, "given up", x.saved(t).GivenUp, 1)
		equal(t, "the lines", x.relayLines(), [3]int{1, 0, 1})
	})
}

// Core says nothing about a relay that is away, so the log must.
func TestRelayThatIsAway(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		check := func(when string, warnings, ends int) {
			t.Helper()
			equal(t, "the lines "+when, x.relayLines(), [3]int{warnings, min(ends, 1), max(ends-1, 0)})
		}
		away := func(relay string) {
			x.change(func(d *database) { d.relay = relay; d.work() })
		}
		away("away")
		x.edit(t, func(s *state) { s.enqueue(0, time.Now(), "answer", "part 2") })
		made := when(time.Now())
		var asleep time.Duration
		err := x.running(t, x.sleeps(&asleep), func() {
			nap(9 * time.Minute)
			check("after 9 minutes", 0, 0)
			x.change(func(*database) { asleep = 8 * time.Hour })
			nap(9 * time.Minute)
			check("after a sleep", 0, 0)
			nap(2 * time.Minute)
			check("after 11 minutes awake", 1, 0)
			x.current().Kill()
			nap(72 * time.Hour)
			x.change(func(*database) { asleep += 8 * time.Hour })
			nap(time.Hour)
			check("after three days, a new core and a sleep", 1, 0)
		})
		if err != nil {
			t.Error(err)
		}
		x.out.Reset()
		if _, err := x.Status(t.Context(), &x.out); err != nil || !strings.Contains(x.out.String(), "2 for the owner since "+made+"\n") {
			t.Errorf("the status is %v, %s", err, x.out.String())
		}
		x.ok(t, func() {
			nap(9 * time.Minute)
			check("soon after a restart", 1, 0)
			nap(2 * time.Minute)
			check("after a restart", 2, 0)
			away("")
			nap(time.Minute)
			check("when the relay is back", 2, 1)
			nap(time.Hour)
			check("with nothing that waits", 2, 1)

			// A second fault is a new warning.
			away("away")
			x.write(deltachat.Message{ViewType: "Image"}, true) // it gets an answer of the bridge
			nap(11 * time.Minute)
			check("in the second fault", 3, 1)
			x.change(func(d *database) { d.list = d.list[:1] }) // a timer of the chat removes the messages
			nap(time.Minute)
			check("when the message is gone", 3, 2)
		})
		equal(t, "the phone", x.phone(), []string{"answer", "part 2"})
		x.out.Reset()
		if _, err := x.Status(t.Context(), &x.out); err != nil || !strings.Contains(x.out.String(), "0 for the owner\n") {
			t.Errorf("the status is %v, %s", err, x.out.String())
		}
		x.quiet(t)
	})
}

func TestSentMessageThatIsGone(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(d *database, id uint32)
		want   []string
	}{
		"a timer removed it": {func(d *database, id uint32) { d.list = d.list[:1] }, nil},
		"a power cut, and the id has a new message": {func(d *database, id uint32) {
			d.messages[id] = deltachat.Message{ChatID: 111, FromID: 11, Text: "new", ViewType: "Text",
				DownloadState: deltachat.DownloadDone, Timestamp: time.Now().Unix()}
		}, []string{"answer"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(t *testing.T, x *fixture) {
				x.db.relay = "away"
				x.edit(t, func(s *state) { s.enqueue(0, time.Now(), "answer") })
				x.ok(t, func() { nap(time.Minute) })
				id := x.saved(t).Outbox[0].ID
				nap(time.Minute)
				x.change(func(d *database) { c.change(d, id); d.relay = "" })
				x.ok(t, func() { nap(time.Minute) })
				equal(t, "the phone", x.phone(), c.want)
				equal(t, "the outbox", len(x.saved(t).Outbox), 0)
			})
		})
	}
}

func TestRefusedMessages(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		// The message that this answers was deleted.
		x.edit(t, func(s *state) { s.enqueue(5, time.Now(), "answer") })
		x.ok(t, func() { nap(time.Minute) })
		equal(t, "the phone", x.phone(), []string{"answer"})

		// Core never takes it. It must not stop the bridge.
		x.fail()["Send"] = rpc("cannot send")
		x.edit(t, func(s *state) { s.enqueue(0, time.Now(), "bad") })
		x.ok(t, func() { nap(3 * time.Minute) })
		s := x.saved(t)
		equal(t, "given up", s.GivenUp, 1)
		equal(t, "the outbox", len(s.Outbox), 0)
		delete(x.fail(), "Send")

		// The eyes can get lost, but not an answer that is a reaction.
		x.fail()["React"] = rpc("no such message")
		x.edit(t, func(s *state) { s.react(20, time.Now(), received); s.react(20, time.Now(), "👍") })
		x.ok(t, func() { nap(time.Minute) })
		equal(t, "the phone", x.phone(), []string{"answer", "👍"})
	})
}

func TestSendRate(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.edit(t, func(s *state) {
			for n := range 10 {
				s.react(20, time.Now(), received)
				s.enqueue(0, time.Now(), fmt.Sprint(n))
			}
		})
		x.ok(t, func() {
			nap(20 * time.Second)
			if n := len(x.phone()); n > 5 {
				t.Errorf("%d messages and as many reactions in 20 seconds", n)
			}
			nap(time.Minute)
		})
		equal(t, "the phone", x.phone(), []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9"})
	})
}

func TestCoreThatHangs(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.ok(t, func() {
			first := x.current()
			x.change(func(d *database) { d.hang = "MessageIDs" })
			nap(50 * time.Second)
			if x.current() != first {
				t.Error("one missed deadline was enough")
			}
			nap(50 * time.Second)
			x.change(func(d *database) { d.hang = "" })
			x.write(deltachat.Message{Text: "hello"}, false)
			nap(2 * time.Minute)
			if x.current() == first {
				t.Error("core still hangs")
			}
		})
		equal(t, "the queue", texts(x.saved(t).Queue), []string{"hello"})
		x.quiet(t)
	})
}

func TestCoreThatDies(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		x.ok(t, func() {
			begin, starts := time.Now(), 0
			for time.Since(begin) < 10*time.Minute {
				nap(500 * time.Millisecond)
				select {
				case <-x.current().done:
				default:
					starts++
					x.current().Kill()
				}
			}
			// 1, 2, 4, 8, 16, 32 and then each 60 seconds
			if starts < 12 || starts > 17 {
				t.Errorf("core was started %d times in 10 minutes", starts)
			}
			nap(3 * time.Minute)
			x.current().Kill()
			x.write(deltachat.Message{Text: "hello"}, false)
			nap(3 * time.Second) // it ran for long, so the wait is short again
			equal(t, "the queue", texts(x.saved(t).Queue), []string{"hello"})
		})
	})
}

func TestSleepOfTheMachine(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T, x *fixture) {
		var asleep time.Duration
		calls := func() (n int) {
			x.change(func(d *database) {
				for _, c := range d.calls {
					if c == "MaybeNetwork" {
						n++
					}
				}
			})
			return n
		}
		err := x.running(t, func(b *Bridge) {
			now := b.now
			b.now = func() time.Time {
				x.db.mu.Lock()
				defer x.db.mu.Unlock()
				return now().Add(asleep)
			}
		}, func() {
			nap(10 * time.Minute)
			equal(t, "calls with no sleep", calls(), 0)
			for n, d := range []time.Duration{time.Hour, -2 * time.Hour} { // the clock can also go back
				x.change(func(*database) { asleep += d })
				x.write(deltachat.Message{Text: "hello"}, false)
				nap(3 * time.Second)
				equal(t, "calls after a jump", calls(), n+1)
				equal(t, "the queue", len(x.saved(t).Queue), n+1)
			}
		})
		if err != nil {
			t.Error(err)
		}
	})
}

func TestStopsForTheOperator(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(t *testing.T, x *fixture)
		want   string
	}{
		"another key":      {func(_ *testing.T, x *fixture) { x.db.key = "OTHER" }, "run kali-delta pair"},
		"another database": {func(_ *testing.T, x *fixture) { x.db.contacts = nil }, "run kali-delta pair"},
		"no account":       {func(_ *testing.T, x *fixture) { x.db.configured = false }, "run kali-delta setup"},
		"two accounts":     {func(_ *testing.T, x *fixture) { x.db.accounts = []uint32{1, 2} }, "2 accounts"},
		"a wrong core": {func(_ *testing.T, x *fixture) {
			x.start = func(string, string) (Core, error) { return nil, errors.New("not the pinned core") }
		}, "not the pinned core"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(t *testing.T, x *fixture) {
				x.write(deltachat.Message{Text: "hello"}, false)
				c.change(t, x)
				err := x.running(t, nil, func() { nap(3 * time.Minute) })
				if !errors.As(err, new(Stop)) || !strings.Contains(err.Error(), c.want) {
					t.Errorf("got %v", err)
				}
				s := x.saved(t)
				if len(s.Queue)+len(s.Outbox) != 0 {
					t.Error("a message was taken")
				}
			})
		})
	}
	// The key can also change while the bridge runs: each start of core looks.
	bubble(t, func(t *testing.T, x *fixture) {
		err := x.running(t, nil, func() {
			x.change(func(d *database) { d.key = "OTHER" })
			x.current().Kill()
			x.write(deltachat.Message{Text: "hello"}, false)
			nap(time.Minute)
		})
		if !errors.Is(err, errOtherOwner) || len(x.saved(t).Queue) != 0 {
			t.Errorf("got %v", err)
		}
	})
}

// One refused call is no proof of another owner, and neither is a system that
// starts no process for a moment.
func TestShortFaultAtAStartOfCore(t *testing.T) {
	t.Parallel()
	refuse := func(x *fixture, times int, err error) {
		start := x.start
		x.start = func(binary, accounts string) (Core, error) {
			if times > 0 {
				times--
				return nil, fmt.Errorf("start: %w", err)
			}
			return start(binary, accounts)
		}
	}
	keys := func(x *fixture, times int) { x.change(func(d *database) { d.noKeys = times }) }
	works := func(t *testing.T, x *fixture, n int) {
		t.Helper()
		x.write(deltachat.Message{Text: "hello"}, false)
		// The tries need three minutes, and after a good minute the pauses are short
		// again.
		nap(5 * time.Minute)
		equal(t, "the queue", len(x.saved(t).Queue), n)
	}
	for name, fault := range map[string]func(x *fixture, times int){
		"the keys":  keys,
		"a process": func(x *fixture, times int) { refuse(x, times, syscall.EAGAIN) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(t *testing.T, x *fixture) {
				fault(x, 1)
				x.ok(t, func() { works(t, x, 1) })
				fault(x, maxUnclear-1)
				x.ok(t, func() { works(t, x, 2) })
				x.quiet(t)
				if strings.Contains(x.log.String(), "disk I/O") {
					t.Error("the log has the text of core")
				}
			})
			bubble(t, func(t *testing.T, x *fixture) {
				fault(x, maxUnclear)
				err := x.running(t, nil, func() { nap(time.Hour) })
				if !errors.As(err, new(Stop)) || errors.Is(err, errOtherOwner) || !strings.Contains(err.Error(), "8 tries") {
					t.Errorf("got %v", err)
				}
				equal(t, "the queue", len(x.saved(t).Queue), 0)
			})
		})
	}
	// The faults count together only with no good start between them.
	bubble(t, func(t *testing.T, x *fixture) {
		x.ok(t, func() {
			for n := range 3 {
				keys(x, maxUnclear-1)
				x.current().Kill()
				works(t, x, n+1)
			}
		})
	})
	// Another key that was read stops the bridge at once.
	bubble(t, func(t *testing.T, x *fixture) {
		x.db.key = "OTHER"
		begin := time.Now()
		b, err := newBridge(x.Folder, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		if err := b.run(t.Context()); !errors.Is(err, errOtherOwner) || !errors.As(err, new(Stop)) || time.Since(begin) > 0 {
			t.Errorf("got %v after %s", err, time.Since(begin))
		}
	})
}

func TestStartError(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err  error
		stop bool
	}{
		"too many files": {&fs.PathError{Op: "open", Path: "core", Err: syscall.EMFILE}, false},
		"no process":     {errors.Join(&fs.PathError{Op: "fork/exec", Path: "core", Err: syscall.EAGAIN}, nil), false},
		"no file":        {&fs.PathError{Op: "stat", Path: "core", Err: syscall.ENOENT}, true},
		"a wrong digest": {errors.New("it is not the pinned core"), true},
	} {
		if got := startError(c.err); errors.As(got, new(Stop)) != c.stop || errors.As(got, new(unclear)) == c.stop {
			t.Errorf("%s: got %T", name, got)
		}
	}
}

func TestAdopt(t *testing.T) {
	t.Parallel()
	old := state{Queue: []message{{ID: 30, Text: "x"}}, Handled: []handled{{30, 1}, {50, 1}}, Outbox: []item{{Text: "secret"}}, Avatar: &avatar{Copy: "a.gif"}}
	o := Owner{Contact: 11, Chat: 111, Floor: 20, Fingerprints: [2]string{"BOT", "KEY11"}}
	old.Owner = &o
	same, other := old, old
	same.Handled = slices.Clone(old.Handled)
	again := o
	again.Floor = 40
	same.adopt(again)
	if len(same.Queue) != 1 || len(same.Outbox) != 1 || same.Floor != 40 || len(same.Handled) != 1 {
		t.Errorf("the same owner: %+v", same)
	}
	next := again
	next.Contact, next.Chat, next.Fingerprints = 12, 112, [2]string{"BOT", "KEY12"}
	other.adopt(next)
	if len(other.Queue)+len(other.Outbox)+len(other.Handled) != 0 || other.Floor != 40 || *other.Owner != next || other.Avatar != old.Avatar {
		t.Errorf("another owner: %+v", other)
	}
}

// Each save syncs the new file and then the folder. The other tests leave the
// sync out, because it is slow.
func TestSaveState(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	f, err := Open(x.dir)
	if err != nil {
		t.Fatal(err)
	}
	var synced []bool
	real := f.sync
	f.sync = func(file *os.File) error {
		info, err := file.Stat()
		synced = append(synced, err == nil && info.IsDir())
		return errors.Join(err, real(file))
	}
	want := state{Owner: &Owner{Contact: 11, Chat: 111, Floor: 20, Fingerprints: [2]string{"A", "B"}}, Floor: 20,
		Queue: []message{{ID: 21, Text: "x", Got: time.Unix(5, 0).UTC()}}}
	if err := f.saveState(want); err != nil {
		t.Fatal(err)
	}
	got, err := f.loadState()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "the state", got, want)
	equal(t, "the syncs of a folder", synced, []bool{false, true})
	files, err := os.ReadDir(x.dir)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "the number of files", len(files), 2)

	f.sync = func(*os.File) error { return errors.New("the disk is full") }
	if err := f.saveState(state{}); err == nil {
		t.Error("a sync that failed was no error")
	}
	if got, err = f.loadState(); err != nil {
		t.Fatal(err)
	}
	equal(t, "the state after a failed save", got, want)
}
