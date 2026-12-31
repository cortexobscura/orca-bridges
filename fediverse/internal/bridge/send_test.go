package bridge

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
)

// An answer is only for the owner who asked, whatever names it has.
func TestNamesInAnAnswer(t *testing.T) {
	for _, words := range []string{
		"@mallory", "ask @mallory@one.test and @" + bob, "(@mallory)", "`@mallory`", "[@mallory](https://one.test/@mallory)", "https://one.test/@mallory",
		"<a href=\"https://one.test/@mallory\">@mallory</a>", "\\@mallory", "\\\\@mallory", "```\n@mallory\n```", "@kali @alice @" + alice, "x\n@mallory\n> @mallory",
	} {
		for _, types := range [][]string{{markdown}, nil} { // one server says what it reads
			t.Run(words+fmt.Sprint(types), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
				w.server.types = types
				w.orca.reply = func(int) string { return words }
				w.ready()
				w.server.write(alice, "please tell @mallory@one.test")
				w.until("the answer", func() bool { return w.server.count("post") == 1 && len(w.state().Outbox) == 0 })
				if m := w.server.out[0].status.Mentions; len(m) != 1 || m[0].Acct != "alice" {
					t.Errorf("it names %+v", m)
				}
				if h := w.state().Halt; h != nil {
					t.Error(h)
				}
			})
		}
	}
}

func TestLongAnswer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	text := strings.TrimSpace(strings.Repeat("0123456789 ", 100))
	w.orca.reply = func(int) string { return text }
	w.ready()
	post := w.server.write(alice, "x")
	w.until("all of it", func() bool { return w.server.count("post") >= 3 && len(w.state().Outbox) == 0 })
	var all []string
	for i, line := range strings.Split(w.server.got(), "\n") {
		words, ok := strings.CutPrefix(line, fmt.Sprintf("@%s (%d/3)|", alice, i+1))
		if !ok {
			t.Errorf("part %d is %q", i+1, line)
		}
		all = append(all, words)
	}
	if strings.Join(all, " ") != text {
		t.Errorf("%q", all)
	}
	for _, s := range w.server.out {
		if s.ReplyTo != post || s.Visibility != masto.Direct || len([]rune(s.Text)) > w.server.limit {
			t.Errorf("%+v", s.Post)
		}
	}
}

func TestMuchTooLongAnswer(t *testing.T) {
	b := newWorld(t).bridge()
	b.me = me{limit: 500, write: func(s string) string { return s }}
	parts := b.parts(alice, strings.Repeat("0123456789 ", 5000))
	if len(parts) != maxParts || !strings.Contains(parts[maxParts-1], "is cut here") {
		t.Errorf("%d parts, the last is %q", len(parts), parts[len(parts)-1])
	}
}

// A post that went out wrong is taken back, and the bridge stays down until a person lets
// it go on.
func TestWrongPost(t *testing.T) {
	for name, spoil := range map[string]func(s *masto.Status){
		"public":        func(s *masto.Status) { s.Visibility = "public" },
		"no visibility": func(s *masto.Status) { s.Visibility = "" },
		"another reader": func(s *masto.Status) {
			s.Mentions = append(s.Mentions, masto.Account{ID: "id-mallory", Acct: "mallory"})
		},
		"the other owner": func(s *masto.Status) { s.Mentions = append(s.Mentions, masto.Account{ID: "id-" + bob}) },
		"no reader":       func(s *masto.Status) { s.Mentions = nil },
	} {
		for _, lost := range []bool{false, true} { // the bridge can also find it in the thread
			t.Run(fmt.Sprint(name, ", answer lost ", lost), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
				w.save(state{})
				w.server.spoil = spoil
				if lost {
					w.server.fault = first(1, "post", "lost")
				}
				w.server.write(alice, "one")
				w.server.write(bob, "two")
				if err := w.ends(); !strings.Contains(err.Error(), "went out wrong") || !strings.Contains(err.Error(), "it is deleted") {
					t.Error(err)
				}
				if w.server.got() != "" || w.server.count("post") != 1 {
					t.Errorf("%d posts, and there is still %q", w.server.count("post"), w.server.got())
				}
				w.untilLog("AN ANSWER WENT OUT WRONG")
				if strings.Contains(w.log.String(), "mallory") {
					t.Error("the log has the name of a stranger")
				}
				w.server.set(func() { w.server.spoil = nil; clear(w.server.calls) })
				for range 2 { // a new start changes nothing, and asks the server for nothing
					_ = w.ends()
				}
				if r, err := Look(w.cfg); err != nil || r.Halt == "" || len(w.server.calls) != 0 {
					t.Errorf("%+v, %v, %v", r, err, w.server.calls)
				}
				if was, err := Resume(w.cfg); was == "" || err != nil {
					t.Error(was, err)
				}
				w.ready()
				w.until("the word about it", func() bool { return strings.HasPrefix(w.server.got(), "@"+alice+" "+sayHalted) })
				w.until("the next answer", func() bool { return strings.Contains(w.server.got(), "@"+bob+" ") })
				if strings.Contains(w.server.got(), "answer 1") {
					t.Error("the wrong answer is sent again")
				}
			})
		}
	}
}

func TestWrongPostThatStays(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{})
	w.server.spoil = func(s *masto.Status) { s.Visibility = "public" }
	saved := false
	w.server.fault = func(call string) string {
		if call != "delete" {
			return ""
		}
		s, err := loadState(w.cfg) // a crash at this moment must not make the bridge go on
		saved = err == nil && s.Halt != nil
		return "500"
	}
	w.server.write(alice, "one")
	if err := w.ends(); !strings.Contains(err.Error(), "STILL THERE") || w.server.count("delete") != deleteTries || !saved {
		t.Error(err, w.server.count("delete"), saved)
	}
	w.server.set(func() { w.server.fault = nil })
	if err := w.ends(); !strings.Contains(err.Error(), "it is deleted") || w.server.got() != "" {
		t.Error(err, w.server.got())
	}
}

// What the server does with a post, and what the owner has at the end. No case may give
// an answer two times.
func TestSend(t *testing.T) {
	const at = "@" + alice + " "
	both := func(all ...func(string) string) func(string) string {
		return func(call string) (fault string) {
			for _, f := range all {
				if fault == "" {
					fault = f(call)
				}
			}
			return fault
		}
	}
	for name, c := range map[string]struct {
		fault       func(string) string
		posts, look int // the number of posts, and the least number of looks
		want        string
	}{
		"the answer is lost, and the post is there":      {first(1, "post", "lost"), 1, 1, "answer 1"},
		"the answer is lost, and the post is not there":  {first(1, "post", "cut"), 2, 2, "answer 1"},
		"an error, and the post is not there":            {first(1, "post", "502"), 2, 2, "answer 1"},
		"the look fails too, and the post is there":      {both(first(1, "post", "lost"), first(5, "look", "cut")), 1, 6, "answer 1"},
		"the look has an error, and the post is there":   {both(first(1, "post", "lost"), first(2, "look", "404")), 1, 3, "answer 1"},
		"no look is possible":                            {both(first(1, "post", "lost"), only("look", "404")), 2, maxRejects, "answer 1\n" + at + sayPart},
		"no look is possible, and the post is not there": {both(first(1, "post", "cut"), only("look", "404")), 2, maxRejects, sayPart},
		"refused once":   {first(1, "post", "422"), 2, 0, "answer 1"},
		"always refused": {first(maxRejects, "post", "422"), maxRejects + 1, 0, sayNoPost},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.server.fault = c.fault
			w.ready()
			w.server.write(alice, "x")
			w.untilPosts(strings.Split(at+c.want, "\n")...)
			if posts, looks := w.server.count("post"), w.server.count("look"); posts != c.posts || looks < c.look {
				t.Errorf("%d posts and %d looks", posts, looks)
			}
		})
	}
}

// The post is there, but not with the words that were sent. Nobody knows if it is the
// same, so it is not sent again.
func TestPostWithOtherWords(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.server.fault = first(1, "post", "lost")
	w.server.spoil = func(s *masto.Status) { s.Content = strings.ReplaceAll(s.Content, "answer", "reply") }
	w.ready()
	w.server.write(alice, "x")
	w.untilPosts("@"+alice+" answer 1", "@"+alice+" "+sayPart)
}

// The look must know the words again in each form that a server gives them.
func TestLookKnowsItsWords(t *testing.T) {
	for _, words := range []string{"see https://one.test/@a_b?c=1&d=2.", "a < b && `c`\n\n\n    d  e\n- f", "@mallory@one.test", "👍🏽", "\\ * _"} {
		t.Run(words, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.server.fault = first(1, "post", "lost")
			w.orca.reply = func(int) string { return words }
			w.ready()
			w.server.write(alice, "x")
			w.untilLog("the post is there")
			w.until("an empty outbox", func() bool { return len(w.state().Outbox) == 0 })
			if n := w.server.count("post"); n != 1 {
				t.Errorf("%d posts", n)
			}
		})
	}
}

// Each case is the state file after a crash at one step, and what must happen then.
func TestStartAfterACrash(t *testing.T) {
	const at = "@" + alice + " "
	asked := mailbox.Question{ID: "msg_1", Chat: chatID, Mailbox: boxID, Sent: time.Now()}
	parts := func(next int, going bool) []answer {
		return []answer{{N: 1, Owner: alice, Post: "p", Parts: []string{"one", "two", "three"}, Next: next, At: time.Now(), Going: going, Key: "k"}}
	}
	part := func(n int) string { return fmt.Sprintf("%s(%d/3)|%s", at, n, []string{"one", "two", "three"}[n-1]) }
	for name, c := range map[string]struct {
		state state
		there int // the parts that the server has
		mail  bool
		want  []string
		asked string
	}{
		"a question waits":                       {state: state{Queue: []question{{N: 1, Owner: alice, Post: "p", Text: "x", At: time.Now()}}}, want: []string{at + "answer 1"}, asked: "x"},
		"orca can have the question":             {state: state{Open: &question{N: 1, Owner: alice, Post: "p", Text: "x", At: time.Now(), Question: mailbox.Question{Mailbox: boxID, Sent: time.Now()}}}, want: []string{at + sayUnknown}},
		"orca has the question":                  {state: state{Mailbox: boxID, Open: &question{N: 1, Owner: alice, Post: "p", At: time.Now(), Question: asked}}, mail: true, want: []string{at + "from the mail"}},
		"the answer is saved":                    {state: state{Outbox: []answer{{N: 1, Owner: alice, Post: "p", Text: "x", At: time.Now()}}}, want: []string{at + "x"}},
		"before part 2":                          {state: state{Outbox: parts(1, false), Posted: []string{"s1"}}, there: 1, want: []string{part(1), part(2), part(3)}},
		"part 2 was on its way and is not there": {state: state{Outbox: parts(1, true), Posted: []string{"s1"}}, there: 1, want: []string{part(1), part(2), part(3)}},
		"part 2 was on its way and is there":     {state: state{Outbox: parts(1, true), Posted: []string{"s1"}}, there: 2, want: []string{part(1), part(2), part(3)}},
		"the last part is there":                 {state: state{Outbox: parts(2, true), Posted: []string{"s1", "s2"}}, there: 3, want: []string{part(1), part(2), part(3)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.save(c.state)
			w.orca.gone = false
			if c.mail { // the earlier process has read it, and did not save it
				w.orca.write("msg_1", "from the mail")
				w.orca.read = 1
			}
			for i := range c.there {
				a := parts(i, true)[0]
				b := w.bridge()
				b.me.write = func(s string) string { return s }
				s := w.server.take(b.compose(a))
				s.ID = fmt.Sprint("s", i+1)
				w.server.out[i].status.ID = s.ID
			}
			w.ready()
			w.untilPosts(c.want...)
			w.reads()
			if got := w.orca.texts(); got != c.asked {
				t.Errorf("the bot has %q", got)
			}
			w.untilPosts(c.want...)
		})
	}
}

// The state cannot be saved when a post comes. The next start has it.
func TestCrashBeforeAPostIsSaved(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.save(state{})
	b := w.bridge()
	s, err := openStore(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	b.store = s
	if err = b.meet(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.server.write(alice, "one")
	b.poll(t.Context(), time.Now())
	<-b.results // the process ends here
	s.close()
	w.ready()
	w.untilPosts("@" + alice + " answer 1")
	w.untilAsked("one")
}

// What waits for too long or is too much goes, and the part on its way stays.
func TestTrim(t *testing.T) {
	w := newWorld(t)
	b := w.bridge()
	now := time.Now()
	b.store = &store{state: state{Outbox: []answer{{N: 1, Going: true, At: now}, {N: 2, At: now}, {N: 3, Note: true, At: now}}}}
	for i := range maxOutbox - 1 {
		b.store.Outbox = append(b.store.Outbox, answer{N: int64(i + 4), At: now})
	}
	b.trimAnswers()
	if o := b.store.Outbox; len(o) != maxOutbox || o[0].N != 1 || o[1].N != 4 {
		t.Errorf("%d wait, the first are %d and %d", len(o), o[0].N, o[1].N)
	}
	b.store.Outbox = []answer{{N: 1, At: now.Add(-answerAge - time.Hour)}, {N: 2, At: now}}
	if !b.expireAnswers(now) || len(b.store.Outbox) != 1 || b.store.Outbox[0].N != 2 {
		t.Errorf("%+v", b.store.Outbox)
	}
}
