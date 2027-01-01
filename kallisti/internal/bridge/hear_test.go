package bridge

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/bottext"
)

// natural gives a world whose bridge also takes messages with no address.
func natural(t *testing.T, mode string) *world {
	w := newWorld(t, mode)
	w.cfg.Unaddressed = true
	return w
}

func (w *world) logs(n int, part string) {
	w.t.Helper()
	w.eventually(fmt.Sprintf("%d times %q in the log", n, part), func() bool { return strings.Count(w.log.String(), part) >= n })
}

// settled reports whether no question is open, late or waiting. One whose turn
// ended stays for a late answer.
func (w *world) settled() bool {
	return w.idle() && !slices.ContainsFunc(w.saved().Late, func(q question) bool { return !q.Ended })
}

// asked is the JSON part of a question.
type asked struct {
	Clear  bool   `json:"clearly_addressed"`
	Text   string `json:"text"`
	Recent []said `json:"recent_messages"`
}

func (w *world) asked(n int) asked {
	w.t.Helper()
	w.eventually(fmt.Sprint(n, " questions"), func() bool { return len(w.questions()) >= n })
	var a asked
	q := w.questions()[n-1]
	if err := json.Unmarshal([]byte(q[strings.LastIndex(strings.TrimSpace(q), "\n"):]), &a); err != nil {
		w.t.Fatal(err)
	}
	return a
}

func TestUnaddressedRules(t *testing.T) {
	const ours, other = 50, 51
	c := defaults()
	c.Username, c.Channel, c.Users = "kali", channel, []User{{owner, roleOwner}, {member, roleMember}}
	for _, x := range []struct {
		text  string
		reply int64
		by    string
	}{
		{"i wish kali would improve her ability to infer when i need something", 0, byNone},
		{"i wonder if kali will respond to this?", 0, byNone},
		{"what is the status, kali?", 0, byNone},
		{"kali?", 0, byNone},
		{"lunch?", 0, byNone},
		{"ask @bob about it", 0, byNone},
		{"@", 0, byNone},

		{"@bob what is the status?", 0, ""},
		{"hey @bob, kali is slow", 0, ""},
		{"> a quote\n@bob look", 0, ""},
		{"@bob look", ours, ""},
		{"yes, i agree", other, ""},
		{"is that right, kali?", other, ""},
		{" \n", 0, ""}, // an image alone
		{"", ours, ""},

		{"@bob ask @kali", 0, "mention"},
		{"is that right, @kali?", other, "mention"},
		{"kali, is that right?", other, "name"},
		{"and this?", ours, "reply"},
	} {
		m := message(100, owner, x.text)
		if x.reply != 0 {
			replyTo(m, x.reply)
		}
		if _, by, why := gate(c, []int64{ours}, decoded(t, m)); by != x.by || (by == "") != (why != "") {
			t.Errorf("%q, reply to %d: got %q, %q", x.text, x.reply, by, why)
		}
		if x.by != byNone {
			continue
		}
		for name, change := range map[string]func(map[string]any){
			"member":       func(m map[string]any) { m["authorId"] = member },
			"stranger":     func(m map[string]any) { m["authorId"], m["author"] = stranger, "mia" },
			"kali":         func(m map[string]any) { m["authorId"], m["bot"] = kali, true },
			"bot":          func(m map[string]any) { m["bot"] = true },
			"webhook":      func(m map[string]any) { m["webhook"] = 5 },
			"not verified": func(m map[string]any) { m["verified"] = false },
			"no author":    func(m map[string]any) { delete(m, "authorId") },
			"edited":       func(m map[string]any) { m["edited"] = 1 },
			"other place":  func(m map[string]any) { m["channel"] = 8 },
		} {
			m := message(100, owner, x.text)
			change(m)
			if _, by, why := gate(c, []int64{ours}, decoded(t, m)); by != "" || why == "" {
				t.Errorf("%q, %s: accepted by %q", x.text, name, by)
			}
		}
		off := c
		off.Unaddressed = false
		if _, by, _ := gate(off, nil, decoded(t, m)); by != "" {
			t.Errorf("%q: accepted with the switch off", x.text)
		}
	}
}

func TestUnaddressedMessageGetsAnAnswer(t *testing.T) {
	t.Parallel()
	w := natural(t, "answer")
	w.cfg.Allowed, w.cfg.Users = nil, []User{{owner, roleOwner}, {member, roleMember}}
	path := w.recorded()
	stop := w.begin(w.bridge(false))
	// No other person can start a turn, addressed or not.
	w.server.say(message(11, member, "kali? "+marker))
	w.server.say(message(12, stranger, "kali? "+marker))
	w.server.say(with(message(13, kali, "kali? "+marker), "bot", true))
	m := message(20, owner, "what is the status, kali?")
	w.server.say(m)
	w.server.event("message", m)
	w.expect("answer 1")
	if a := w.asked(1); a.Clear || a.Text != "what is the status, kali?" || len(a.Recent) != 0 {
		t.Errorf("got %+v", a)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	w.begin(w.bridge(false)) // It reads the history again.
	w.server.say(message(21, owner, "@kali one more"))
	w.expect("answer 1", "answer 2")
	if n := len(w.questions()); n != 2 || !w.asked(2).Clear {
		t.Errorf("the bot got %d questions", n)
	}
	if r := w.server.reacts(); !slices.Equal(r, []string{"21 " + received}) {
		t.Errorf("reactions %q", r)
	}
	if strings.Contains(read(t, path), marker) {
		t.Error("orca got the text of another person")
	}
}

// A bot that does not answer, and each failure, leaves no sign in the channel.
func TestUnaddressedMessageStaysSilent(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ mode, answer, log string }{
		"form":           {"answer", silentForm, "stays silent"},
		"form, space":    {"answer", " " + silentForm + "\n", "stays silent"},
		"small letters":  {"answer", "kali_silent", "stays silent"},
		"with a reason":  {"answer", silentForm + " - this is not for me", "stays silent"},
		"in code":        {"answer", "`" + silentForm + "`", "stays silent"},
		"no emoji":       {"answer", reactForm, "nothing to post"},
		"unknown emoji":  {"answer", reactForm + " " + received, "nothing to post"},
		"two emoji":      {"answer", reactForm + " 👍 👍", "nothing to post"},
		"emoji and text": {"answer", reactForm + " 👍 done", "nothing to post"},
		"no reply":       {"answer", "NO_REPLY", "nothing to post"},
		"only in chat":   {"notice", "", "ended with no answer"},
		"uncertain":      {"timeout", "", "send failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := natural(t, "answer")
			w.begin(w.bridge(false))
			w.set(func(o *orcaWorld) { o.Mode, o.Answers = c.mode, []string{c.answer} })
			w.server.say(message(11, owner, "kali?"))
			w.logs(1, c.log)
			w.eventually("settled", w.settled)
			if p, r := w.server.texts(), w.server.reacts(); len(p)+len(r) != 0 {
				t.Errorf("posts %q, reactions %q", p, r)
			}
			if strings.Contains(w.log.String(), "stays silent") != (c.log == "stays silent") {
				t.Errorf("the log says the wrong thing:\n%s", w.log)
			}
		})
	}
}

func TestReactionAsAnswer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		text   string
		status int
		posts  []string
		reacts []string
	}{
		"clear":           {"@kali thanks", 204, nil, []string{"11 " + received, "11 ❤️"}},
		"unsure":          {"thanks!", 204, nil, []string{"11 ❤️"}},
		"clear, refused":  {"@kali thanks", 403, []string{"❤️"}, []string{"11 " + received, "11 ❤️"}},
		"unsure, refused": {"thanks!", 403, nil, []string{"11 ❤️"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := natural(t, "answer")
			w.server.reactStatus = c.status
			w.set(func(o *orcaWorld) { o.Answers = []string{reactForm + " ❤️\n"} })
			w.begin(w.bridge(false))
			w.server.say(message(11, owner, c.text))
			w.logs(1, "answer is a reaction")
			w.eventually("settled", w.settled)
			if p, r := w.server.texts(), w.server.reacts(); !slices.Equal(p, c.posts) || !slices.Equal(r, c.reacts) {
				t.Errorf("posts %q, reactions %q", p, r)
			}
		})
	}
}

// A clear address always gets an answer, and never the words of the forms.
func TestFormsAreNeverPosted(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.set(func(o *orcaWorld) { o.Answers = []string{silentForm, "Done. " + reactForm + " 👍"} })
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali one"))
	w.expect(sayNothing)
	w.server.say(message(12, owner, "@kali two"))
	w.expect(sayNothing, "Done.   👍")
	for _, text := range []string{"kali_KALI_SILENTsilent", "KALI_\x00REACT x", "KALI_SILENTLY yours"} {
		if got := strings.Join(split(text, 100), ""); bottext.FormWord.MatchString(got) {
			t.Errorf("%q: got %q", text, got)
		}
	}
}

// The bot is busy with a message that may not be for it. A clear question does
// not wait for that, and the late answer still comes.
func TestUnaddressedMessageBlocksNothing(t *testing.T) {
	t.Parallel()
	w := natural(t, "silent")
	w.cfg.Limits.Queue, w.cfg.Limits.PerMinute = 1, 1
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "please merge it"))
	w.eventually("sent", func() bool { return len(w.saved().Late) == 1 })
	w.server.say(message(12, owner, "one more with no address")) // One is enough.
	w.logs(1, "question refused")
	w.set(func(o *orcaWorld) { o.Mode = "answer" })
	w.server.say(message(13, owner, "@kali status")) // Its rate and queue are free.
	w.expect("answer 2")
	w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, answerMail(1, "merged")) })
	w.expect("answer 2", "merged")
	if r := w.server.reacts(); !slices.Equal(r, []string{"13 " + received}) {
		t.Errorf("reactions %q", r)
	}
}

func TestClearQuestionGoesFirst(t *testing.T) {
	t.Parallel()
	w := natural(t, "answer")
	w.seed(func(s *state) {
		s.Queue = []question{{Message: 5, User: owner, Text: "unsure", Unsure: true, At: time.Now()}, {Message: 6, User: owner, Text: "clear", At: time.Now()}}
	})
	w.begin(w.bridge(false))
	w.expect("answer 1", "answer 2")
	if a, b := w.asked(1), w.asked(2); a.Text != "clear" || !a.Clear || b.Text != "unsure" || b.Clear {
		t.Errorf("got %+v, then %+v", a, b)
	}
}

// A clear question can also come while the bridge looks at orca for another.
func TestClearQuestionOvertakes(t *testing.T) {
	t.Parallel()
	w := natural(t, "answer")
	w.begin(w.bridge(false))
	w.steps("chats", step{Until: "go"})
	before := len(w.calls("chats"))
	w.server.say(message(11, owner, "unsure"))
	w.eventually("the look at orca", func() bool { return len(w.calls("chats")) > before })
	w.server.say(message(12, owner, "@kali clear"))
	w.eventually("both wait", func() bool { return len(w.saved().Queue) == 2 })
	w.release("go")
	w.expect("answer 1", "answer 2")
	if a := w.asked(1); a.Text != "clear" {
		t.Errorf("the first question is %+v", a)
	}
}

func TestUnaddressedRate(t *testing.T) {
	t.Parallel()
	w := natural(t, "answer")
	w.cfg.Limits.UnaddressedPerMinute = 2
	w.begin(w.bridge(false))
	for i := range 4 {
		w.server.say(message(int64(11+i), owner, "talk"))
		w.logs(i+1, "msg=\"question ")
		w.eventually("settled", w.settled)
	}
	w.logs(2, `question refused" message=1`)
	w.server.say(message(20, owner, "@kali hi"))
	w.expect("answer 1", "answer 2", "answer 3")
}

func TestUnaddressedQuestionAfterTheSwitch(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.seed(func(s *state) {
		s.Queue = []question{{Message: 5, User: owner, Text: "unsure", Unsure: true, At: time.Now()}}
	})
	w.begin(w.bridge(false))
	w.eventually("dropped", w.settled)
	if n := len(w.questions()) + len(w.server.texts()); n != 0 {
		t.Errorf("%d questions and posts", n)
	}
}

// The bridge is stopped at each save, as in TestRestartBetweenEachStep.
func TestUnaddressedRestart(t *testing.T) {
	t.Parallel()
	for _, after := range []bool{false, true} {
		// Saves: start, accepted, sending, sent, silent.
		for n := 1; n <= 5; n++ {
			t.Run(fmt.Sprintf("after=%v/save=%d", after, n), func(t *testing.T) {
				t.Parallel()
				w := natural(t, "answer")
				w.set(func(o *orcaWorld) { o.Answers = []string{silentForm, "a second send"} })
				if err := w.begin(w.bridge(false))(); err != nil {
					t.Fatal(err)
				}
				w.server.say(message(11, owner, "kali?"))
				b := w.bridge(false)
				s, err := openStore(w.cfg)
				if err != nil {
					t.Fatal(err)
				}
				saves := 0
				s.hook = func(write func() error) error {
					saves++
					if saves < n || saves == n && after {
						if err := write(); err != nil || saves < n {
							return err
						}
					}
					return errStopped
				}
				b.store = s
				if err = b.Run(t.Context()); err != errStopped {
					t.Fatalf("no stop at save %d: %v", n, err)
				}
				w.begin(w.bridge(false))
				w.eventually("handled", func() bool { s := w.saved(); return s.isHandled(11) && w.settled() })
				if q, p := w.questions(), w.server.texts(); len(q) > 1 || len(p) != 0 {
					t.Errorf("%d questions, posts %q", len(q), p)
				}
			})
		}
	}
}

func TestOneThoughtInSeveralMessages(t *testing.T) {
	t.Parallel()
	w := natural(t, "answer")
	w.cfg.Allowed = []uint32{owner, friend}
	w.cfg.Limits.PerMinute = 1
	b := w.bridge(false)
	b.quiet = testQuiet
	stop := w.begin(b)
	w.typing.Store(true)
	at := time.Now().UnixMilli()
	w.server.say(with(message(11, owner, "i look at the bridge"), "at", at))
	w.server.say(message(12, friend, "@kali mine"))
	w.server.say(with(message(13, owner, "@kali"), "at", at))
	w.server.say(with(message(14, owner, "is it ready?"), "at", at))
	w.eventually("they wait", func() bool { q := w.saved().Queue; return len(q) == 2 && q[0].Message == 14 })
	// The question is complete on disk, so a stop here loses nothing.
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	w.typing.Store(false)
	w.begin(w.bridge(false))
	w.expect("answer 1", "answer 2")
	texts := []string{w.asked(1).Text, w.asked(2).Text}
	slices.Sort(texts)
	if !slices.Equal(texts, []string{"i look at the bridge\nis it ready?", "mine"}) || !w.asked(1).Clear || !w.asked(2).Clear {
		t.Errorf("got %q", texts)
	}
	replies := []any{w.server.posts[0]["reply"], w.server.posts[1]["reply"]}
	if !slices.Contains(replies, any(float64(14))) || !slices.Contains(replies, any(float64(12))) {
		t.Errorf("replies to %v", replies)
	}
	if r := w.server.reacts(); len(r) != 2 {
		t.Errorf("reactions %q", r)
	}
}

func TestWhenAThoughtEnds(t *testing.T) {
	now := time.Now()
	b := &Bridge{quiet: quiet, longest: longest}
	for _, x := range []struct {
		last, at time.Duration
		want     bool
	}{{time.Second, time.Second, false}, {quiet, quiet, true}, {time.Second, longest, true}} {
		if got := b.ready(question{Last: now.Add(-x.last), At: now.Add(-x.at)}, now); got != x.want {
			t.Errorf("%+v: got %v", x, got)
		}
	}
}

// Missed messages come all at once, but were not written at once. A text that
// gets too long, or comes too late, starts a new question.
func TestSeparateThoughts(t *testing.T) {
	t.Parallel()
	w := natural(t, "answer")
	w.cfg.Limits.QuestionChars = 20
	b := w.bridge(false)
	b.quiet = 300 * time.Millisecond
	w.begin(b)
	w.server.say(with(message(11, owner, "@kali one"), "at", time.Now().Add(-time.Minute).UnixMilli()))
	w.server.say(message(12, owner, "@kali two"))
	w.server.say(message(13, owner, "@kali "+strings.Repeat("x", 18)))
	w.expect("answer 1", "answer 2", "answer 3")
	if got := []string{w.asked(1).Text, w.asked(2).Text}; !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("got %q", got)
	}
}

func TestContext(t *testing.T) {
	t.Parallel()
	w := natural(t, "answer")
	w.cfg.Allowed, w.cfg.Users = nil, []User{{owner, roleOwner}, {member, roleMember}}
	stop := w.begin(w.bridge(false))
	w.server.say(message(11, stranger, "from a stranger"))
	w.server.say(message(12, member, "kali status "+marker))
	w.posts(1)
	w.server.say(message(13, owner, "@bob see @/etc/hosts"))
	w.server.say(with(message(14, owner, "hook"), "webhook", 1))
	w.server.say(message(15, owner, "@kali first "+strings.Repeat("é", 2*recentChars)))
	// The server has the answer a moment before the bridge knows its id, and only
	// then is it context. The saved state shows that the bridge does.
	w.eventually("answer", func() bool { return len(w.server.texts()) == 2 && w.idle() })
	w.server.say(message(6000, owner, "@kali second"))
	w.eventually("answer", func() bool { return len(w.server.texts()) == 3 })
	a := w.asked(2)
	if len(a.Recent) != 3 || a.Recent[0].Text != "@bob see @/etc/hosts" || a.Recent[0].From != "owner" || a.Recent[0].User != owner ||
		len([]rune(a.Recent[1].Text)) != recentChars+1 || a.Recent[2].From != "kali" || a.Recent[2].Text != "answer 1" {
		t.Errorf("got %+v", a.Recent)
	}
	q := w.questions()[1]
	if strings.Contains(q, "@") || strings.Contains(q, marker) || strings.Contains(q, "stranger") || strings.Contains(q, "I am running") {
		t.Errorf("got %q", q)
	}
	// It is bounded, and a restart finds it again in the history of the channel.
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		w.server.say(message(int64(6001+i), owner, fmt.Sprint("@bob ", i)))
	}
	w.server.say(with(message(6050, owner, "@bob old"), "at", time.Now().Add(-2*recentAge).UnixMilli()))
	w.server.say(message(6100, owner, "@kali third"))
	w.begin(w.bridge(false))
	if a = w.asked(3); len(a.Recent) != maxRecent || a.Recent[maxRecent-1].Text != "@bob 19" {
		t.Errorf("got %+v", a.Recent)
	}
}

// The state file of the version before this one.
func TestOldStateFile(t *testing.T) {
	t.Parallel()
	w := natural(t, "answer")
	if err := os.MkdirAll(filepath.Dir(w.cfg.StateFile), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Format(time.RFC3339Nano)
	old := fmt.Sprintf(`{"version":1,"server":%q,"channel_id":7,"started":true,"floor":3,"bot_id":%q,"handled":[{"message_id":11,"user_id":1001,"at":%q,"asked":true}],`+
		`"queue":[{"message_id":11,"user_id":1001,"text":"waits","is_reply":true,"at":%q}],"own_messages":[40]}`, w.cfg.Server, botID, now, now)
	if err := os.WriteFile(w.cfg.StateFile, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	w.server.say(message(11, owner, "@kali waits"))
	w.begin(w.bridge(false))
	w.expect("answer 1")
	w.server.say(message(12, owner, "kali?"))
	w.expect("answer 1", "answer 2")
	if a := w.asked(1); a.Text != "waits" || !a.Clear {
		t.Errorf("got %+v", a)
	}
	// With no open work, the version before this one can read the file.
	b, err := os.ReadFile(w.cfg.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"unaddressed", "first_message_id", "message_ids", "last", "said"} {
		if strings.Contains(string(b), `"`+field+`"`) {
			t.Errorf("the state has the new field %s", field)
		}
	}
}
