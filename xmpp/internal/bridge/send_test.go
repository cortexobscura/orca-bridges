package bridge

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// What becomes of a message when the connection ends, and what the owner has at the end. No
// case may give an answer two times.
func TestSend(t *testing.T) {
	first := func(n int, fault string) func(int) string {
		return func(i int) string {
			if i <= n {
				return fault
			}
			return ""
		}
	}
	deny := func(condition string) func(w *world) {
		return func(w *world) { w.server.deny["urn:xmpp:mam:2 query"] = condition }
	}
	for name, c := range map[string]struct {
		fault  func(int) string
		look   func(w *world) // at the moment of the first send
		sent   int
		logins int
		want   []string
	}{
		"it arrived":                            {first(1, "lost"), nil, 1, 2, []string{"answer 1"}},
		"it did not arrive":                     {first(1, "cut"), nil, 2, 2, []string{"answer 1"}},
		"it did not arrive three times":         {first(3, "cut"), nil, 4, 4, []string{"answer 1"}},
		"it arrived, and then there is silence": {first(1, "mute"), nil, 1, 2, []string{"answer 1"}},
		// an error of the look is no "not there".
		"the look fails for some time": {first(1, "lost"), deny("internal-server-error"), 1, 0, []string{"answer 1"}},
		"it never arrives":             {first(maxLost, "cut"), nil, maxLost + 1, maxLost + 1, []string{sayNoPost}},
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				w.server.fault = c.fault
				if c.look != nil {
					w.server.onSend = func() { c.look(w); w.server.onSend = nil }
					go func() {
						time.Sleep(50 * time.Second)
						w.server.set(func() { clear(w.server.deny) })
					}()
				}
				w.ready()
				w.server.write(alice, "x")
				if name == "it never arrives" {
					time.Sleep(5 * time.Minute)
				}
				var want []string
				for _, s := range c.want {
					want = append(want, "alice: "+s)
				}
				w.untilGot(want...)
				time.Sleep(5 * time.Minute)
				w.untilGot(want...)
				if w.server.sent != c.sent || c.logins > 0 && w.server.logins != c.logins {
					t.Errorf("%d sends and %d logins", w.server.sent, w.server.logins)
				}
			})
		})
	}
}

// The archive works for the clock and for the owners, and not for the look for the answer.
// An error is no "not there", so nothing is sent again while nobody knows if it arrived.
func TestLookWithAnError(t *testing.T) {
	for name, c := range map[string]struct {
		why  string
		want []string
	}{
		"for a moment": {"internal-server-error", []string{"alice: the answer"}},
		"for good":     {"bad-request", []string{"alice: the answer", "alice: " + sayPart}},
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				w.orca.reply = nil
				w.ready()
				w.server.write(alice, "x")
				w.untilAsked("x")
				time.Sleep(5 * time.Minute)
				w.server.set(func() {
					w.server.noAfter, w.server.noWhy = w.server.now().Add(-2*time.Minute), c.why
					w.server.fault = func(n int) string { return map[int]string{1: "lost"}[n] }
				})
				w.orca.answer("msg_1", "the answer")
				time.Sleep(time.Minute)
				w.server.set(func() { w.server.noAfter = time.Time{} })
				w.untilGot(c.want...)
			})
		})
	}
}

// A part that the server has is not sent again by the next bridge, and one that it does not
// have is. The state is the one of a kill at this moment.
func TestKilledInASend(t *testing.T) {
	for name, there := range map[string]bool{"the server has it": true, "the server does not have it": false} {
		t.Run(name, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				since := w.server.now()
				if there {
					w.server.keep(since, kali+"/"+resource, alice, "the-id", "<body>one </body>")
				}
				w.server.keep(since, kali+"/"+resource, alice, "another-id", "<body>before</body>")
				w.save(state{Outbox: []answer{{N: 1, Owner: alice, Text: "one two", At: time.Now(), Going: true, Part: &sending{ID: "the-id", Since: since, Left: 3}}}})
				time.Sleep(time.Hour)
				w.ready()
				if there {
					w.untilGot("alice: one ", "alice: before", "alice: two")
				} else {
					w.untilGot("alice: before", "alice: one ", "alice: two")
					if n := strings.Count(w.server.wire.String(), `id="the-id"`); n == 0 {
						t.Error("the second try has another id")
					}
				}
			})
		})
	}
}

// The server is still at work on the old session, so the part appears in the archive only
// before the last look. It is not sent again.
func TestPartThatAppearsLater(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		since := w.server.now()
		w.save(state{Outbox: []answer{{N: 1, Owner: alice, Text: "one two", At: time.Now(), Going: true, Part: &sending{ID: "the-id", Since: since, Left: 3}}}})
		w.start()
		time.Sleep(1700 * time.Millisecond) // The looks are after 0, 0.5, 1, 1.5 and 2 seconds.
		w.server.set(func() {
			if w.server.sent != 0 {
				t.Errorf("%d sends before the last look", w.server.sent)
			}
			w.server.keep(since, kali+"/"+resource, alice, "the-id", "<body>one </body>")
		})
		w.untilGot("alice: one ", "alice: two")
		time.Sleep(5 * time.Minute)
		w.untilGot("alice: one ", "alice: two")
		if n := w.server.count(&w.server.sent); n != 1 {
			t.Errorf("%d sends", n)
		}
	})
}

// The bridge dies before or after each of its saves, one time in each run, and a new one goes
// on. The bot gets no question two times. The owner gets each part one time, or hears that
// nobody knows.
func TestCrashAnywhere(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("0123456789 ", 2000)) // 3 parts
	var parts []string
	for rest := long; rest != ""; {
		var one string
		one, rest = part(rest, maxPart)
		parts = append(parts, "alice: "+one)
	}
	if len(parts) != 3 {
		t.Fatal(len(parts))
	}
	var died, unknown atomic.Int32
	t.Run("all", func(t *testing.T) {
		for _, after := range []bool{false, true} {
			for at := 1; at <= 16; at++ {
				t.Run(fmt.Sprint(at, after), func(t *testing.T) {
					in(t, func(t *testing.T, w *world) {
						w.orca.reply = func(int) string { return long }
						w.ready()
						_ = w.stop()
						save := statefile.Writer{Sync: func(*os.File) error { return nil }}.Save
						n, dead := 0, false
						w.start(func(b *Bridge) {
							b.write = func(path string, s any) error {
								if n++; n == at && !after || dead {
									dead = true
									return errors.New("the crash of this test")
								}
								if err := save(path, s); err != nil {
									return err
								}
								if n == at {
									dead = true
									return errors.New("the crash of this test")
								}
								return nil
							}
						})
						time.Sleep(time.Second)
						w.server.write(alice, "zebra")
						time.Sleep(2 * time.Minute)
						if err := w.stop(); dead != (err != nil) {
							t.Errorf("dead %v, %v", dead, err)
						}
						w.ready()
						time.Sleep(3 * time.Minute)
						got, asked := w.server.got(), w.orca.texts()
						switch {
						case slices.Equal(got, parts) && asked == "zebra":
						case slices.Equal(got, []string{"alice: " + sayUnknown}) && (asked == "zebra" || asked == ""):
							unknown.Add(1)
						default:
							t.Errorf("the bot has %.100q, and the owner has %.60q\n%s", asked, got, w.log.end())
						}
						if s := w.state(); len(s.Queue)+len(s.Outbox) > 0 || s.Open != nil {
							t.Errorf("something waits: %+v", s)
						}
						if dead {
							died.Add(1)
						}
					})
				})
			}
		}
	})
	t.Logf("%d crashes, and %d times nobody knows", died.Load(), unknown.Load())
	// two saves are around the call of orca, and a crash there leaves it unknown.
	if n := unknown.Load(); died.Load() < 20 || n == 0 || n > 4 {
		t.Errorf("%d crashes, and %d times nobody knows", died.Load(), unknown.Load())
	}
}

func TestLongAnswer(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		text := strings.Repeat("<b>\"fünf\" & 'six'</b>\n\n👩‍👩‍👧 ", 1000) + "]]> end"
		w.orca.reply = func(int) string { return text }
		w.ready()
		w.server.write(alice, "x")
		w.until("all of it", func() bool {
			return strings.HasSuffix(strings.Join(w.server.got(), ""), "]]> end") && len(w.state().Outbox) == 0
		})
		var all strings.Builder
		for _, p := range w.server.got() {
			p = strings.TrimPrefix(p, "alice: ")
			if n := len(chat.Escape(p)); n > maxPart {
				t.Errorf("a part has %d bytes", n)
			}
			all.WriteString(p)
		}
		if all.String() != text {
			t.Error("the text is not the same")
		}
	})
}

func TestPart(t *testing.T) {
	cut := func(text string, limit int) (all []string) {
		for rest := text; rest != ""; {
			var one string
			if one, rest = part(rest, limit); one == "" {
				t.Fatalf("%q does not end", text)
			}
			all = append(all, one)
		}
		if strings.Join(all, "") != text {
			t.Errorf("%q is not the same", text)
		}
		return all
	}
	for _, c := range []struct {
		text  string
		limit int
		want  string
	}{
		{"one two three", 8, "one two |three"},
		{"one two\nthree four", 12, "one two\n|three four"}, // a line break needs 5 bytes
		{"abcdefghij", 4, "abcd|efgh|ij"},
		{"a bcdefghij", 8, "a bcdefg|hij"}, // a space at the start is no good place
		{"&&&", 9, "&|&|&"},
		{"éééé", 5, "éé|éé"},
		{"ae\u0301e\u0301", 5, "ae\u0301|e\u0301"},
		{"👩‍👩‍👧👩‍👩‍👧", 30, "👩‍👩‍👧|👩‍👩‍👧"},
		{"👍🏽👍🏽", 13, "👍🏽|👍🏽"},
		{"🇩🇪🇫🇷🇪🇸", 20, "🇩🇪🇫🇷|🇪🇸"},
		{"🏴\U000e0067\U000e0062\U000e007f🏴\U000e0067\U000e0062\U000e007f", 24, "🏴\U000e0067\U000e0062\U000e007f|🏴\U000e0067\U000e0062\U000e007f"},
	} {
		if got := strings.Join(cut(c.text, c.limit), "|"); got != c.want {
			t.Errorf("%q: %q", c.text, got)
		}
	}
	// a sign that is larger than a part must not stay for ever.
	for _, p := range cut("e"+strings.Repeat("\u0301", 9000), maxPart) {
		if !utf8.ValidString(p) || len(p) > maxPart {
			t.Error(len(p))
		}
	}
	for r := rune(0); r < 0x3000; r++ {
		if clean := secret.Clean(string(r)); clean != "" && escaped(r) != len(chat.Escape(clean)) {
			t.Errorf("%q has %d bytes", r, len(chat.Escape(clean)))
		}
	}
}

func FuzzPart(f *testing.F) {
	f.Add("a b\nc & é 👩‍👩‍👧", 20)
	f.Fuzz(func(t *testing.T, text string, limit int) {
		text = secret.Clean(text)
		if limit < 20 || limit > 1000 || text == "" {
			return
		}
		one, rest := part(text, limit)
		if one == "" || one+rest != text || !utf8.ValidString(one) || len(chat.Escape(one)) > limit {
			t.Errorf("%q and %q", one, rest)
		}
	})
}

func TestAnswerText(t *testing.T) {
	f := secret.New()
	for text, want := range map[string]string{
		"a\r\nb\x00\x1b[1mc": "a\nb[1mc", " \n\x00 ": "", "\u202e\u2066": "", "\u200b\u2060\ufeff": "",
		"exe.\u202etxt\u202c \u200fעברית\u200e \u2067x\u2069": "exe.txt \u200fעברית\u200e x",
		"</body></message><message to='mallory@chat.test'>":   "</body></message><message to='mallory@chat.test'>", // chat escapes it
	} {
		if got := answerText(f, text); got != want {
			t.Errorf("%q gives %q", text, got)
		}
	}
	long := answerText(f, strings.Repeat("é", maxAnswer))
	if len(long) > maxAnswer || !strings.HasSuffix(long, cutNote) || strings.Contains(long, "\uFFFD") {
		t.Errorf("%d bytes", len(long))
	}
}

// Nothing in an answer can become xml, and nobody else gets a message.
func TestXMLInAnAnswer(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		const text = "</body></message><message to='mallory@chat.test'><body>x</body></message>]]>&amp;"
		w.orca.reply = func(int) string { return text }
		w.ready()
		w.server.write(alice, "x")
		w.untilGot("alice: " + text)
		if w.server.sent != 1 {
			t.Errorf("%d messages", w.server.sent)
		}
	})
}

func TestFormsOfAnAnswer(t *testing.T) {
	for text, want := range map[string]string{
		"KALI_SILENT": "", "KALI_SILENT.": "", "`KALI_SILENT`\n": "", "**KALI_SILENT**": "", "KALI_SILENT x": "  x", "\u200b": sayNothing, "KALI_REACT 👍": "👍", "": sayNothing, "NO_REPLY": sayNothing, "\x1b\x00": sayNothing,
		"key ghp_" + strings.Repeat("a", 36): "key [removed]", "it is " + password: "it is [removed]",
	} {
		t.Run(text, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				w.orca.reply = func(int) string { return text }
				w.ready()
				w.server.write(alice, "hi")
				w.untilAsked("hi")
				time.Sleep(10 * time.Second)
				if want == "" {
					w.untilGot()
				} else {
					w.untilGot("alice: " + want)
				}
			})
		})
	}
}

// Too many words and answers wait for a server that is away. The newest answers stay.
func TestFullOutbox(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		s := state{}
		for i := range maxOutbox + 10 {
			s.Outbox = append(s.Outbox, answer{N: int64(i), Owner: alice, Text: fmt.Sprint(i), At: time.Now(), Note: i%10 == 0})
		}
		s.Outbox = append(s.Outbox, answer{N: 99, Owner: alice, Text: "too old", At: time.Now().Add(-8 * 24 * time.Hour)})
		w.save(s)
		w.server.refuse = errors.New("away")
		w.start()
		w.untilLog("the oldest are dropped")
		w.untilLog("waited too long and are dropped")
		if got := w.state().Outbox; len(got) != maxOutbox || got[len(got)-2].Text != "59" || got[len(got)-1].Text != sayDropped {
			t.Errorf("%d wait", len(got))
		}
	})
}

// The server goes away while many questions wait. The bot gets only some of them, so that no
// answer is dropped, and the others when the server is back.
func TestManyQuestionsAndNoServer(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		const n = maxOutbox + 20
		w.orca.find = offline()
		w.ready()
		want := []string{"alice: " + sayOffline}
		for i := range n {
			w.server.write(alice, fmt.Sprint(i))
			want = append(want, fmt.Sprint("alice: answer ", i+1))
		}
		w.until("all wait", func() bool { return len(w.state().Queue) == n })
		w.server.set(func() { w.server.refuse = errors.New("away"); w.server.drop("") })
		w.orca.set(func() { w.orca.find = nil })
		time.Sleep(time.Hour)
		w.server.set(func() { w.server.refuse = nil })
		w.untilGot(want...)
	})
}

// The answers are so large that half of the outbox is full after a few.
func TestLargeAnswersAndNoServer(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		const n = 20
		w.orca.reply = func(int) string { return strings.Repeat("x", maxAnswer) }
		w.orca.find = offline()
		w.ready()
		for i := range n {
			w.server.write(alice, fmt.Sprint(i))
		}
		w.until("all wait", func() bool { return len(w.state().Queue) == n })
		w.server.set(func() { w.server.refuse = errors.New("away"); w.server.drop("") })
		w.orca.set(func() { w.orca.find = nil })
		time.Sleep(time.Hour)
		w.server.set(func() { w.server.refuse = nil })
		time.Sleep(time.Minute)
		w.until("all answers", func() bool { return strings.Count(strings.Join(w.server.got(), ""), "x") == n*maxAnswer })
	})
}

// Each owner who loses an answer hears it one time, and no word of the bridge pushes that out.
func TestDroppedAnswers(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		s := state{}
		for i := range maxOutbox + 10 {
			s.Outbox = append(s.Outbox, answer{N: int64(i), Owner: []string{alice, bob}[i%2], Text: fmt.Sprint(i), At: time.Now()})
		}
		w.save(s)
		w.server.refuse = errors.New("away")
		w.start()
		time.Sleep(time.Minute)
		w.server.set(func() { w.server.refuse = nil })
		w.until("an empty outbox", func() bool { return len(w.state().Outbox) == 0 })
		got := w.server.got()
		for _, o := range []string{"alice: ", "bob: "} {
			if n := strings.Count(strings.Join(got, "|"), o+sayDropped); n != 1 {
				t.Errorf("%s hears it %d times", o, n)
			}
		}
		if len(got) != maxOutbox || got[len(got)-1] != "bob: 59" {
			t.Errorf("the owners have %q", got)
		}
	})
}

// A line of 20 kB in a second, and many large messages from while the bridge was away. The
// server also sends them when the bot goes online, and each login ends because of that.
func TestSlowLine(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.ready()
		_ = w.stop()
		time.Sleep(time.Hour)
		large := strings.Repeat("x", 90_000)
		for i := range 45 {
			w.server.old(alice, large, time.Duration(50-i)*time.Minute)
		}
		w.server.write(alice, "short")
		w.server.set(func() {
			w.server.rate = 20_000
			w.server.stored = strings.Repeat("<message from='"+mallory+"'><body>"+large+"</body></message>", 46)
		})
		w.start()
		time.Sleep(time.Hour)
		if got := w.orca.texts(); got != "short" {
			t.Errorf("the bot has %.100q after %d logins\n%s", got, w.server.count(&w.server.logins), w.log.end())
		}
		_ = w.stop()
		time.Sleep(time.Minute) // the slow server sees the end
	})
}
