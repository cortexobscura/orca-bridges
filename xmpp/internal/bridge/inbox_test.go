package bridge

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// What is older than the first start is no question, by the clock of the server. The minute
// before it counts too, because a look goes back that far.
func TestFirstStart(t *testing.T) {
	for name, skew := range map[string]time.Duration{"the server is ahead": 3 * time.Hour, "the server is behind": -3 * time.Hour, "one clock": 0} {
		t.Run(name, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				w.server.skew = skew
				for _, ago := range []time.Duration{48 * time.Hour, time.Hour, 59 * time.Second, 30 * time.Second, time.Second, time.Millisecond} {
					w.server.old(alice, "old "+ago.String(), ago)
				}
				w.ready()
				w.server.write(alice, "one")
				w.untilAsked("one")
				_ = w.stop()
				w.server.write(alice, "two")
				w.ready()
				w.untilAsked("one / two")
				time.Sleep(5 * time.Minute) // some more looks
				w.untilAsked("one / two")
			})
		})
	}
}

// A server that cannot be reached at the first start: the start counts from the login on.
func TestFirstStartThatWaits(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.server.refuse = errors.New("connection refused")
		w.start()
		w.untilLog("no connection to the server")
		w.server.write(alice, "too early")
		w.server.set(func() { w.server.refuse = nil })
		w.untilLog("msg=online")
		w.server.write(alice, "one")
		w.untilAsked("one")
	})
}

func TestNewOwner(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.cfg.Owners = []string{alice}
		w.ready()
		w.server.write(bob, "no owner yet")
		_ = w.stop()
		w.server.set(func() { clear(w.server.lists); w.server.def = "" })
		w.server.write(bob, "too early")
		w.server.write(alice, "one")
		time.Sleep(10 * time.Second)
		w.cfg.Owners = []string{alice, bob}
		w.ready()
		w.untilAsked("one")
		w.server.write(bob, "two")
		w.untilAsked("one / two")
		// who leaves the list and comes back is new again
		_ = w.stop()
		w.cfg.Owners = []string{alice}
		w.ready()
		_ = w.stop()
		w.server.set(func() { clear(w.server.lists); w.server.def = "" })
		w.server.write(bob, "in between")
		w.cfg.Owners = []string{alice, bob}
		w.ready()
		w.server.write(bob, "three")
		w.untilAsked("one / two / three")
	})
}

func TestOwnerIsNoOwnerAnyMore(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		now := time.Now()
		w.save(state{Queue: []question{{N: 1, Owner: mallory, Text: "x", At: now}}, Outbox: []answer{{N: 2, Owner: mallory, Text: "y", At: now}},
			Owners: map[string]owner{mallory: {From: now, Inbox: chat.Inbox{With: mallory, Time: now}}}, Open: &question{N: 3, Owner: mallory}, Late: []question{{N: 4, Owner: mallory}}})
		w.ready()
		w.server.set(func() { clear(w.server.lists); w.server.def = "" })
		w.server.write(mallory, "z")
		w.untilLog("dropped messages of strangers")
		_ = w.stop()
		s := w.state()
		if _, still := s.Owners[mallory]; still || len(s.Queue)+len(s.Outbox)+len(s.Late) != 0 || s.Open != nil || len(w.server.got()) != 0 || w.orca.texts() != "" {
			t.Errorf("%+v", s)
		}
	})
}

// Only a plain message of an owner is an order. The server has no privacy lists here, so the
// gate is alone.
func TestGate(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.server.deny["jabber:iq:privacy query"] = "service-unavailable"
		w.ready()
		const body = "<body>zebra</body>"
		for _, inner := range []string{
			"<received xmlns='urn:xmpp:carbons:2'><forwarded xmlns='urn:xmpp:forward:0'><message xmlns='jabber:client' from='" + alice + "/x'>" + body + "</message></forwarded></received>" + body,
			body + "<replace xmlns='urn:xmpp:message-correct:0' id='1'/>",
			body + "<retract xmlns='urn:xmpp:message-retract:1' id='1'/>",
			body + "<reactions xmlns='urn:xmpp:reactions:0' id='1'><reaction>x</reaction></reactions>",
			body + "<forwarded xmlns='urn:xmpp:forward:0'/>",
			"<encrypted xmlns='eu.siacs.conversations.axolotl'><header/></encrypted>",
			"<displayed xmlns='urn:xmpp:chat-markers:0' id='1'/>",
			"<body>  \n </body>",
		} {
			w.server.stanza(alice, inner)
		}
		for _, from := range []string{mallory, "alice@other.test", "alice@chat.test.evil.test", "аlice@chat.test", "alice"} {
			w.server.write(from, "zebra")
		}
		w.server.live("<message type='groupchat' from='" + alice + "/x'>" + body + "</message><message type='error' from='" + alice + "'>" + body + "</message>")
		w.server.live("<message from='" + mallory + "/x'><result xmlns='urn:xmpp:mam:2' id='1'><forwarded xmlns='urn:xmpp:forward:0'><message xmlns='jabber:client' from='" + alice + "'>" + body + "</message></forwarded></result></message>")
		w.server.write(bob, "right")
		w.untilGot("bob: answer 1")
		time.Sleep(3 * time.Minute)
		w.untilGot("bob: answer 1")
		if got := w.orca.texts(); got != "right" {
			t.Errorf("the bot has %q", got)
		}
		log := w.log.String()
		for _, no := range []string{"zebra", "mallory", "evil", "other.test", "phone"} {
			if strings.Contains(log, no) {
				t.Errorf("the log has %q:\n%s", no, log)
			}
		}
		if !strings.Contains(log, "dropped messages of strangers") || !strings.Contains(log, "no privacy lists") {
			t.Errorf("the log does not say what happened:\n%s", log)
		}
	})
}

// A live message is only a bell: when the archive does not have it, it is no question.
func TestLiveIsNoOrder(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.ready()
		w.server.live("<message type='chat' from='" + alice + "/phone' id='1'><body>not in the archive</body></message>")
		time.Sleep(3 * time.Minute)
		if got := w.orca.texts(); got != "" {
			t.Errorf("the bot has %q", got)
		}
	})
}

// With no bell, a look comes each minute. With one, it comes at once.
func TestBell(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.ready()
		w.server.write(alice, "one")
		begin := time.Now()
		w.untilAsked("one")
		if d := time.Since(begin); d > time.Second {
			t.Errorf("the bell needs %v", d)
		}
		time.Sleep(10 * time.Second)
		w.server.set(func() { w.server.quiet = true })
		w.server.write(alice, "two")
		begin = time.Now()
		w.untilAsked("one / two")
		if d := time.Since(begin); d < 10*time.Second || d > 62*time.Second {
			t.Errorf("the look comes after %v", d)
		}
	})
}

// A message can come live a moment before the archive has it.
func TestBellBeforeTheArchive(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.ready()
		time.Sleep(5 * time.Second)
		w.server.live("<message type='chat' from='" + alice + "/phone' id='1'><body>one</body></message>")
		time.Sleep(time.Second)
		w.server.set(func() { w.server.quiet = true })
		w.server.write(alice, "one")
		begin := time.Now()
		w.untilAsked("one")
		if d := time.Since(begin); d > 3*time.Second {
			t.Errorf("it needs %v", d)
		}
	})
}

// Two messages can have one id in the archive. Both are questions, also when the bridge ends
// between them, and none is one two times.
func TestTwins(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.ready()
		at := w.server.now().Add(time.Second)
		twin := func(text string) {
			w.server.set(func() {
				w.server.archive = append(w.server.archive, stored{id: at.UnixMicro(), from: alice + "/phone", to: kali, name: text, inner: "<body>" + text + "</body>"})
			})
		}
		twin("one")
		w.untilAsked("one")
		_ = w.stop()
		twin("two")
		w.ready()
		w.untilAsked("one / two")
		_ = w.stop()
		w.ready()
		w.server.write(bob, "three")
		w.untilAsked("one / two / three")
	})
}

// What came while the bridge was away comes in its order, one time, also when it is more
// than one write and when the bridge stops in the middle.
func TestManyMissed(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.orca.find = offline()
		w.ready()
		_ = w.stop()
		var want []string
		for i := range 90 {
			text := fmt.Sprint(i)
			want = append(want, text)
			w.server.write([]string{alice, bob}[i%2], text)
			for range 5 { // these are nothing, and take room
				w.server.stanza(alice, "<displayed xmlns='urn:xmpp:chat-markers:0' id='1'/>")
			}
			time.Sleep(time.Second)
		}
		w.ready()
		w.until("all of them wait", func() bool { return len(w.state().Queue) == 90 })
		_ = w.stop()
		w.orca.set(func() { w.orca.find = nil })
		w.ready()
		w.untilAsked(strings.Join(want, " / "))
		time.Sleep(5 * time.Minute)
		w.server.write(alice, "last")
		w.untilAsked(strings.Join(want, " / ") + " / last")
		if n := len(w.state().Owners[alice].Inbox.Done); n > 210 {
			t.Errorf("the state keeps %d messages in mind", n)
		}
	})
}

// One word for a burst. What the bot cannot read is no question.
func TestEncryptedAndFiles(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.ready()
		const secret = "<body>[This message is OMEMO encrypted]</body><encryption xmlns='urn:xmpp:eme:0' namespace='eu.siacs.conversations.axolotl'/><encrypted xmlns='eu.siacs.conversations.axolotl'><header/><payload>x</payload></encrypted>"
		for range 5 {
			w.server.stanza(alice, secret)
			time.Sleep(5 * time.Second)
		}
		w.untilGot("alice: " + sayEncrypted)
		_ = w.stop() // a restart does not say it again
		w.server.stanza(alice, secret)
		w.ready()
		for range 2 {
			w.server.stanza(alice, "<body>https://chat.test/a.jpg</body><x xmlns='jabber:x:oob'><url>https://chat.test/a.jpg</url></x>")
		}
		w.untilGot("alice: "+sayEncrypted, "alice: "+sayFile)
		w.server.stanza(bob, secret)
		w.untilGot("alice: "+sayEncrypted, "alice: "+sayFile, "bob: "+sayEncrypted)
		time.Sleep(toldWait)
		w.server.stanza(alice, secret)
		w.untilGot("alice: "+sayEncrypted, "alice: "+sayFile, "bob: "+sayEncrypted, "alice: "+sayEncrypted)
		if w.orca.texts() != "" || strings.Contains(w.server.wire.String(), "axolotl") {
			t.Error("the bot got one, or asked for keys")
		}
	})
}

func TestWhatIsNoQuestion(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.save(state{})
		w.server.old(alice, "old", 25*time.Hour)
		w.server.old(alice, "old too", 25*time.Hour)
		w.server.write(alice, strings.Repeat("x", maxQuestion+1))
		w.server.write(alice, "\u200b\u2060")
		w.server.write(alice, "\x01 a\x1b[31m\u202e \x00")
		w.ready()
		w.untilGot("alice: "+sayOld, "alice: "+sayLong, "alice: answer 1")
		if got := w.orca.texts(); got != "\ufffd a\ufffd[31m\u202e \ufffd" {
			t.Errorf("the bot has %q", got)
		}
	})
}

// A flood of one owner fills the queue and not the chat. After an answer there is room again.
func TestFloodOfAnOwner(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.orca.find = offline()
		w.ready()
		w.server.write(alice, "first")
		w.untilGot("alice: " + sayOffline)
		for i := range 2 * maxQueue {
			w.server.write(alice, fmt.Sprint(i))
		}
		w.untilGot("alice: "+sayOffline, "alice: "+sayBusy)
		for i := range 50 {
			w.server.write(alice, fmt.Sprint("more ", i))
			time.Sleep(time.Second)
		}
		w.untilGot("alice: "+sayOffline, "alice: "+sayBusy)
		if n := len(w.state().Queue); n != maxQueue {
			t.Errorf("%d wait", n)
		}
		if n := strings.Count(w.log.String(), "too many questions wait"); n != 1 {
			t.Errorf("%d lines in the log", n)
		}
		w.orca.set(func() { w.orca.find = nil })
		w.until("all answers", func() bool { return len(w.server.got()) == maxQueue+2 })
		w.server.write(alice, "again")
		w.until("the next answer", func() bool { return len(w.server.got()) == maxQueue+3 })
		if info, err := os.Stat(w.cfg.StateFile); err != nil || info.Size() > 1<<20 {
			t.Error(info.Size(), err)
		}
	})
}

// The queue is full because of one owner. The other one hears it too.
func TestFullQueueAndTwoOwners(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.orca.find = errors.New("x") // no word comes for two minutes
		w.ready()
		for i := range maxQueue + 1 {
			w.server.write(alice, fmt.Sprint(i))
		}
		w.untilGot("alice: " + sayBusy)
		w.server.write(bob, "one")
		w.server.write(bob, "two")
		w.untilGot("alice: "+sayBusy, "bob: "+sayBusy)
	})
}

// An earlier version had one mark for all owners in the state.
func TestStateOfAnEarlierVersion(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.save(state{Full: true, Seen: w.server.now()})
		w.ready()
		w.server.write(alice, "x")
		w.untilGot("alice: answer 1")
		if w.state().Full {
			t.Error("the mark stays")
		}
	})
}

// An app sends a message again after its connection ended, with the same id. The bot gets it
// one time, also when the bridge starts again in between. All else is a message of its own.
func TestSameMessageAgain(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		write := func(from, id, text string) {
			w.server.set(func() {
				w.server.keep(w.server.now(), from, kali, id, "<body>"+text+"</body>")
			})
			time.Sleep(lookWait + 5*time.Second)
		}
		w.ready()
		write(alice+"/phone", "1", "deploy")
		_ = w.stop()
		w.ready()
		write(alice+"/phone2", "1", "deploy")
		w.untilAsked("deploy")
		write(alice+"/phone", "1", "stop")
		write(alice+"/phone", "2", "deploy")
		write(bob+"/phone", "1", "deploy")
		w.untilAsked("deploy / stop / deploy / deploy")
		time.Sleep(repeatWait)
		write(alice+"/phone", "1", "deploy")
		w.untilAsked("deploy / stop / deploy / deploy / deploy")
		write(alice+"/phone", "", "no id")
		write(alice+"/phone", "", "no id")
		w.untilAsked("deploy / stop / deploy / deploy / deploy / no id / no id")
		if n := len(w.state().Owners[alice].Recent); n > 2 {
			t.Errorf("the state keeps %d", n)
		}
	})
}

// A message that the queue had no room for is not used, so the same one can come again.
func TestRefusedMessageAgain(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.orca.find = errors.New("x")
		w.ready()
		for i := range maxQueue {
			w.server.write(alice, fmt.Sprint(i))
		}
		w.until("a full queue", func() bool { return len(w.state().Queue) == maxQueue })
		again := func() {
			w.server.set(func() { w.server.keep(w.server.now(), bob+"/phone", kali, "1", "<body>deploy</body>") })
		}
		again()
		w.untilGot("bob: " + sayBusy)
		w.orca.set(func() { w.orca.find = nil })
		w.until("an empty queue", func() bool { return len(w.state().Queue) == 0 })
		again()
		w.until("the question", func() bool { return strings.HasSuffix(w.orca.texts(), " / deploy") })
	})
}

// The computer sleeps, and the connection lives on. The time of the server is not known then
// until it tells it again, and an old order is not sent.
func TestOldAfterASleep(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.orca.find = offline()
		var b *Bridge
		w.ready(func(made *Bridge) { b = made })
		w.server.write(alice, "deploy now")
		w.untilGot("alice: " + sayOffline)
		// the clock that stops in a sleep makes the one of the server jump.
		w.server.set(func() { w.server.skew += 30 * time.Hour })
		w.orca.set(func() { w.orca.find = nil })
		b.results <- func() error { b.pending++; b.bot.askAfter = time.Time{}; b.woke(); return nil }
		w.untilGot("alice: "+sayOffline, "alice: "+sayOld)
		w.server.write(alice, "new")
		w.untilAsked("new")
	})
}

func TestContacts(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.ready()
		w.server.live("<presence type='subscribe' from='" + mallory + "'/><presence type='subscribe' from='" + alice + "'/>")
		w.untilLog("accepted the contact request")
		w.server.write(alice, "one")
		w.untilGot("alice: answer 1")
		w.server.set(func() {
			wire := w.server.wire.String()
			if strings.Count(wire, `type="subscribed"`) != 1 || strings.Contains(wire, "mallory") {
				t.Errorf("the bot says %s", wire)
			}
		})
	})
}
