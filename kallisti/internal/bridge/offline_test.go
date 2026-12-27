package bridge

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/orca"
)

// offlineNow is what the fake server's "someone" gets in an outage.
var offlineNow = defaults().offlineText("someone")

func (w *world) mode(mode string) { w.t.Helper(); w.set(func(o *orcaWorld) { o.Mode = mode }) }

// held waits until n messages wait for orca.
func (w *world) held(n int) {
	w.t.Helper()
	w.eventually(fmt.Sprint(n, " held messages"), func() bool { o := w.saved().Outage; return o != nil && len(o.Missed) == n })
}

type caughtUp struct {
	Clear bool          `json:"clearly_addressed"`
	Text  string        `json:"text"`
	Late  []lateMessage `json:"late_messages"`
	Lost  int           `json:"late_messages_lost"`
}

func (w *world) caughtUp(n int) (c caughtUp, texts []string) {
	w.t.Helper()
	w.asked(n)
	q := w.questions()[n-1]
	if err := json.Unmarshal([]byte(q[strings.LastIndex(strings.TrimSpace(q), "\n"):]), &c); err != nil {
		w.t.Fatal(err)
	}
	for _, m := range c.Late {
		texts = append(texts, m.Text)
	}
	return c, texts
}

func TestOutage(t *testing.T) {
	t.Parallel()
	w := natural(t, "offline")
	stop := w.begin(w.asService())
	w.server.say(message(11, owner, "anyone here?"))
	w.expect(offlineNow)
	w.server.say(message(12, owner, "@kali what broke?"))
	w.held(2)
	if waiting, _, _, err := Work(w.cfg); err != nil || waiting != 2 {
		t.Errorf("%d waiting, %v", waiting, err)
	}
	// A restart of the bridge is no new outage.
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	w.begin(w.asService())
	w.server.say(message(13, owner, "never mind"))
	w.held(3)
	w.mode("answer")
	w.expect(offlineNow, "answer 1")
	c, texts := w.caughtUp(1)
	if !c.Clear || c.Text != "" || c.Lost != 0 || !slices.Equal(texts, []string{"anyone here?", "what broke?", "never mind"}) {
		t.Errorf("got %+v", c)
	}
	if c.Late[0].Clear || !c.Late[1].Clear || c.Late[0].User != owner || c.Late[0].Message != 11 || c.Late[0].Time == "" {
		t.Errorf("got %+v", c.Late)
	}
	if !strings.Contains(w.questions()[0], lateInstructions) {
		t.Error("the bot does not hear what late messages are")
	}
	if p := w.server.posts; p[0]["reply"] != float64(11) || p[1]["reply"] != float64(13) {
		t.Errorf("got %v", p)
	}
	w.eventually("the end", w.settled)
	// The next question is a normal one, and the next outage has its own message.
	w.server.say(message(14, owner, "@kali more"))
	w.expect(offlineNow, "answer 1", "answer 2")
	if c, _ := w.caughtUp(2); len(c.Late) != 0 || c.Text != "more" || strings.Contains(w.questions()[1], lateInstructions) {
		t.Errorf("got %+v", c)
	}
	w.mode("offline")
	w.server.say(message(15, owner, "@kali again"))
	w.expect(offlineNow, "answer 1", "answer 2", offlineNow)
}

// An open question must not hide the outage from the next one.
func TestOutageWithAnOpenQuestion(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	w.begin(w.asService())
	w.server.say(message(11, owner, "@kali long work"))
	w.asked(1)
	w.mode("offline")
	w.logs(1, "mail check failed")
	w.server.say(message(12, owner, "@kali are you there?"))
	if got := w.posts(1); got[0] != offlineNow {
		t.Fatalf("got %q", got)
	}
	w.mode("answer")
	w.logs(1, "orca is back")
	w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, answerMail(1, "done")) })
	w.expect(offlineNow, "done", "answer 2")
}

// Orca can go away between the look at it and the send. Only a send that surely
// had no effect is made again.
func TestSendInAnOutage(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		step  step
		posts []string
		sends int
	}{
		"not sent":  {refusal("runtime_unavailable", `"requestSent":false`), []string{offlineNow, "answer 1"}, 2},
		"uncertain": {refusal("runtime_unavailable", ""), []string{sayUnknown}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			w.steps("send", c.step)
			w.begin(w.bridge(false))
			w.server.say(message(11, owner, "@kali hello"))
			w.expect(c.posts...)
			w.eventually("the end", w.settled)
			if n := len(w.calls("send")); n != c.sends {
				t.Errorf("%d sends", n)
			}
		})
	}
}

func TestCatchUpIsSentOneTime(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "offline")
	w.begin(w.asService())
	w.server.say(message(11, owner, "@kali one"))
	w.server.say(message(12, owner, "@kali two"))
	w.held(2)
	w.mode("timeout")
	w.expect(offlineNow, sayUnknown)
	w.mode("answer")
	w.server.say(message(13, owner, "@kali three"))
	w.expect(offlineNow, sayUnknown, "answer 2")
	if c, _ := w.caughtUp(2); len(c.Late) != 0 {
		t.Errorf("got %+v", c)
	}
}

// The bot can find that no late message needs an answer.
func TestCatchUpWithNoAnswer(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "offline")
	w.set(func(o *orcaWorld) { o.Answers = []string{silentForm} })
	w.begin(w.asService())
	w.server.say(message(11, owner, "@kali are you there?"))
	w.held(1)
	w.mode("answer")
	w.logs(1, "stays silent")
	w.eventually("the end", w.settled)
	w.expect(offlineNow)
}

func TestOwnerCommandsInAnOutage(t *testing.T) {
	t.Parallel()
	w := withMember(t, "offline")
	w.cfg.Unaddressed = true
	b, _ := w.memberBridge()
	b.Service = true
	w.begin(b)
	w.server.say(message(11, owner, "kali status"))
	w.posts(2)
	w.server.say(message(12, owner, "@kali prs"))
	w.posts(3)
	w.server.say(message(13, owner, "kali, help"))
	posts := w.posts(4)
	if posts[0] != offlineNow || !strings.Contains(posts[1], "The bot is offline, since ") ||
		!strings.Contains(posts[2], "example/kali") || posts[3] != sayOwnerHelp {
		t.Errorf("got %q", posts)
	}
	// Only a clear command is one, and none of them goes to the bot.
	w.server.say(message(14, owner, "status"))
	w.held(1)
	w.mode("answer")
	if _, texts := w.caughtUp(1); !slices.Equal(texts, []string{"status"}) {
		t.Errorf("got %q", texts)
	}
}

// Orca runs again, but the bridge cannot use its target. The messages wait for
// the repair, and the channel hears one time that the owner is needed.
func TestOutageWithAFaultThatStays(t *testing.T) {
	t.Parallel()
	const text = `level=WARN msg="the check of the mailbox and the chat failed"`
	gone := func(o *orcaWorld) { o.Dead = []string{terminal} }
	for name, c := range map[string]struct {
		workspace, chat string
		fault, repair   func(*orcaWorld)
		cause           string
	}{
		"no workspace": {"", "new", gone, func(o *orcaWorld) { o.Dead = nil }, "terminal_handle_stale"},
		"unknown workspace": {"/a/workspace", "new", func(o *orcaWorld) { gone(o); o.NoWorkspace = true },
			func(o *orcaWorld) { o.NoWorkspace = false }, "selector_not_found"},
		"fixed chat": {"", chatID, func(*orcaWorld) {}, func(o *orcaWorld) { o.Chats = []string{chatID} }, "is not one of this bot's chats"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "offline")
			w.cfg.Workspace, w.cfg.Chat = c.workspace, c.chat
			start := func() func() error {
				b := w.bridge(false)
				b.Service, b.makeWait, b.faultWait = true, 0, 100*time.Millisecond
				return w.begin(b)
			}
			stop := start()
			w.server.say(message(11, owner, "@kali one"))
			w.expect(offlineNow)
			w.server.say(message(12, owner, "@kali two"))
			w.held(2)
			w.set(func(o *orcaWorld) { o.Mode = "answer"; c.fault(o) })
			w.expect(offlineNow, sayFault)
			looks := len(w.calls("show"))
			w.eventually("more looks", func() bool { return len(w.calls("show")) > looks+3 })
			if n := strings.Count(w.log.String(), text); n != 1 || !strings.Contains(w.log.String(), c.cause) {
				t.Errorf("%d warnings\n%s", n, w.log)
			}
			// A restart of the bridge does not say it again.
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			start()
			looks = len(w.calls("show"))
			time.Sleep(200 * time.Millisecond)
			w.eventually("more looks", func() bool { return len(w.calls("show")) > looks+3 })
			w.set(c.repair)
			w.expect(offlineNow, sayFault, "answer 1")
			if _, texts := w.caughtUp(1); !slices.Equal(texts, []string{"one", "two"}) {
				t.Errorf("got %q", texts)
			}
			if to := w.server.posts[1]["reply"]; to != float64(12) {
				t.Errorf("the message is a reply to %v", to)
			}
		})
	}
}

func TestOutageWithAShortFault(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "offline")
	w.begin(w.asService())
	w.server.say(message(11, owner, "@kali one"))
	w.expect(offlineNow)
	w.set(func(o *orcaWorld) { o.Mode, o.Dead, o.NoWorkspace = "answer", []string{terminal}, true })
	w.logs(1, "selector_not_found")
	w.set(func(o *orcaWorld) { o.Dead = nil })
	w.expect(offlineNow, "answer 1")
}

// Only the time in which Orca runs counts for a fault.
func TestFaultStartsAgainAfterOrcaWasAway(t *testing.T) {
	w := newWorld(t, "answer")
	b := w.bridge(false)
	now := time.Now()
	b.store = &store{state: state{Outage: &outage{Missed: []question{{Message: 11}}}}}
	stale, away := &orca.Error{Code: "terminal_handle_stale"}, &orca.Error{Code: "runtime_unavailable"}
	b.fault(stale, now)
	b.fault(away, now.Add(time.Minute))
	b.fault(stale, now.Add(2*time.Minute))
	b.fault(stale, now.Add(4*time.Minute-time.Second))
	if n := len(b.store.Outbox); n != 0 {
		t.Fatalf("%d messages before the wait ended", n)
	}
	b.fault(stale, now.Add(4*time.Minute))
	b.fault(stale, now.Add(9*time.Minute))
	if n := len(b.store.Outbox); n != 1 {
		t.Errorf("%d messages", n)
	}
}

func TestOutageLimits(t *testing.T) {
	now := time.Now()
	l := defaults().Limits
	l.OfflineMessages, l.OfflineSeconds = 2, 60
	at := func(id int64, age time.Duration) question { return question{Message: id, At: now.Add(-age)} }
	o := outage{Missed: []question{at(1, 61*time.Second), at(2, 50*time.Second), at(3, time.Second), at(4, 0)}}
	if !o.trim(l, now) || o.Lost != 2 || len(o.Missed) != 2 || o.Missed[0].Message != 3 {
		t.Errorf("got %+v", o)
	}
	if o.trim(l, now) || o.Lost != 2 {
		t.Errorf("got %+v", o)
	}
}

func TestLostMessagesAreCounted(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "offline")
	w.cfg.Limits.OfflineMessages = 1
	w.begin(w.asService())
	w.server.say(message(11, owner, "@kali one"))
	w.held(1)
	w.server.say(message(12, owner, "@kali two"))
	w.eventually("one is lost", func() bool { return w.saved().Outage.Lost == 1 })
	w.mode("answer")
	if c, texts := w.caughtUp(1); c.Lost != 1 || !slices.Equal(texts, []string{"two"}) {
		t.Errorf("got %+v", c)
	}
}

// The configuration can change during an outage.
func TestMissedMessageOfAFormerOwner(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	now := time.Now()
	w.seed(func(s *state) {
		s.Outage = &outage{Since: now, Told: true, Missed: []question{
			{Message: 11, User: stranger, Text: marker, At: now},
			{Message: 12, User: owner, Text: "mine", At: now},
			{Message: 13, User: stranger, Text: marker, At: now},
		}}
	})
	w.begin(w.bridge(false))
	w.expect("answer 1")
	if _, texts := w.caughtUp(1); !slices.Equal(texts, []string{"mine"}) || strings.Contains(w.questions()[0], marker) {
		t.Errorf("got %q", texts)
	}
	if to := w.server.posts[0]["reply"]; to != float64(12) {
		t.Errorf("the answer goes to %v", to)
	}
}

func TestOfflineText(t *testing.T) {
	c := defaults()
	c.Offline = "hey {user}, sorry, kali is taking a nap"
	for name, want := range map[string]string{
		"mia": "mia", "Zoë_1": "Zoë_1",
		"": "there", "@everyone": "there", "a b": "there", "https://x.example": "there", "a\nb": "there",
	} {
		if got := c.offlineText(name); got != "hey "+want+", sorry, kali is taking a nap" {
			t.Errorf("%q: got %q", name, got)
		}
	}
	c.Offline = "@{user} @here nap"
	if got := c.offlineText("everyone"); pingAll.MatchString(got) {
		t.Errorf("%q calls the channel", got)
	}
	good := defaults()
	good.Server, good.Username, good.Channel, good.Allowed = "https://chat.example.org", "kali", channel, []uint32{owner}
	good.Bot, good.Terminal, good.TokenFile, good.StateFile = botID, terminal, "/t", "/s"
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", " \n", "\x00", " \x1b\x07\n", strings.Repeat("@here ", partChars/6), strings.Repeat("x", partChars+1), strings.Repeat("{user}", 40)} {
		c := good
		c.Offline = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "offline_message") {
			t.Errorf("%.20q: got %v", bad, err)
		}
	}
}

// A bridge with no mailbox yet asks Orca for one at most each minute. Between
// two tries it still knows that Orca is offline, and refuses no message.
func TestOutageWithNoMailbox(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "offline")
	w.cfg.Terminal = ""
	b := w.asService()
	b.makeWait = 2 * time.Second
	w.begin(b) // The first try is here.
	w.server.say(message(11, owner, "@kali one"))
	w.expect(offlineNow)
	w.held(1)
	looks := strings.Count(w.log.String(), "orca is not back")
	w.logs(looks+3, "orca is not back")
	if log := w.log.String(); strings.Contains(log, "the check of the mailbox and the chat failed") {
		t.Errorf("an offline orca is a fault:\n%s", log)
	}
	w.mode("answer")
	w.expect(offlineNow, "answer 1")
}

// Orca can pass the check and be offline at the send. That is still the same
// outage until a send works.
func TestOutageThatOnlyTheSendSees(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	offline := refusal("runtime_unavailable", `"requestSent":false`)
	w.steps("send", offline, offline, offline, offline)
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali one"))
	w.expect(offlineNow, "answer 1")
	if n := len(w.calls("send")); n != 5 {
		t.Errorf("%d sends", n)
	}
	// The next outage has its own message.
	w.steps("send", offline)
	w.server.say(message(12, owner, "@kali two"))
	w.expect(offlineNow, "answer 1", offlineNow, "answer 2")
}

// A send that works ends the outage, also when the next message waits already.
func TestSendEndsTheOutage(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	offline := refusal("runtime_unavailable", `"requestSent":false`)
	w.steps("send", offline, step{Until: "sent"}, offline)
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali one"))
	w.asked(1)
	w.server.say(message(12, owner, "@kali two"))
	w.eventually("the next one waits", func() bool { q := w.saved().Queue; return len(q) == 1 && q[0].Message == 12 })
	w.release("sent")
	w.expect(offlineNow, "answer 1", offlineNow, "answer 2")
}
