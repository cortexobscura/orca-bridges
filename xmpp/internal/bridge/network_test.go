package bridge

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// After these, a new login does harm. The bridge stops, and neither a new start nor the
// service makes one, until a person says resume.
func TestStopsForGood(t *testing.T) {
	for name, c := range map[string]struct {
		refuse error
		during func(w *world)
		want   string
	}{
		"a wrong password":     {refuse: fmt.Errorf("the login: %w", &chat.Error{Type: chat.LoginType, Condition: "not-authorized"}), want: "not-authorized"},
		"an account that ends": {refuse: &chat.Error{Type: chat.LoginType, Condition: "account-disabled"}, want: "account-disabled"},
		"a second bridge": {during: func(w *world) {
			w.server.set(func() {
				w.server.drop("<stream:error xmlns:stream='http://etherx.jabber.org/streams'><conflict xmlns='urn:ietf:params:xml:ns:xmpp-streams'/></stream:error>")
			})
		}, want: "conflict"},
		"a second bridge in the middle of a send": {during: func(w *world) {
			w.server.set(func() {
				w.server.onSend = func() {
					w.server.drop("<stream:error xmlns:stream='http://etherx.jabber.org/streams'><conflict xmlns='urn:ietf:params:xml:ns:xmpp-streams'/></stream:error>")
				}
			})
			w.server.write(alice, "x")
		}, want: "conflict"},
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				w.server.refuse = c.refuse
				if c.during != nil {
					go func() {
						for !strings.Contains(w.log.String(), "msg=online") {
							time.Sleep(time.Second)
						}
						c.during(w)
					}()
				}
				if err := w.ends(); !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "kali-xmpp resume") {
					t.Error(err)
				}
				tries := w.server.count(&w.server.tries)
				if tries != 1 {
					t.Errorf("%d logins", tries)
				}
				w.server.set(func() { w.server.refuse, w.server.onSend = nil, nil })
				for range 3 {
					_ = w.ends()
				}
				if n := w.server.count(&w.server.tries); n != tries {
					t.Errorf("%d more logins after the stop", n-tries)
				}
				if r, err := Look(w.cfg); err != nil || !strings.Contains(r.Halt, c.want) || r.Online {
					t.Errorf("%+v, %v", r, err)
				}
				if was, err := Resume(w.cfg); !strings.Contains(was, c.want) || err != nil {
					t.Error(was, err)
				}
				w.ready()
				w.server.write(alice, "y")
				w.until("an answer", func() bool { return len(w.server.got()) > 0 })
			})
		})
	}
}

// Without an archive, the bridge does not work, but a repair of the server is enough. One that
// is off is turned on, but nobody who is left out on purpose is let in.
func TestNoArchive(t *testing.T) {
	for name, spoil := range map[string]func(f *fakeServer){
		"none":                        func(f *fakeServer) { f.deny["urn:xmpp:mam:2 prefs"] = "service-unavailable" },
		"off, and the server refuses": func(f *fakeServer) { f.prefs, f.deny["set prefs"] = "never", "not-allowed" },
		"off, and it stays off":       func(f *fakeServer) { f.prefs, f.stuck = "roster", true },
		"off, and somebody is out":    func(f *fakeServer) { f.prefs, f.never = "never", "<jid>"+alice+"</jid>" },
		"somebody is out":             func(f *fakeServer) { f.never = "<jid>" + alice + "</jid>" },
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				spoil(w.server)
				if err := w.ends(); !strings.Contains(err.Error(), "does not keep all messages") {
					t.Error(err)
				}
				if s := w.state(); s.Halt != nil || len(s.Owners) != 0 || w.server.sent != 0 {
					t.Errorf("%+v", s)
				}
			})
		})
	}
}

// The waits between the logins grow, and have no rhythm. A server that says no for a moment
// is no reason to stop.
func TestWaits(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.server.refuse = &chat.Error{Type: chat.LoginType, Condition: "temporary-auth-failure"}
		w.start()
		time.Sleep(30 * time.Second)
		first := w.server.count(&w.server.tries)
		time.Sleep(time.Hour)
		if later := w.server.count(&w.server.tries) - first; first < 4 || first > 8 || later < 40 || later > 110 {
			t.Errorf("%d logins in 30 seconds, and %d in the next hour", first, later)
		}
		if n := strings.Count(w.log.String(), "level=WARN"); n != 1 {
			t.Errorf("%d warnings for one outage", n)
		}
		if r, err := Look(w.cfg); err != nil || r.Online || !strings.Contains(r.Fault, "temporary-auth-failure") {
			t.Errorf("%+v, %v", r, err)
		}
		w.server.set(func() { w.server.refuse = nil })
		w.untilLog("msg=online")
	})
	seen := map[time.Duration]bool{}
	for range 100 {
		d := chance(10 * time.Second)
		if seen[d] = true; d < 5*time.Second || d > 15*time.Second {
			t.Error(d)
		}
	}
	if len(seen) < 50 {
		t.Errorf("only %d waits", len(seen))
	}
}

// The line is dead and nothing says so, as after a sleep of the computer. The look of each
// minute finds it, and nothing is lost.
func TestDeadLine(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.ready()
		// not in the middle of a look: one that waits for a page has the limit lookTime.
		time.Sleep(3*time.Minute + lookWait/2)
		w.server.set(func() { w.server.conn.mute = true })
		w.server.write(alice, "one")
		begin := time.Now()
		w.untilGot("alice: answer 1")
		if d := time.Since(begin); d > lookWait+pingTime+5*time.Second {
			t.Errorf("it needs %v", d)
		}
		if n := w.server.count(&w.server.logins); n != 2 {
			t.Errorf("%d logins", n)
		}
	})
}

func TestSlept(t *testing.T) {
	for _, c := range []struct {
		awake, wall time.Duration
		want        bool
	}{{time.Second, time.Second, false}, {time.Second, 3 * time.Hour, true}, {time.Second, -time.Hour, false}, {2 * time.Minute, 2 * time.Minute, false}} {
		if slept(c.awake, c.wall) != c.want {
			t.Error(c)
		}
	}
	// after a sleep, the next look and the next login come at once.
	in(t, func(t *testing.T, w *world) {
		b := w.bridge()
		b.net.last = time.Now()
		b.in.next, b.net.after = time.Now().Add(time.Hour), time.Now().Add(time.Hour)
		b.wake(time.Now().Add(time.Second))
		if b.in.next.IsZero() {
			t.Error("a second is a sleep")
		}
	})
}

// A stranger with xml that go cannot read ends the session again and again. There are no
// privacy lists. The owner still gets each answer, one time, and the logins do not run wild.
func TestStrangerEndsTheSession(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.server.deny["jabber:iq:privacy query"] = "feature-not-implemented"
		w.ready()
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				case <-time.After(1500 * time.Millisecond):
					w.server.live("<message from='" + mallory + "/x'><\U00010000-zebra/></message>")
				}
			}
		}()
		var want []string
		for i := range 10 {
			w.server.write(alice, fmt.Sprint(i))
			want = append(want, fmt.Sprint("alice: answer ", i+1))
			w.untilGot(want...)
		}
		close(stop)
		<-done
		if n := w.server.count(&w.server.logins); n < 5 || n > 60 {
			t.Errorf("%d logins", n)
		}
		if strings.Contains(w.log.String(), "zebra") || strings.Contains(w.log.String(), "mallory") {
			t.Error("the log says too much")
		}
	})
}

// Each session lives shorter than the looks for an answer that got lost need. They count
// together, so the answer comes all the same, one time.
func TestStrangerEndsEachLook(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.server.deny["jabber:iq:privacy query"] = "feature-not-implemented"
		w.server.fault = func(n int) string { return map[int]string{1: "cut"}[n] }
		w.ready()
		stop, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			for before := 1; ; time.Sleep(10 * time.Millisecond) {
				select {
				case <-stop:
					return
				default:
				}
				if n := w.server.count(&w.server.logins); n > before {
					before = n
					time.Sleep((looks - 3) * lookGap)
					w.server.live("<message from='" + mallory + "/x'><\U00010000-zebra/></message>")
				}
			}
		}()
		w.server.write(alice, "x")
		time.Sleep(3 * time.Minute)
		w.untilGot("alice: answer 1")
		close(stop)
		<-done
		if n := strings.Count(w.log.String(), "so it is sent again"); n != 1 {
			t.Errorf("sent again %d times", n)
		}
	})
}

// A stranger wrote xml that go cannot read, and it is the oldest message of the archive: from
// before the first start, or later, when the server took the older ones away.
func TestUnreadableOldestMessage(t *testing.T) {
	const bad = "<body>zebra</body><\U00010000/>"
	in(t, func(t *testing.T, w *world) {
		w.server.deny["jabber:iq:privacy query"] = "feature-not-implemented"
		w.server.archive = nil
		w.server.stanza(mallory, bad)
		w.server.stored = "<message from='" + mallory + "/x'>" + bad + "</message>"
		w.start()
		w.untilLog("online")
		w.server.write(alice, "one")
		w.untilGot("alice: answer 1") // and nobody hears that something was missed
		time.Sleep(2 * time.Minute)
		w.server.stanza(mallory, bad)
		time.Sleep(day)
		_ = w.stop()
		w.server.expire(day + time.Minute)
		w.start()
		w.server.write(alice, "two")
		time.Sleep(5 * time.Minute)
		if got := strings.Join(w.server.got(), "|"); got != "alice: answer 2" {
			t.Errorf("the owners have %q", got)
		}
	})
}

// The clock of the server was two hours ahead, and is right again. Nothing is lost, and
// nothing is asked two times. A word comes only when the bridge had believed the wrong time. At a
// first start in that time nobody can tell what is new, and one is lost.
func TestServerClockGoesBack(t *testing.T) {
	const jump = 2 * time.Hour
	type step func(w *world)
	ahead := func(w *world) { w.server.set(func() { w.server.skew += jump }) }
	back := func(w *world) { w.server.set(func() { w.server.skew -= jump }) }
	again := func(w *world) { _ = w.stop(); w.ready() }
	stop := func(w *world) { _ = w.stop() }
	begin := func(w *world) { w.ready() }
	quiet := func(w *world) { w.server.set(func() { w.server.quiet = true }) }
	wait := func(d time.Duration) step { return func(*world) { time.Sleep(d) } }
	ask := func(text string) step {
		return func(w *world) { w.server.write(alice, text); time.Sleep(10 * time.Second) }
	}
	for name, c := range map[string]struct {
		steps []step
		asked string
		told  int
	}{
		"in one session":        {[]step{ask("1"), ahead, ask("2"), back, ask("3"), ask("4")}, "1 / 2 / 3 / 4", 0},
		"before a start":        {[]step{ask("1"), ahead, ask("2"), back, again, ask("3")}, "1 / 2 / 3", 0},
		"after a login":         {[]step{ask("1"), ahead, again, ask("2"), ask("3"), back, ask("4"), ask("5")}, "1 / 2 / 3 / 4 / 5", 1},
		"between two starts":    {[]step{ask("1"), ahead, again, ask("2"), stop, back, ask("3"), begin, ask("4")}, "1 / 2 / 3 / 4", 1},
		"long after":            {[]step{ask("1"), ahead, again, ask("2"), stop, back, ask("3"), wait(3 * time.Hour), begin, ask("4")}, "1 / 2 / 3 / 4", 1},
		"before the first word": {[]step{ahead, again, stop, back, ask("1"), begin, ask("2")}, "1 / 2", 1},
		"with no live messages": {[]step{ask("1"), ahead, again, ask("2"), back, quiet, ask("3"), wait(clockWait)}, "1 / 2 / 3", 1},
		"many logins":           {[]step{ask("1"), ahead, again, again, again, again, again, again, again, again, again, again, again, again, ask("2"), back, again, ask("3")}, "1 / 2 / 3", 1},
		"at the first start":    {[]step{stop, func(w *world) { _ = os.Remove(w.cfg.StateFile) }, ahead, begin, ask("1"), back, wait(2 * time.Minute), ask("2"), ask("3")}, "1 / 3", 1},
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				w.ready()
				for _, s := range c.steps {
					s(w)
				}
				time.Sleep(3 * time.Hour)
				got, told := w.orca.texts(), strings.Count(strings.Join(w.server.got(), "|"), "alice: "+sayBack)
				if got != c.asked || told != c.told {
					t.Errorf("the bot has %q, and alice heard it %d times", got, told)
				}
			})
		})
	}
}

// An answer may have arrived, and then the clock of the server went back. The look for it
// begins too late, so that it finds nothing shows nothing.
func TestLookAfterTheClockWentBack(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.server.keep(w.server.now(), kali+"/"+resource, alice, "the-id", "<body>one</body>")
		w.save(state{Outbox: []answer{{N: 1, Owner: alice, Text: "one", At: time.Now(), Going: true, Part: &sending{ID: "the-id", Since: w.server.now().Add(2 * time.Hour)}}}})
		w.ready()
		w.untilGot("alice: one", "alice: "+sayPart)
	})
}

// The server keeps what a stranger wrote while the bot was away, so each session ends at the
// moment when it goes online. The work is done before that.
func TestStrangerEndsEachLogin(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.server.deny["jabber:iq:privacy query"] = "feature-not-implemented"
		w.server.stored = "<message from='" + mallory + "/x'><\U00010000-zebra/></message>"
		w.start()
		w.untilLog("online")
		var want []string
		for i := range 3 {
			w.server.write(alice, fmt.Sprint(i))
			want = append(want, fmt.Sprint("alice: answer ", i+1))
			time.Sleep(4 * time.Minute)
			w.untilGot(want...)
		}
	})
}

// A flood of a stranger brings no look into the archive, and one line in the log.
func TestFloodOfAStranger(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.server.deny["jabber:iq:privacy query"] = "service-unavailable"
		w.ready()
		time.Sleep(5 * time.Second)
		pings := w.server.count(&w.server.pings)
		for range 30 {
			for range 200 {
				w.server.live("<message type='chat' from='" + mallory + "/x'><body>zebra</body></message><iq type='get' id='1' from='" + mallory + "/x'><query xmlns='jabber:iq:version'/></iq>")
			}
			time.Sleep(time.Second)
		}
		if n := w.server.count(&w.server.pings) - pings; n > 2 {
			t.Errorf("%d looks", n)
		}
		w.server.write(alice, "one")
		w.untilGot("alice: answer 1")
		if n := strings.Count(w.log.String(), "dropped messages of strangers"); n != 1 {
			t.Errorf("%d lines", n)
		}
		if n := strings.Count(w.server.wire.String(), "service-unavailable"); n > 20 {
			t.Errorf("%d answers to the stranger", n)
		}
	})
}

func TestPrivacyList(t *testing.T) {
	const mine = "<item type='jid' value='alice@chat.test' action='allow' order='1'/><item type='jid' value='bob@chat.test' action='allow' order='2'/><item type='jid' value='kali@chat.test' action='allow' order='3'/><item action='deny' order='4'/>"
	for name, c := range map[string]struct {
		lists   map[string]string
		def     string
		want    map[string]string
		wantDef string
		warning string
	}{
		"none":                          {nil, "", map[string]string{"kali-xmpp": mine}, "kali-xmpp", ""},
		"the one of before":             {map[string]string{"kali-xmpp": strings.Replace(mine, "bob", "eve", 1)}, "kali-xmpp", map[string]string{"kali-xmpp": mine}, "kali-xmpp", ""},
		"another default":               {map[string]string{"mine": "x"}, "mine", map[string]string{"mine": "x", "kali-xmpp": mine}, "mine", "not from this bridge"},
		"somebody else took the name":   {map[string]string{"kali-xmpp": "<item action='allow' order='1'/>"}, "", map[string]string{"kali-xmpp": "<item action='allow' order='1'/>"}, "", "not from this bridge"},
		"somebody added to it a domain": {map[string]string{"kali-xmpp": strings.Replace(mine, "bob@", "", 1)}, "", map[string]string{"kali-xmpp": strings.Replace(mine, "bob@", "", 1)}, "", "not from this bridge"},
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				maps.Copy(w.server.lists, c.lists)
				w.server.def = c.def
				for range 2 {
					w.ready()
					_ = w.stop()
				}
				if !maps.Equal(w.server.lists, c.want) || w.server.def != c.wantDef {
					t.Errorf("the lists are %q, and the default is %q", w.server.lists, w.server.def)
				}
				if r, err := Look(w.cfg); err != nil || (r.Warning == "") != (c.warning == "") || !strings.Contains(r.Warning, c.warning) {
					t.Errorf("%+v, %v", r, err)
				}
				wire := w.server.wire.String()
				if n := strings.Count(wire, "<active"); c.want["kali-xmpp"] == mine && n != 2 {
					t.Errorf("the list is active %d times", n)
				}
				// the list is there before the bot is online.
				if on := strings.Index(wire, "<presence"); on < strings.LastIndex(wire[:strings.Index(wire, "</presence>")], "privacy") {
					t.Error("the bot is online before the list")
				}
			})
		})
	}
}

// Nothing of the bot goes out before all steps of a login are good, and an error in one of
// them is no reason to stop.
func TestBrokenLogin(t *testing.T) {
	for _, step := range []string{"urn:xmpp:mam:2 prefs", "jabber:iq:privacy query", "urn:xmpp:mam:2 query"} {
		t.Run(step, func(t *testing.T) {
			in(t, func(t *testing.T, w *world) {
				w.server.deny[step] = "internal-server-error"
				w.start()
				w.untilLog("no connection to the server")
				w.server.set(func() {
					if strings.Contains(w.server.wire.String(), "<presence") || w.server.sent > 0 {
						t.Error("the bot is online")
					}
					clear(w.server.deny)
				})
				w.untilLog("msg=online")
				w.server.write(alice, "one")
				w.untilGot("alice: answer 1")
			})
		})
	}
}

func TestFinal(t *testing.T) {
	for err, want := range map[error]bool{
		errors.New("x"): false, &chat.Error{Type: "cancel", Condition: "not-authorized"}: false, &chat.Error{Type: "cancel", Condition: "conflict"}: false,
		&chat.Error{Type: chat.StreamType, Condition: "system-shutdown"}: false, &chat.Error{Type: chat.StreamType, Condition: "conflict"}: true,
	} {
		if (final(err) != "") != want {
			t.Error(err)
		}
	}
	if !slices.Contains([]string{"kali-xmpp"}, resource) {
		t.Error("another resource does not end the sessions of the version before")
	}
}
