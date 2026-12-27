package setup

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/bridge"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
)

func TestCodeThatMakesNoOwner(t *testing.T) {
	for name, c := range map[string]struct {
		author int
		change map[string]any
		want   string
	}{
		"not verified":                      {person, map[string]any{"verified": false}, "not registered"},
		"no word about it":                  {person, map[string]any{"verified": nil}, "not registered"},
		"no author id":                      {person, map[string]any{"authorId": nil}, "not registered"},
		"the superuser":                     {0, nil, "not registered"},
		"a bot":                             {stranger, map[string]any{"bot": true}, "from a program"},
		"a webhook":                         {stranger, map[string]any{"webhook": 4}, "from a program"},
		"the bridge itself":                 {self, nil, "the bridge itself"},
		"the bridge's name does not matter": {self, map[string]any{"author": "someone else"}, "the bridge itself"},
		"edited":                            {person, map[string]any{"edited": 5}, "edited"},
		"wrong channel":                     {person, map[string]any{"channel": elsewhere, "leaked": true}, "in another channel"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.onCode = func(code string) {
				w.post(c.author, code, c.change)
				// Others can read the code now, so it must not work for them.
				w.post(stranger, code, nil)
			}
			w.refused(c.want)
			if strings.Contains(w.out.String(), "is this you") {
				t.Error("asked about an account that cannot be the owner")
			}
		})
	}
}

// The setup reads only the chosen channel, so a code in another one never comes.
func TestCodeInAnotherChannel(t *testing.T) {
	w := newWorld(t)
	w.onCode = func(code string) {
		w.post(person, code, map[string]any{"channel": elsewhere})
		go func() {
			w.awaitReads(3)
			w.pass(codeTime)
		}()
	}
	w.refused("in time")
}

// A person who posted in another channel gets a word each minute.
func TestWordWhileNoCodeComes(t *testing.T) {
	w := newWorld(t)
	const word = `still waiting for the code in "two".`
	w.onCode = func(code string) {
		go func() {
			for i, d := range []time.Duration{remindTime - time.Second, time.Second, remindTime} {
				w.awaitReads(3 * (i + 1))
				w.pass(d)
			}
			w.awaitReads(15)
			w.post(person, code, nil)
		}()
	}
	if err := w.run(); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(w.out.String(), word); n != 2 {
		t.Errorf("%d times and not 2 in\n%s", n, w.out.String())
	}
}

func (w *world) awaitReads(n int) {
	for range 2000 {
		w.mu.Lock()
		done := w.reads >= n
		w.mu.Unlock()
		if done || w.ctx.Err() != nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	w.t.Error("the setup did not read the channel")
}

func TestLateCode(t *testing.T) {
	for name, c := range map[string]struct {
		after time.Duration
		ok    bool
	}{"in time": {codeTime - time.Second, true}, "late": {codeTime, false}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.onCode = func(code string) {
				w.pass(c.after)
				w.post(person, code, nil)
			}
			if c.ok {
				if err := w.run(); err != nil {
					t.Error(err)
				}
				return
			}
			w.refused("in time")
		})
	}
}

func TestWrongCodes(t *testing.T) {
	for name, c := range map[string]struct {
		wrong int
		ok    bool
	}{"some": {maxWrong - 1, true}, "too many": {maxWrong, false}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.onCode = func(code string) {
				for i := range c.wrong {
					w.post(stranger, fmt.Sprintf("KALI-AAAA-AAA%d", i+2), nil)
				}
				// Other talk is no attempt.
				for range maxWrong {
					w.post(stranger, "i think it is soon", nil)
				}
				w.post(person, " "+strings.ToLower(code)+"\n", nil)
			}
			if !c.ok {
				w.refused("too many wrong codes")
				return
			}
			if err := w.run(); err != nil {
				t.Errorf("%v\n%s", err, w.out.String())
			}
			if c, err := bridge.LoadConfig(w.s.Config); err != nil || c.Users[0].ID != person {
				t.Errorf("got %+v, %v", c.Users, err)
			}
		})
	}
}

// A code works one time: the first account gets it, and after a no nobody does.
func TestReusedCode(t *testing.T) {
	for _, say := range []string{"yes", "no"} {
		t.Run(say, func(t *testing.T) {
			w := newWorld(t)
			var code string
			w.onCode = func(c string) {
				code = c
				w.post(person, code, nil)
				w.post(stranger, code, nil)
			}
			w.answerTo("is this you", say)
			if say == "no" {
				w.refused("used up")
			} else if err := w.run(); err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(w.out.String(), "both codes came from"); n != 1 || strings.Contains(w.out.String(), "id 1002") {
				t.Errorf("%d accounts were shown\n%s", n, w.out.String())
			}
			if c, err := bridge.LoadConfig(w.s.Config); say == "yes" && (err != nil || len(c.Users) != 1 || c.Users[0].ID != person) {
				t.Errorf("got %+v, %v", c.Users, err)
			}
			// The next setup has another code, and the old one is only a wrong one.
			next := newWorld(t)
			next.onCode = func(c string) {
				if c == code {
					t.Error("the same code again")
				}
				next.post(stranger, code, nil)
				next.post(person, c, nil)
			}
			if err := next.run(); err != nil || !strings.Contains(next.out.String(), "not the right code (1 of 5)") {
				t.Errorf("%v\n%s", err, next.out.String())
			}
		})
	}
}

// Wrong codes from before the start are no attempts.
func TestMessagesFromBeforeTheStart(t *testing.T) {
	w := newWorld(t)
	for range maxWrong {
		w.post(stranger, "kali-AA2AA-AA2AA", nil)
	}
	if err := w.run(); err != nil {
		t.Fatalf("%v\n%s", err, w.out.String())
	}
	// Only an edit can bring the code into such a message.
	w = newWorld(t)
	w.onCode = func(code string) {
		w.post(stranger, code, map[string]any{"id": int64(50)})
		w.post(person, code, nil)
	}
	w.refused("in an old message")
}

func TestBusyChannel(t *testing.T) {
	for name, c := range map[string]struct {
		talk int
		ok   bool
	}{"more than a page": {250, true}, "more than all pages": {100*maxPages + 1, false}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.onCode = func(code string) {
				w.post(person, code, nil)
				for range c.talk {
					w.post(stranger, "talk", nil)
				}
			}
			if !c.ok {
				w.refused("too many messages")
			} else if err := w.run(); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestServerFaultsDuringTheWait(t *testing.T) {
	t.Run("a short one", func(t *testing.T) {
		w := newWorld(t)
		w.readCode = 500
		w.onCode = func(code string) { w.post(person, code, nil) }
		w.cue, w.onText = "tries again", func() {
			w.mu.Lock()
			w.readCode = 0
			w.mu.Unlock()
		}
		if err := w.run(); err != nil {
			t.Error(err)
		}
	})
	t.Run("one until the end", func(t *testing.T) {
		w := newWorld(t)
		w.readCode = 500
		w.cue, w.onText = "tries again", func() { w.pass(codeTime) }
		w.refused("in time")
	})
	t.Run("no access", func(t *testing.T) {
		w := newWorld(t)
		w.readCode = 404
		w.refused("cannot read the channel")
	})
}

// A yes that the person typed before the name was there confirms nothing.
func TestEarlyYes(t *testing.T) {
	w := newWorld(t)
	w.answerTo("is this you", "no")
	w.onSecond = func(code string) {
		w.key("yes")
		w.cue, w.onText = "and not here", func() { w.post(person, code, nil) }
	}
	w.refused("used up")
}

// The second code counts by the same rules, and only from the id of the first.
func TestSecondCode(t *testing.T) {
	for name, c := range map[string]struct {
		author int
		text   func(code string) string
		change map[string]any
		want   string
	}{
		"another id":     {stranger, nil, nil, "from id 1002 and not from id 1001"},
		"not verified":   {person, nil, map[string]any{"verified": false}, "not registered"},
		"a program":      {person, nil, map[string]any{"bot": true}, "from a program"},
		"edited":         {person, nil, map[string]any{"edited": 5}, "edited"},
		"with more text": {person, func(c string) string { return c + " ok" }, nil, "something else"},
		"an old message": {person, nil, map[string]any{"id": int64(50)}, "in an old message"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.onSecond = func(code string) {
				text := code
				if c.text != nil {
					text = c.text(code)
				}
				w.post(c.author, text, c.change)
				w.post(person, code, nil)
			}
			w.refused(c.want)
		})
	}
	t.Run("the first code again", func(t *testing.T) {
		w := newWorld(t)
		first := ""
		w.onCode = func(code string) { first = code; w.post(person, code, nil) }
		w.onSecond = func(code string) {
			if code == first {
				t.Error("the same code two times")
			}
			w.post(person, first, nil)
			w.cue, w.onText = "(1 of 5)", func() { w.pass(codeTime) }
		}
		w.refused("in time")
	})
	t.Run("too many wrong ones", func(t *testing.T) {
		w := newWorld(t)
		w.onSecond = func(string) {
			for i := range maxWrong {
				w.post(stranger, fmt.Sprintf("kali-AA2AA-AA2A%d", i+2), nil)
			}
		}
		w.refused("too many wrong codes")
	})
}

// A person who can delete messages takes the place of the first one, but does
// not have the second code before the owner posts it.
func TestDeleteAndPostAgain(t *testing.T) {
	w := newWorld(t)
	w.onCode = func(code string) { w.post(stranger, code, nil) }
	w.refused("from id 1001 and not from id 1002")
}

// A code that others can read is used up, in whatever form it is there.
func TestLeakedCode(t *testing.T) {
	for name, form := range map[string]func(c string) string{
		"backticks":        func(c string) string { return "`" + c + "`" },
		"with a word":      func(c string) string { return "@kali " + c },
		"full stop":        func(c string) string { return c + "." },
		"no start":         func(c string) string { return strings.ToLower(c[5:]) },
		"marks in it":      func(c string) string { return "**kali**-" + c[5:10] + " \u200b" + c[11:] },
		"typo, then edit":  nil,
		"typo, talk, edit": nil,
		"a file name":      func(string) string { return "" },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.onCode = func(code string) {
				switch name {
				case "typo, then edit", "typo, talk, edit":
					w.post(person, code[:len(code)-1], nil)
					w.mu.Lock()
					m := w.messages[len(w.messages)-1]
					w.mu.Unlock()
					if name == "typo, talk, edit" {
						for range 150 { // more than a page
							w.post(stranger, "talk", nil)
						}
					}
					go func() {
						w.awaitReads(3)
						w.mu.Lock()
						defer w.mu.Unlock()
						m["text"], m["edited"] = code, 5
					}()
				case "a file name":
					w.post(person, "", map[string]any{"uploads": []map[string]any{{"name": code + ".png"}}})
				default:
					w.post(person, form(code), nil)
				}
				go func() {
					w.awaitReads(10)
					w.post(stranger, code, nil)
				}()
			}
			w.refused("used up")
			if w.codes != 1 {
				t.Error("the setup went on to the second code")
			}
		})
	}
}

// slowServer holds one look at the channel.
type slowServer struct {
	Server
	at      int32
	n       atomic.Int32
	in, out chan struct{}
}

func (s *slowServer) History(ctx context.Context, c, b int64) ([]kallisti.Message, bool, error) {
	if s.n.Add(1) == s.at {
		close(s.in)
		<-s.out
	}
	return s.Server.History(ctx, c, b)
}

// The same while a request runs, when nothing asks for input.
func TestEarlyYesDuringARequest(t *testing.T) {
	for _, typed := range []string{"yes", "yes\nyes\nyes", "ye"} {
		t.Run(typed, func(t *testing.T) {
			w := newWorld(t)
			slow := &slowServer{at: 5, in: make(chan struct{}), out: make(chan struct{})}
			dial := w.s.Dial
			w.s.Dial = func(a, b string) (Server, error) { s, err := dial(a, b); slow.Server = s; return slow, err }
			w.onCode = nil
			var code string
			w.onCode = func(c string) { code = c }
			go func() {
				<-slow.in
				w.post(person, code, nil)
				w.onSecond = func(c string) { w.post(person, c, nil) }
				_, _ = io.WriteString(w.keys, typed) // returns when it was read
				if typed != "ye" {
					_, _ = io.WriteString(w.keys, "\n")
				}
				close(slow.out)
			}()
			// The end of an old word must not complete it either.
			w.answerTo("is this you", "s")
			w.refused("used up")
		})
	}
}

// Each code has the form that the bridge drops, and no place of it is fixed or
// left out: 32 characters at eight places, and 6 digits at two.
func TestCodeForm(t *testing.T) {
	var seen [16]map[byte]bool
	codes := map[string]bool{}
	for range 5000 {
		code := newCode()
		if len(code) != len(seen) || !bridge.SetupCode.MatchString(code) || codes[code] {
			t.Fatalf("got %s", code)
		}
		codes[code] = true
		for i := range code {
			if seen[i] == nil {
				seen[i] = map[byte]bool{}
			}
			seen[i][code[i]] = true
		}
	}
	for i, chars := range seen {
		want := 32
		switch {
		case i < 5 || i == 10:
			want = 1 // kali- and the line in the middle
		case i == 7 || i == 13:
			want = 6
		}
		if len(chars) != want {
			t.Errorf("place %d has %d characters, not %d", i, len(chars), want)
		}
	}
}
