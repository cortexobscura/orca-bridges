package bridge

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testQuiet decides nothing by the real clock: w.typing holds its end until the messages
// and the edits are there.
const testQuiet = 500 * time.Millisecond

// change edits a message at a time of the server, in milliseconds. The bridge
// hears of it only when it reads the message again.
func (s *chatServer) change(id, at int64, f func(m map[string]any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.messages {
		if m["id"] == id {
			m["edited"] = at
			f(m)
		}
	}
}

func text(text string) func(map[string]any) {
	return func(m map[string]any) { m["text"] = text }
}

// collecting starts a bridge with a quiet time. After its look at the history,
// it gets a new message only as an event, with the first text.
func (w *world) collecting() (stop func() error) {
	w.t.Helper()
	b := w.bridge(false)
	b.quiet, b.Service = testQuiet, true
	stop = w.begin(b)
	w.eventually("the look at the history", func() bool {
		w.server.mu.Lock()
		defer w.server.mu.Unlock()
		return w.server.calls >= 4
	})
	return stop
}

// write says some texts as messages from 20 on, 10 milliseconds apart, and
// returns the end of their quiet time by the clock of the server. For the bridge it does
// not end before wrote.
func (w *world) write(texts ...string) (end int64) {
	w.typing.Store(true)
	at := time.Now().UnixMilli()
	for i, text := range texts {
		end = at + int64(10*i)
		w.server.say(with(message(int64(20+i), owner, text), "at", end))
	}
	return end + testQuiet.Milliseconds()
}

// wrote lets the quiet time end when the bridge has accepted n messages in this test.
// It is over for all of them at the same moment, also on a busy computer.
func (w *world) wrote(n int) {
	w.t.Helper()
	w.logs(n, "question accepted")
	time.Sleep(testQuiet)
	w.typing.Store(false)
}

func TestEditInTheQuietTime(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 30)
	three := []string{"@kali deploy", "to production", "now"}
	for name, c := range map[string]struct {
		texts  []string
		change func(s *chatServer, end int64)
		// want is the text that the bot gets, or "" when it gets nothing.
		want  string
		word  string
		reply int64
	}{
		"new text":             {[]string{"@kali deploy"}, func(s *chatServer, end int64) { s.change(20, end-1, text("@kali do NOT deploy")) }, "do NOT deploy", "", 20},
		"after the quiet time": {[]string{"@kali deploy"}, func(s *chatServer, end int64) { s.change(20, end, text("@kali do NOT deploy")) }, "", sayTakenBack, 20},
		"two edits, one late": {[]string{"@kali deploy"}, func(s *chatServer, end int64) {
			s.change(20, end-1, text("@kali wait"))
			s.change(20, end+1, text("@kali do NOT deploy"))
		}, "", sayTakenBack, 20},
		"first part": {three, func(s *chatServer, end int64) { s.change(20, end-1, text("@kali test")) }, "test\nto production\nnow", "", 22},
		"two parts": {three, func(s *chatServer, end int64) {
			s.change(21, end-1, text("to staging"))
			s.change(22, end-1, text("tomorrow"))
		}, "deploy\nto staging\ntomorrow", "", 22},
		"one part late": {three, func(s *chatServer, end int64) {
			s.change(21, end-1, text("to staging"))
			s.change(22, end, text("tomorrow"))
		}, "", sayTakenBack, 22},
		"one part deleted": {three, func(s *chatServer, end int64) {
			s.change(21, end-1, text("to staging"))
			s.remove(22)
		}, "", sayTakenBack, 21},
		"deleted":                  {[]string{"@kali deploy"}, func(s *chatServer, _ int64) { s.remove(20) }, "", "", 0},
		"for another account":      {[]string{"@kali deploy"}, func(s *chatServer, end int64) { s.change(20, end-1, text("@bob deploy")) }, "", "", 0},
		"part for another account": {three, func(s *chatServer, end int64) { s.change(22, end-1, text("@bob look")) }, "deploy\nto production", "", 21},
		"code of the setup":        {[]string{"@kali deploy"}, func(s *chatServer, end int64) { s.change(20, end-1, text("kali-AB2CD-EF3GH")) }, "", "", 0},
		"part with a setup code":   {three, func(s *chatServer, end int64) { s.change(22, end-1, text("kali-AB2CD-EF3GH")) }, "deploy\nto production", "", 21},
		"no text left":             {[]string{"@kali deploy"}, func(s *chatServer, end int64) { s.change(20, end-1, text("@kali")) }, "", sayEmpty, 20},
		"text after a mention":     {[]string{"@kali"}, func(s *chatServer, end int64) { s.change(20, end-1, text("@kali deploy")) }, "deploy", "", 20},
		"too long":                 {[]string{"@kali deploy"}, func(s *chatServer, end int64) { s.change(20, end-1, text("@kali "+long)) }, "", sayLong, 20},
		"too long together":        {three, func(s *chatServer, end int64) { s.change(20, end-1, text("@kali "+long[:20])) }, "", sayLong, 22},
		"by another sender": {[]string{"@kali deploy"}, func(s *chatServer, end int64) {
			s.change(20, end-1, func(m map[string]any) { m["authorId"] = friend })
		}, "", "", 0},
		"by no owner": {[]string{"@kali deploy"}, func(s *chatServer, end int64) {
			s.change(20, end-1, func(m map[string]any) { m["authorId"] = stranger })
		}, "", "", 0},
		"by a program": {[]string{"@kali deploy"}, func(s *chatServer, end int64) {
			s.change(20, end-1, func(m map[string]any) { m["text"], m["bot"] = "@kali x", true })
		}, "", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := natural(t, "answer")
			w.cfg.Allowed = []uint32{owner, friend}
			w.cfg.Limits.QuestionChars = 28
			w.collecting()
			c.change(w.server, w.write(c.texts...))
			w.wrote(len(c.texts))
			w.eventually("the end", w.settled)
			var posts []string
			questions := 0
			if c.word != "" {
				posts = []string{c.word}
			}
			if c.want != "" {
				posts, questions = []string{"answer 1"}, 1
			}
			w.expect(posts...)
			w.stays(questions, posts...)
			if c.want != "" {
				if a := w.asked(1); a.Text != c.want || !a.Clear {
					t.Errorf("got %+v", a)
				}
			}
			if r := w.replies(); len(posts) > 0 && r[0] != c.reply {
				t.Errorf("replies to %v", r)
			}
		})
	}
}

// The event of a message comes late, with the first text. By the clock of the server the
// quiet time is over, and the edit was in it.
func TestEditBeforeALateEvent(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.collecting()
	at := time.Now().Add(-10 * time.Second).UnixMilli()
	first := with(message(20, owner, "@kali deploy"), "at", at)
	now := with(message(20, owner, "@kali do NOT deploy"), "at", at)
	w.server.mu.Lock()
	w.server.messages = append(w.server.messages, with(now, "edited", at+testQuiet.Milliseconds()-1))
	w.server.sendLocked("message", first)
	w.server.mu.Unlock()
	w.expect("answer 1")
	if a := w.asked(1); a.Text != "do NOT deploy" {
		t.Errorf("got %+v", a)
	}
	w.stays(1, "answer 1")
}

// The quiet time ends 15 seconds after the first message, also for an edit.
func TestEditAfterTheLongestQuietTime(t *testing.T) {
	t.Parallel()
	b := &Bridge{quiet: quiet, longest: longest}
	for _, c := range [][3]int64{{100, 100, 6100}, {100, 8100, 14100}, {100, 14100, 15100}} {
		if got := b.until(c[0], c[1]); got != c[2] {
			t.Errorf("%v: got %d", c, got)
		}
	}
}

// The numbers are not from the constant, so a new quiet time needs a new test.
func TestEditAtTheEndOfTheQuietTime(t *testing.T) {
	t.Parallel()
	for after, want := range map[int64]string{5000: "answer 1", 5999: "answer 1", 6000: sayTakenBack, 7000: sayTakenBack} {
		t.Run(fmt.Sprint(after, " ms"), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			// It waited for a minute, so the test has no wait of its own.
			sent := time.Now().Add(-time.Minute)
			at := sent.UnixMilli()
			w.seed(func(s *state) {
				s.Queue = []question{{Message: 20, User: owner, Text: "deplyo", At: sent, Last: sent, Said: at}}
				s.Handled = []handled{{Message: 20, User: owner, At: sent, Asked: true}}
			})
			w.server.say(with(message(20, owner, "@kali deplyo"), "at", at))
			w.server.change(20, at+after, text("@kali deploy"))
			b := w.bridge(false)
			b.quiet = quiet
			w.begin(b)
			w.expect(want)
			if want == sayTakenBack {
				w.stays(0, want)
			} else if a := w.asked(1); a.Text != "deploy" {
				t.Errorf("got %+v", a)
			}
		})
	}
}

// An edit can take the address away or add it.
func TestEditOfTheAddress(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		unaddressed bool
		old, new    string
		perMinute   int
		clear       bool
		posts       []string
		reacts      int
	}{
		"added":                {true, "deploy", "@kali deploy", 6, true, []string{"answer 1"}, 1},
		"added over the rate":  {true, "deploy", "@kali deploy", 0, true, []string{sayRate}, 0},
		"removed":              {true, "@kali deploy", "deploy now", 6, false, []string{"answer 1"}, 1},
		"removed, and no more": {false, "@kali deploy", "deploy now", 6, false, nil, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			w.cfg.Unaddressed = c.unaddressed
			if c.perMinute > 0 {
				w.cfg.Limits.PerMinute = c.perMinute
			} else {
				w.cfg.Limits.PerMinute = 1
				w.seed(func(s *state) {
					s.Handled = []handled{{Message: 5, User: owner, At: time.Now(), Asked: true}}
				})
			}
			b := w.bridge(false)
			b.quiet = testQuiet
			w.begin(b)
			w.logs(1, "event stream open")
			end := w.write(c.old)
			w.eventually("it waits", func() bool { return len(w.saved().Queue) == 1 })
			w.server.change(20, end-1, text(c.new))
			w.wrote(1)
			w.eventually("the end", w.settled)
			w.expect(c.posts...)
			if len(c.posts) == 1 && c.posts[0] == "answer 1" {
				if a := w.asked(1); a.Clear != c.clear || !strings.HasPrefix(a.Text, "deploy") {
					t.Errorf("got %+v", a)
				}
			} else if n := len(w.questions()); n != 0 {
				t.Errorf("%d questions", n)
			}
			if r := w.server.reacts(); len(r) != c.reacts {
				t.Errorf("reactions %q", r)
			}
			h := w.saved().Handled
			if asked := h[len(h)-1].Asked; asked != (c.reacts == 1) {
				t.Errorf("it counts for the rate: %v", asked)
			}
		})
	}
}

// An edit can only take files off a message. The others stay.
func TestEditOfTheFiles(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.collecting()
	at := time.Now().UnixMilli()
	bad := upload("bad.png")
	bad["url"] = "https://example.com/bad.png"
	w.typing.Store(true)
	w.server.say(with(withFiles(message(20, owner, "@kali look"), upload("wrong.png"), upload("right.png")), "at", at))
	w.server.change(20, at+1, func(m map[string]any) {
		m["text"], m["uploads"] = "@kali look here", []map[string]any{upload("right.png"), bad}
	})
	w.wrote(1)
	w.expect("answer 1")
	got := w.sentFiles(1)
	if got.Text != "look here" || len(got.Files) != 1 || got.Files[0].Name != "right.png" || strings.Contains(w.questions()[0], "example.com") {
		t.Errorf("got %+v", got)
	}
}

// A message that was edited in the quiet time can still have to wait after it.
func TestEditInTheQuietTimeBeforeAnOtherWait(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]bool{"in time": false, "late": true} {
		change := func(w *world, end int64) {
			if !late {
				end--
			}
			w.server.change(20, end, text("@kali do NOT deploy"))
		}
		t.Run("orca closed, "+name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "offline")
			stop := w.collecting()
			end := w.write("@kali deploy")
			change(w, end)
			w.wrote(1)
			w.held(1)
			// Another thought waits too, and a restart changes nothing.
			w.server.say(message(30, owner, "@kali hello"))
			w.held(2)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			w.mode("answer")
			b := w.asService()
			b.quiet = testQuiet
			w.begin(b)
			want, posts := []string{"do NOT deploy", "hello"}, []string{offlineNow, "answer 1"}
			if late {
				want, posts = want[1:], []string{offlineNow, sayTakenBack, "answer 1"}
			}
			if _, texts := w.caughtUp(1); !slices.Equal(texts, want) {
				t.Errorf("got %q", texts)
			}
			w.expect(posts...)
		})
		t.Run("behind a question, "+name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "silent")
			w.collecting()
			w.server.say(message(11, owner, "@kali long work"))
			w.eventually("the first is open", func() bool { q := w.saved().Open; return q != nil && q.ID != "" })
			end := w.write("@kali deploy")
			change(w, end)
			w.wrote(2)
			w.mode("answer")
			w.mail(answerMail(1, "done"))
			if late {
				w.expect("done", sayTakenBack)
				w.stays(1, "done", sayTakenBack)
				return
			}
			w.expect("done", "answer 2")
			if a := w.asked(2); a.Text != "do NOT deploy" {
				t.Errorf("got %+v", a)
			}
		})
	}
}

// The second attempt has the text of the first one. An edit after the first one
// is never a repair.
func TestEditInTheQuietTimeAndTheSecondAttempt(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]bool{"in time": false, "edited again": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := natural(t, "silent")
			w.collecting()
			end := w.write("@kali deploy", "to production", "@kali now")
			// The end does not move when the last message is left out.
			w.server.change(20, end-1, text("@kali test"))
			w.server.change(22, end-1, text("@bob now"))
			w.wrote(3)
			if a := w.asked(1); a.Text != "test\nto production" {
				t.Errorf("got %+v", a)
			}
			w.eventually("it is open", func() bool { q := w.saved().Open; return q != nil && q.ID != "" })
			if late {
				w.server.change(20, end+1, text("@kali stop"))
			}
			w.mail(failedMail(1))
			if late {
				w.expect(sayFailed)
				w.stays(1, sayFailed)
				return
			}
			if a := w.asked(2); a.Text != "test\nto production" {
				t.Errorf("got %+v", a)
			}
			w.mail(answerMail(2, "done"))
			w.expect("done")
		})
	}
}

// The bot has the order already, so the edit changes nothing and is no second
// question. This is also so in the moment between the last look and the send.
func TestEditAfterTheLastLook(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{true, false} {
		t.Run(map[bool]string{true: "before the send", false: "after the send"}[before], func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "silent")
			var end atomic.Int64
			var looks atomic.Int32
			w.front(func(rw http.ResponseWriter, r *http.Request) bool {
				if !isHistory(r) || !r.URL.Query().Has("before") {
					return false
				}
				w.server.serve(rw, r)
				if looks.Add(1) == 1 && before {
					w.server.change(20, end.Load()+1, text("@kali do NOT deploy"))
				}
				return true
			})
			w.collecting()
			end.Store(w.write("@kali first"))
			w.server.change(20, end.Load()-1, text("@kali deploy"))
			w.wrote(1)
			if a := w.asked(1); a.Text != "deploy" {
				t.Errorf("got %+v", a)
			}
			if !before {
				w.server.change(20, end.Load()+1, text("@kali do NOT deploy"))
			}
			w.server.event("message-edited", with(message(20, owner, "@kali do NOT deploy"), "edited", end.Load()+1))
			w.server.cutStreams() // The bridge reads the history again.
			w.mail(answerMail(1, "done"))
			w.expect("done")
			w.stays(1, "done")
			// No later question has the old text or the one that came too late.
			w.server.say(message(6000, owner, "@kali and now?"))
			if r := w.asked(2).Recent; len(r) != 1 || r[0].Text != "done" {
				t.Errorf("got %+v", r)
			}
		})
	}
}

func TestContextHasTheRepairedText(t *testing.T) {
	t.Parallel()
	w := natural(t, "answer")
	w.cfg.Allowed = []uint32{owner, friend}
	w.cfg.Limits.QuestionChars = 2 * recentChars
	w.collecting()
	end := w.write("one", "two", "three", "four", "five", "six")
	w.server.change(20, end-1, text("new "+strings.Repeat("é", recentChars)))
	w.server.change(21, end-1, text("@bob two"))
	w.server.change(22, end-1, text(strings.Repeat("x", 2*recentChars+1)))
	w.server.change(23, end, text("late"))
	w.server.remove(24)
	// The clear question goes first, so the other one is not repaired yet.
	w.server.say(message(30, friend, "@kali hello"))
	w.wrote(7)
	a := w.asked(1)
	var texts []string
	for _, m := range a.Recent {
		texts = append(texts, m.Text)
	}
	if want := []string{"new " + strings.Repeat("é", recentChars-4) + "…", "six"}; a.Text != "hello" || !slices.Equal(texts, want) {
		t.Errorf("got %q", texts)
	}
}

func TestLaterContextHasTheRepairedText(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.collecting()
	w.server.change(20, w.write("@kali deploy")-1, text("@kali do NOT deploy"))
	w.wrote(1)
	w.expect("answer 1")
	w.server.say(message(6000, owner, "@kali and now?"))
	if r := w.asked(2).Recent; len(r) != 2 || r[0].Text != "@kali do NOT deploy" || r[1].Text != "answer 1" {
		t.Errorf("got %+v", r)
	}
}

// The bridge answers a command by itself while orca is closed. It must not do
// that for the old text, and wait when it cannot read the new one.
func TestEditOfACommandInAnOutage(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "offline")
	var down atomic.Bool
	down.Store(true)
	w.front(func(rw http.ResponseWriter, r *http.Request) bool {
		if isHistory(r) && r.URL.Query().Has("before") && down.Load() {
			rw.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	})
	w.collecting()
	w.server.change(20, w.write("@kali status")-1, text("@kali stop the deploy"))
	w.wrote(1)
	w.logs(2, "could not be read again")
	w.stays(0)
	down.Store(false)
	w.held(1)
	// The outage goes on, and the next command is edited too.
	w.typing.Store(true)
	at := time.Now().UnixMilli()
	w.server.say(with(message(30, owner, "@kali help"), "at", at))
	w.server.change(30, at+1, text("@kali help me with the log"))
	w.wrote(2)
	w.held(2)
	w.mode("answer")
	if _, texts := w.caughtUp(1); !slices.Equal(texts, []string{"stop the deploy", "help me with the log"}) {
		t.Errorf("got %q", texts)
	}
	w.expect(offlineNow, "answer 1")
}

// An older version noted only two of the messages, so the text of the others is
// not known.
func TestEditOfAnOldQuestion(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	at := time.Now().UnixMilli()
	w.seed(func(s *state) {
		s.Queue = []question{{Message: 13, First: 11, User: owner, Text: "one\ntwo\nthree", At: time.Now(), Said: at}}
	})
	b := w.bridge(false)
	b.quiet = testQuiet
	w.server.change(11, at+1, func(m map[string]any) { m["at"], m["text"] = at, "@kali new" })
	w.server.change(13, 0, func(m map[string]any) { m["at"] = at })
	w.begin(b)
	w.expect(sayTakenBack)
	w.stays(0, sayTakenBack)
}
