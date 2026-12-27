package setup

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/bridge"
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

func (w *world) awaitReads(n int) {
	for range 2000 {
		w.mu.Lock()
		done := w.reads >= n
		w.mu.Unlock()
		if done {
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
				// Only a whole message is a code, and other talk is no attempt.
				for range maxWrong {
					w.post(stranger, "i think it is "+code, nil)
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
			if n := strings.Count(w.out.String(), "the code came from"); n != 1 || strings.Contains(w.out.String(), "id 1002") {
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

// A message from before the start does not count, whatever it says.
func TestMessagesFromBeforeTheStart(t *testing.T) {
	w := newWorld(t)
	for range maxWrong {
		w.post(stranger, "kali-AAAA-AAAA", nil)
	}
	w.onCode = func(code string) {
		w.post(stranger, code, map[string]any{"id": int64(50)})
		w.post(person, code, nil)
	}
	if err := w.run(); err != nil {
		t.Fatalf("%v\n%s", err, w.out.String())
	}
	if c, err := bridge.LoadConfig(w.s.Config); err != nil || c.Users[0].ID != person {
		t.Errorf("got %+v, %v", c.Users, err)
	}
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
	w.onCode = func(code string) {
		w.key("yes")
		w.cue, w.onText = "and not here", func() { w.post(stranger, code, nil) }
	}
	w.refused("used up")
}
