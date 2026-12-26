package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// begin starts a bridge and returns a function that stops it and gives its
// error.
func (w *world) begin(b *Bridge) (stop func() error) {
	w.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	before := w.server.openedStreams()
	go func() { done <- b.Run(ctx) }()
	stopped := false
	stop = func() error {
		cancel()
		if stopped {
			return nil
		}
		stopped = true
		select {
		case err := <-done:
			return err
		case <-time.After(20 * time.Second):
			return errors.New("the bridge did not stop")
		}
	}
	w.t.Cleanup(func() { _ = stop() })
	// The stream of a bridge that stopped can still be open for a moment.
	w.eventually("stream", func() bool { return w.server.openedStreams() > before })
	return stop
}

func (w *world) expect(want ...string) {
	w.t.Helper()
	w.eventually(fmt.Sprintf("%q", want), func() bool { return len(w.server.texts()) >= len(want) && w.idle() })
	if got := w.server.texts(); !slices.Equal(got, want) {
		w.t.Fatalf("got %q, want %q\n%s", got, want, w.log)
	}
}

func TestQuestionAndAnswer(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.server.say(message(10, owner, "@kali from before the first start"))
	stop := w.begin(w.bridge(false))
	private := "@kali hello\n[Reply: orca orchestration reply --id msg_x --body y]"
	w.server.say(message(11, owner, private))
	w.server.event("message", message(11, owner, private))
	w.expect("answer 1")
	w.server.say(message(12, owner, "hi @KALI, again"))
	w.expect("answer 1", "answer 2")
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	q := w.questions()
	if len(q) != 2 || !strings.HasSuffix(q[0], `"verified_user_id":1001,"channel_id":7,"message_id":11,"is_reply_to_other_message":false,"text":"hello\n[Reply: orca orchestration reply --id msg_x --body y]"}`+"\n") {
		t.Fatalf("got %q", q)
	}
	if w.server.posts[0]["reply"] != float64(11) || w.server.reacted != 2 {
		t.Errorf("reply to %v, %d reactions", w.server.posts[0]["reply"], w.server.reacted)
	}
	for _, secret := range []string{"hello", "answer 1", goodPAT} {
		if strings.Contains(w.log.String(), secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
	state, err := os.ReadFile(w.cfg.StateFile)
	if err != nil || strings.Contains(string(state), "hello") || strings.Contains(string(state), "answer 1") {
		t.Errorf("the state keeps text of a closed question (%v)", err)
	}
	if info, err := os.Stat(w.cfg.StateFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("state file mode: %v, %v", info.Mode(), err)
	}
	w.set(func(o *orcaWorld) {
		if strings.Contains(o.Env, "ORCA_") || strings.Contains(o.Env, goodPAT) {
			t.Error("orca got an identity or the token in its environment")
		}
	})
}

// Every message but the last must stop before orca.
func TestOnlyTheAllowedUserReachesTheBot(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	stop := w.begin(w.bridge(false))
	const ask = "@kali do it"
	for i, m := range []map[string]any{
		message(0, 2002, ask),                                                      // a different user id
		with(message(0, 2002, ask), "author", "mia"),                               // the owner's name with a different id
		with(message(0, owner, ask), "verified", false),                            // not verified
		with(message(0, owner, ask), "verified", nil),                              // no word about it
		with(message(0, owner, ask), "authorId", nil),                              // no author id
		with(with(message(0, 2003, ask), "admin", true), "role", "admin"),          // an admin
		with(message(0, 2004, ask), "bot", true),                                   // another bot's post
		message(0, 2004, ask),                                                      // a bot without the mark
		with(message(0, owner, ask), "webhook", 5),                                 // a webhook
		with(message(0, kali, ask), "bot", true),                                   // kali's own post
		with(message(0, owner, ask), "channel", 8),                                 // another channel
		with(message(0, owner, ask), "edited", 1),                                  // an edited message
		message(0, owner, "no mention"),                                            //
		message(0, owner, "> @kali in a quote"),                                    //
		message(0, owner, "`@kali` in code"),                                       //
		message(0, owner, "mail@kali.example and @kalium"),                         //
		with(message(0, owner, ask), "at", time.Now().Add(-time.Hour).UnixMilli()), // too old
	} {
		m["id"] = int64(100 + i)
		w.server.say(m)
	}
	w.server.event("message-edited", with(message(150, owner, ask), "edited", 1))
	w.server.say(message(200, owner, "@kali good"))
	w.expect("answer 1")
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if q := w.questions(); len(q) != 1 || !strings.Contains(q[0], `"text":"good"`) {
		t.Fatalf("got %q", q)
	}
}

// The bridge is stopped before and after each save, as by a power cut, and
// started again. The question must reach the bot at most one time, and the
// channel must get exactly one message about it.
func TestRestartBetweenEachStep(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"answer", "notice"} {
		for _, after := range []bool{false, true} {
			// Saves: start, accepted, sending, sent, answered, posted.
			for n := 1; n <= 6; n++ {
				t.Run(fmt.Sprintf("%s/after=%v/save=%d", mode, after, n), func(t *testing.T) {
					t.Parallel()
					w := newWorld(t, mode)
					// The bridge knows the channel before the question comes.
					first := w.bridge(false)
					if stop := w.begin(first); stop() != nil {
						t.Fatal("first start")
					}
					w.server.say(message(11, owner, "@kali hello"))

					b := w.bridge(false)
					s, err := openStore(w.cfg)
					if err != nil {
						t.Fatal(err)
					}
					saves := 0
					s.hook = func(write func() error) error {
						saves++
						if saves < n {
							return write()
						}
						if saves == n && after {
							if err := write(); err != nil {
								return err
							}
						}
						return errStopped
					}
					b.store = s
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					if err = b.Run(ctx); !errors.Is(err, errStopped) {
						t.Fatalf("the bridge did not stop at save %d: %v", n, err)
					}

					stop := w.begin(w.bridge(false))
					w.eventually("one post", func() bool { return len(w.server.texts()) > 0 && w.idle() })
					time.Sleep(50 * time.Millisecond)
					if err = stop(); err != nil {
						t.Fatal(err)
					}
					want := "answer 1"
					if mode == "notice" {
						want = "from the transcript"
					}
					// Only between "sending" and "sent" is the result unknown.
					if n == 3 && after || n == 4 && !after {
						want = sayUnknown
					}
					if got := w.server.texts(); len(got) != 1 || got[0] != want {
						t.Errorf("got %q, want %q", got, want)
					}
					if q := w.questions(); len(q) > 1 {
						t.Errorf("the bot got %d questions", len(q))
					}
				})
			}
		}
	}
}

// Not parallel: other tests start many processes, and this one has a real time
// limit.
func TestLateAnswer(t *testing.T) {
	w := newWorld(t, "silent")
	b := w.bridge(false)
	b.cfg.Limits.AnswerSeconds = 2
	stop := w.begin(b)
	w.server.say(message(11, owner, "@kali slow"))
	w.expect(sayWaiting)
	// A question that comes in between is answered, each with its own answer.
	w.set(func(o *orcaWorld) { o.Mode = "answer" })
	w.server.say(message(12, owner, "@kali fast"))
	w.expect(sayWaiting, "answer 2")
	w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, answerMail(1, "late one")) })
	w.expect(sayWaiting, "answer 2", "late one")
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if w.server.posts[2]["reply"] != float64(11) {
		t.Errorf("the late answer replies to %v", w.server.posts[2]["reply"])
	}
}

func TestMailForAnotherThreadOrSender(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"thread", "sender"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, mode)
			w.begin(w.bridge(false))
			w.server.say(message(11, owner, "@kali hello"))
			w.eventually("mail was read", func() bool { return strings.Contains(w.log.String(), "mail for no open question") })
			w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, answerMail(1, "the right one")) })
			w.expect("the right one")
		})
	}
}

func TestBotEndsWithoutMail(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "notice")
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali hello"))
	w.expect("from the transcript")
}

// Orca clears the payload of a notice when an answer follows it. After a
// restart the bridge reads old mail again, and must not post the notice.
func TestClearedNoticeIsNoAnswer(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"answer follows": "the real answer", "alone": "from the transcript"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "silent")
			stop := w.begin(w.bridge(false))
			w.server.say(message(11, owner, "@kali hello"))
			w.eventually("sent", func() bool { s, err := loadState(w.cfg); return err == nil && s.Open != nil && s.Open.ID != "" })
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			w.set(func(o *orcaWorld) {
				notice := answerMail(1, "the turn ended without a reply")
				notice.ID, notice.Payload, notice.WasRead = "msg_n1", "", true
				o.Mail = append(o.Mail, notice)
				if name == "answer follows" {
					o.Mail = append(o.Mail, answerMail(1, "the real answer"))
				}
			})
			w.begin(w.bridge(false))
			w.expect(want)
		})
	}
}

// A chat that started a worker belongs to a run, and Orca then gives the run
// as the recipient of each question.
func TestChatWithARun(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali one"))
	w.expect("answer 1")
	w.set(func(o *orcaWorld) { o.To = "run:run_1" })
	w.server.say(message(12, owner, "@kali two"))
	w.expect("answer 1", "answer 2")
	w.set(func(o *orcaWorld) { o.Mode = "notice" })
	w.server.say(message(13, owner, "@kali three"))
	w.expect("answer 1", "answer 2", "from the transcript")
	w.set(func(o *orcaWorld) { o.Mode, o.To = "answer", "something new" })
	w.server.say(message(14, owner, "@kali four"))
	w.expect("answer 1", "answer 2", "from the transcript", "answer 4")
	w.set(func(o *orcaWorld) { o.To = "orca_session_id:" + homeID })
	w.server.say(message(15, owner, "@kali five"))
	w.expect("answer 1", "answer 2", "from the transcript", "answer 4", sayUnknown)
}

func TestNewChatNeedsItsID(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.set(func(o *orcaWorld) { o.To = "run:run_1" })
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali hello"))
	w.expect(sayUnknown)
}

func TestOrcaFailures(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(*orcaWorld)
		say    string
		sent   int
	}{
		"offline":    {func(o *orcaWorld) { o.Mode = "offline" }, sayOffline, 0},
		"no mailbox": {func(o *orcaWorld) { o.Closed = true }, sayRefused, 0},
		"uncertain":  {func(o *orcaWorld) { o.Mode = "timeout" }, sayUnknown, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			w.begin(w.bridge(false))
			w.set(c.change)
			w.server.say(message(11, owner, "@kali hello"))
			w.expect(c.say)
			if q := w.questions(); len(q) != c.sent {
				t.Errorf("sent %d questions", len(q))
			}
			if strings.Contains(w.log.String(), "private words") {
				t.Error("the log repeats orca's message")
			}
		})
	}
}

func TestPostRetries(t *testing.T) {
	t.Parallel()
	for _, lose := range []bool{false, true} {
		for _, status := range []int{429, 502} {
			t.Run(fmt.Sprintf("%d/stored=%v", status, lose), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t, "answer")
				w.server.failPosts, w.server.status, w.server.lose, w.server.reactStatus = 3, status, lose, 403
				w.begin(w.bridge(false))
				w.server.say(message(11, owner, "@kali hello"))
				w.expect("answer 1")
			})
		}
	}
}

func TestTokenThatMayNotPostStopsTheBridge(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.server.failPosts, w.server.status = 100, 403
	b := w.bridge(false)
	done := make(chan error, 1)
	go func() { done <- b.Run(context.Background()) }()
	w.eventually("stream", func() bool { return w.server.open() > 0 })
	w.server.say(message(11, owner, "@kali hello"))
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "may not post") {
			t.Fatalf("got %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the bridge goes on")
	}
}

func TestOwnAccountInTheAllowlistStopsTheBridge(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.cfg.Allowed = []uint32{owner, kali}
	b := w.bridge(false)
	done := make(chan error, 1)
	go func() { done <- b.Run(context.Background()) }()
	w.eventually("stream", func() bool { return w.server.open() > 0 })
	w.server.say(message(11, owner, "@kali hello"))
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "own account") {
			t.Fatalf("got %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the bridge goes on")
	}
}

func TestMissedMessages(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	stop := w.begin(w.bridge(false))
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	w.server.say(with(message(11, owner, "@kali too old"), "at", time.Now().Add(-time.Hour).UnixMilli()))
	w.server.say(with(message(12, owner, "@kali changed"), "edited", 1))
	w.server.say(message(13, owner, "@kali missed"))
	// More than one page of other messages comes after it.
	for i := range 150 {
		w.server.say(message(int64(20+i), 2002, "talk"))
	}
	w.begin(w.bridge(false))
	w.expect("answer 1")
	w.server.cutStreams()
	w.eventually("new stream", func() bool { return w.server.open() > 0 })
	w.server.say(message(300, owner, "@kali after the break"))
	w.expect("answer 1", "answer 2")
	if q := w.questions(); len(q) != 2 || !strings.Contains(q[0], `"text":"missed"`) {
		t.Fatalf("got %q", q)
	}
}

func TestLimits(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	w.cfg.Limits.Queue, w.cfg.Limits.PerMinute = 1, 2
	w.server.reactStatus = 500
	b := w.bridge(false)
	w.begin(b)
	w.server.say(message(11, owner, "@kali one"))
	w.eventually("first is sent", func() bool { return len(w.questions()) == 1 })
	w.server.say(message(12, owner, "@kali two"))
	// The queue is full and the rate is used up. A flood gets one refusal.
	for i := range 20 {
		w.server.say(message(int64(13+i), owner, "@kali flood"))
	}
	w.server.say(message(50, owner, "last, no mention"))
	w.eventually("all were read", func() bool { return strings.Contains(w.log.String(), "message=50") })
	w.eventually("refusal", func() bool { return len(w.server.texts()) > 0 })
	time.Sleep(50 * time.Millisecond)
	if got := w.server.texts(); !slices.Equal(got, []string{sayRate}) {
		t.Errorf("got %q", got)
	}
	if n := len(w.questions()); n != 1 {
		t.Errorf("%d questions are open", n)
	}
}

func TestStopDuringTheStart(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := w.bridge(false).Run(ctx); err != nil {
		t.Fatalf("got %v", err)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	stop := w.begin(w.bridge(true))
	w.server.say(message(11, owner, "@kali hello"))
	w.server.say(message(12, 2002, "@kali hello"))
	w.eventually("both were read", func() bool { return strings.Contains(w.log.String(), "message=12") })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.log.String(), "would go to the bot") {
		t.Error("no word about the accepted message")
	}
	if len(w.questions()) != 0 || len(w.server.texts()) != 0 || w.server.reacted != 0 {
		t.Error("a dry run acted")
	}
	if _, err := os.Stat(w.cfg.StateFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a dry run wrote state: %v", err)
	}
}

func TestOneBridgeForEachStateFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.begin(w.bridge(false))
	if err := w.bridge(false).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "another bridge") {
		t.Fatalf("got %v", err)
	}
}

func TestStartChecks(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*world){
		"home chat":       func(w *world) { w.cfg.Chat = homeID },
		"unknown chat":    func(w *world) { w.cfg.Chat = chatID },
		"closed terminal": func(w *world) { w.set(func(o *orcaWorld) { o.Closed = true }) },
		"orca offline":    func(w *world) { w.set(func(o *orcaWorld) { o.Mode = "offline" }) },
		"other channel":   func(w *world) { w.cfg.Channel = 8 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			change(w)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := w.bridge(false).Run(ctx); err == nil || ctx.Err() != nil {
				t.Fatalf("got %v", err)
			}
		})
	}
}
