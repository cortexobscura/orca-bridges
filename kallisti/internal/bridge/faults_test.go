package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// runs starts a bridge that must end by itself, and returns its error.
func (w *world) runs(b *Bridge, during func()) error {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	if during != nil {
		during()
	}
	err := <-done
	if ctx.Err() != nil {
		w.t.Fatalf("the bridge goes on\n%s", w.log)
	}
	return err
}

// A send that orca surely refused, and one with an unknown result, need
// different words. Neither is sent again, and the bridge goes on.
func TestSendFailures(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		step step
		say  string
	}{
		"invalid":           {refusal("invalid_argument", ""), sayRefused},
		"no effect":         {refusal("runtime_error", `"effectsApplied":false`), sayRefused},
		"offline, unproven": {refusal("runtime_unavailable", ""), sayUnknown},
		"had an effect":     {refusal("runtime_error", `"effectsApplied":true`), sayUnknown},
		"cut output":        {step{Skip: true, Say: true, Out: `{"ok":true,"result":{"mess`}, sayUnknown},
		"no output":         {step{Skip: true, Say: true}, sayUnknown},
		"no question id":    {step{Skip: true, Say: true, Out: `{"ok":true,"result":{"message":{"to_handle":"orca_session_id:` + chatID + `"}}}`}, sayUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			w.steps("send", c.step)
			w.begin(w.bridge(false))
			w.server.say(message(11, owner, "@kali hidden"))
			w.expect(c.say)
			if n := len(w.calls("send")); n != 1 {
				t.Errorf("%d sends", n)
			}
			w.server.say(message(12, owner, "@kali next"))
			w.expect(c.say, "answer 1")
			if log := w.log.String(); strings.Contains(log, "hidden") || strings.Contains(log, "private words") {
				t.Error("the log holds text of the question or of orca")
			}
		})
	}
}

// Which chat gets the question. It is never the Home Chat.
func TestChatOfTheNextQuestion(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		bot, chat string
		open      []string
		want      string
	}{
		"known":            {botID, chatID, []string{chatID}, chatID},
		"gone":             {botID, chatID, nil, "new"},
		"of another bot":   {homeID, chatID, []string{chatID}, "new"},
		"became home chat": {botID, homeID, []string{chatID}, "new"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			w.set(func(o *orcaWorld) { o.Chats = c.open })
			w.seed(func(s *state) { s.Bot, s.Chat = c.bot, c.chat })
			w.begin(w.bridge(false))
			w.server.say(message(11, owner, "@kali hello"))
			w.expect("answer 1")
			got := w.calls("send")[0]
			if flagOf(got, "--chat") != c.want || flagOf(got, "--to") != "bot:"+botID || flagOf(got, "--from") != terminal {
				t.Errorf("got %q", got)
			}
			if s := w.saved(); s.Bot != botID || s.Chat != chatID {
				t.Errorf("saved bot %s, chat %s", s.Bot, s.Chat)
			}
		})
	}
}

func TestConfiguredChatGoesAway(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.cfg.Chat = chatID
	w.set(func(o *orcaWorld) { o.Chats = []string{chatID} })
	w.begin(w.bridge(false))
	w.set(func(o *orcaWorld) { o.Chats = nil })
	w.server.say(message(11, owner, "@kali hello"))
	w.expect(sayRefused)
	if n := len(w.calls("send")); n != 0 {
		t.Errorf("%d sends", n)
	}
}

// Orca marks mail as read before the bridge has it. Each check here loses its
// output, so only a look at old mail finds the answer.
func TestMailOfAFailedCheckIsNotLost(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	w.steps("wait", slices.Repeat([]step{broken}, 200)...)
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali hello"))
	w.eventually("a wait", func() bool { return len(w.calls("wait")) > 0 })
	w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, answerMail(1, "found")) })
	w.expect("found")
}

// A wait for a late answer can take the answer to the next question before the
// bridge knows the id of that question.
func TestAnswerBeforeItsQuestionID(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.seed(func(s *state) {
		s.Late = []question{{Message: 5, User: owner, At: time.Now(), Sent: time.Now(), ID: "msg_late", Chat: chatID}}
	})
	w.steps("send", step{Until: "sent"})
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali hello"))
	w.eventually("the mail is read", func() bool {
		read := false
		w.set(func(o *orcaWorld) { read = len(o.Mail) == 1 && o.Mail[0].WasRead })
		return read
	})
	w.eventually("the bridge has that mail", func() bool { return strings.Contains(w.log.String(), "mail for no open question") })
	w.release("sent")
	w.expect("answer 1")
}

func TestTranscriptIsReadAgainAfterAFailure(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "notice")
	w.steps("read", broken, refusal("runtime_timeout", ""))
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali hello"))
	w.expect("from the transcript")
}

// A real answer can come while the bridge reads the chat because of a notice.
func TestNoticeAndAnswerGiveOnePost(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "notice")
	w.steps("read", step{Until: "read"})
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali hello"))
	w.eventually("the read", func() bool { return len(w.calls("read")) == 1 })
	w.set(func(o *orcaWorld) { o.Mode = "answer"; o.Mail = append(o.Mail, answerMail(1, "real")) })
	w.expect("real")
	w.release("read")
	w.server.say(message(12, owner, "@kali again"))
	w.expect("real", "answer 2")
}

// Only the first reply counts, also when a restart reads all old mail again.
func TestSecondAnswerIsNotPosted(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	stop := w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali one"))
	w.expect("answer 1")
	w.set(func(o *orcaWorld) { o.Mail = append(o.Mail, answerMail(1, "second")) })
	w.server.say(message(12, owner, "@kali two"))
	w.expect("answer 1", "answer 2")
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	w.begin(w.bridge(false))
	w.server.say(message(13, owner, "@kali three"))
	w.expect("answer 1", "answer 2", "answer 3")
}

func TestAnswerWithNoText(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{"empty": "", "blank": " \n\x00", "no reply": " NO_REPLY\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "silent")
			w.set(func(o *orcaWorld) { o.Mail = []mail{answerMail(1, body)} })
			w.begin(w.bridge(false))
			w.server.say(message(11, owner, "@kali hello"))
			w.expect(sayNothing)
		})
	}
}

// longAnswer makes three messages.
var longAnswer = strings.Repeat(strings.Repeat("x", 99)+"\n", 50)

func TestLongAnswerStaysInOrder(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	var posts atomic.Int32
	// The second part fails two times: before the server has it, and after.
	w.front(func(rw http.ResponseWriter, r *http.Request) bool {
		if !isPost(r) {
			return false
		}
		switch posts.Add(1) {
		case 2:
			rw.WriteHeader(http.StatusRequestTimeout)
			return true
		case 3:
			w.server.serve(noAnswer{http.Header{}}, r)
			panic(http.ErrAbortHandler)
		}
		return false
	})
	w.set(func(o *orcaWorld) { o.Mail = []mail{answerMail(1, longAnswer)} })
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali long"))
	w.eventually("all parts", func() bool { return len(w.server.texts()) >= 3 && w.idle() })
	if got := w.server.texts(); len(got) != 3 || strings.Join(got, "") != strings.TrimSpace(longAnswer) {
		t.Errorf("got %d parts: %q", len(got), got)
	}
	w.server.mu.Lock()
	defer w.server.mu.Unlock()
	for _, p := range w.server.posts {
		if p["reply"] != float64(11) {
			t.Errorf("a part replies to %v", p["reply"])
		}
	}
}

type noAnswer struct{ h http.Header }

func (n noAnswer) Header() http.Header         { return n.h }
func (n noAnswer) Write(b []byte) (int, error) { return len(b), nil }
func (n noAnswer) WriteHeader(int)             {}

// A post that the server will never take must not block the next answers, and
// an answer without its first part must not appear.
func TestRefusedPostDropsOnlyThatAnswer(t *testing.T) {
	t.Parallel()
	// A 400 can be a rule about time, so it is tried again before the drop.
	// The last of the tries has no link to the question.
	for status, tries := range map[int]int{400: 2 + maxRefusals, 404: 1} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "answer")
			w.server.failPosts, w.server.status = tries, status
			w.seed(func(s *state) {
				s.enqueue(5, time.Now(), "part 1", "part 2", "part 3")
				s.enqueue(6, time.Now(), "other answer")
			})
			w.begin(w.bridge(false))
			w.expect(sayNotTaken, "other answer")
			if n := w.replyTo(0); n != 0 {
				t.Errorf("the word of the bridge replies to %d", n)
			}
		})
	}
}

// replyTo returns the message that a post replies to, or 0.
func (w *world) replyTo(post int) int {
	w.server.mu.Lock()
	defer w.server.mu.Unlock()
	n, _ := w.server.posts[post]["reply"].(float64)
	return int(n)
}

// refuses answers each post for which is returns a text with a 400, and that
// text as the reason. It returns the nonces of all posts, in their order.
func (w *world) refuses(is func(post) string) func() []string {
	var mu sync.Mutex
	var nonces []string
	w.front(func(rw http.ResponseWriter, r *http.Request) bool {
		if !isPost(r) {
			return false
		}
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		var p post
		_ = json.Unmarshal(b, &p)
		mu.Lock()
		defer mu.Unlock()
		nonces = append(nonces, p.Nonce)
		why := is(p)
		if why == "" {
			return false
		}
		rw.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(rw).Encode(map[string]string{"error": why})
		return true
	})
	return func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(nonces) }
}

// The server refuses a reply to a message that was deleted, always. The answer
// goes without the link, at once, so the next one does not wait.
func TestAnswerToADeletedQuestion(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	nonces := w.refuses(func(p post) string {
		if p.Reply == 5 {
			return "the message to answer is not in this channel"
		}
		return ""
	})
	w.seed(func(s *state) {
		s.enqueue(5, time.Now(), "part 1", "part 2")
		s.enqueue(6, time.Now(), "other answer")
	})
	b := w.bridge(false)
	b.retryMin, b.retryMax = time.Hour, time.Hour // One wait fails the test.
	w.begin(b)
	w.expect("part 1", "part 2", "other answer")
	if a, b, c := w.replyTo(0), w.replyTo(1), w.replyTo(2); a != 0 || b != 0 || c != 6 {
		t.Errorf("the posts reply to %d, %d and %d", a, b, c)
	}
	if n := nonces(); len(n) != 4 || n[0] != n[1] || n[1] == n[2] {
		t.Errorf("nonces %q", n)
	}
	if strings.Contains(w.log.String(), "not in this channel") {
		t.Error("the log has the text of the server")
	}
}

// A reason that the bridge does not know keeps its tries, and then there is one
// without the link.
func TestAnswerGoesWithoutItsLinkAfterTheLastTry(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	nonces := w.refuses(func(p post) string {
		if p.Reply != 0 {
			return "private words"
		}
		return ""
	})
	w.seed(func(s *state) { s.enqueue(5, time.Now(), "answer") })
	w.begin(w.bridge(false))
	w.expect("answer")
	n := nonces()
	if len(n) != 2+maxRefusals || len(slices.Compact(slices.Clone(n))) != 1 {
		t.Errorf("nonces %q", n)
	}
	if strings.Contains(w.log.String(), "private words") {
		t.Error("the log has the text of the server")
	}
}

// When the server takes nothing at all, the work ends: not even the word of the
// bridge is tried for ever.
func TestServerThatTakesNoPost(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	nonces := w.refuses(func(post) string { return "no" })
	w.seed(func(s *state) { s.enqueue(5, time.Now(), "part 1", "part 2") })
	w.begin(w.bridge(false))
	w.eventually("the end", w.idle)
	if n := nonces(); len(n) != 3+maxRefusals || len(w.server.texts()) != 0 {
		t.Errorf("%d tries", len(n))
	}
}

// The server can refuse a new account that posts two times in 5 seconds with a
// 400. A reply to a member must not make an owner's answer disappear by it.
func TestAnswerSurvivesARefusalForAWhile(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	var mu sync.Mutex
	var nonces []string
	w.front(func(rw http.ResponseWriter, r *http.Request) bool {
		if !isPost(r) {
			return false
		}
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		var p post
		_ = json.Unmarshal(b, &p)
		mu.Lock()
		defer mu.Unlock()
		nonces = append(nonces, p.Nonce)
		// Each part of the answer is refused as often as it may be.
		if len(nonces)%(1+maxRefusals) != 0 {
			rw.WriteHeader(http.StatusBadRequest)
			return true
		}
		return false
	})
	w.seed(func(s *state) { s.enqueue(5, time.Now(), "part 1", "part 2") })
	w.begin(w.bridge(false))
	w.expect("part 1", "part 2")
	mu.Lock()
	defer mu.Unlock()
	for i, n := range nonces {
		if first := nonces[i/(1+maxRefusals)*(1+maxRefusals)]; n == "" || n != first {
			t.Errorf("try %d has another nonce", i)
		}
	}
}

// A repeated post is safe only while the server knows the nonce.
func TestOldPostIsNotRepeated(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.seed(func(s *state) {
		s.enqueue(5, time.Now().Add(-postAge-time.Minute), "old")
		s.enqueue(6, time.Now().Add(-postAge+time.Minute), "young")
	})
	w.begin(w.bridge(false))
	w.expect("young")
}

// The server says 401 also when it cannot look the token up.
func TestOneRefusalOfTheTokenIsWaitedOut(t *testing.T) {
	t.Parallel()
	isChannels := func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/channels") }
	for kind, is := range map[string]func(*http.Request) bool{"start": isChannels, "stream": isStream, "history": isHistory, "post": isPost} {
		for _, status := range []int{401, 403} {
			t.Run(fmt.Sprintf("%s/%d", kind, status), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t, "answer")
				// Two refusals, a success, and two again: only the ones with no
				// success between them count together.
				var tries atomic.Int32
				w.front(func(rw http.ResponseWriter, r *http.Request) bool {
					if !is(r) {
						return false
					}
					if n := tries.Add(1); n == 3 || n > 5 {
						return false
					}
					rw.WriteHeader(status)
					return true
				})
				w.seed(func(*state) {})
				b := w.bridge(false)
				b.Service = true
				w.begin(b)
				w.server.say(message(11, owner, "@kali one"))
				w.expect("answer 1")
				if kind != "start" && kind != "post" {
					w.server.cutStreams()
					w.eventually("the stream again", func() bool { return tries.Load() >= 6 && w.server.open() > 0 })
				}
				w.server.say(message(12, owner, "@kali two"))
				w.expect("answer 1", "answer 2")
			})
		}
	}
}

// A person at a terminal learns at once that the token is wrong.
func TestRefusedTokenAtAStartByHand(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.server.setDown(401)
	if err := w.runs(w.bridge(false), nil); !errors.As(err, new(Stop)) {
		t.Errorf("got %v", err)
	}
	w.server.mu.Lock()
	defer w.server.mu.Unlock()
	if w.server.calls != 1 {
		t.Errorf("%d tries", w.server.calls)
	}
}

// A token that ended must stop the bridge. A loop of refused requests can get
// the account banned.
func TestRefusedTokenStopsTheBridge(t *testing.T) {
	t.Parallel()
	for kind, is := range map[string]func(*http.Request) bool{"stream": isStream, "history": isHistory, "post": isPost} {
		for _, status := range []int{401, 403} {
			t.Run(fmt.Sprintf("%s/%d", kind, status), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t, "answer")
				var tries atomic.Int32
				w.front(func(rw http.ResponseWriter, r *http.Request) bool {
					if !is(r) {
						return false
					}
					tries.Add(1)
					rw.WriteHeader(status)
					return true
				})
				w.seed(func(s *state) { s.enqueue(5, time.Now(), "waits") })
				err := w.runs(w.bridge(false), nil)
				if err == nil || !strings.Contains(err.Error(), "access token") || strings.Contains(err.Error(), goodPAT) {
					t.Errorf("got %v", err)
				}
				if n := tries.Load(); n != 3 {
					t.Errorf("%d tries", n)
				}
				if kind == "post" && len(w.saved().Outbox) != 1 {
					t.Error("the answer is lost")
				}
			})
		}
	}
}

// Other failures of the server are waited out, and no message is lost.
func TestServerFailuresAreWaitedOut(t *testing.T) {
	t.Parallel()
	for kind, is := range map[string]func(*http.Request) bool{"stream": isStream, "history": isHistory} {
		for _, status := range []int{429, 500, 302, 0} {
			t.Run(fmt.Sprintf("%s/%d", kind, status), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t, "answer")
				var tries atomic.Int32
				w.front(func(rw http.ResponseWriter, r *http.Request) bool {
					if !is(r) || tries.Add(1) > 3 {
						return false
					}
					if status == 0 {
						panic(http.ErrAbortHandler)
					}
					rw.Header().Set("Location", "/elsewhere")
					rw.WriteHeader(status)
					return true
				})
				w.seed(func(*state) {})
				// It came while no bridge ran, so only the history has it.
				w.server.say(message(11, owner, "@kali missed"))
				w.begin(w.bridge(false))
				w.expect("answer 1")
				if n := tries.Load(); n < 4 {
					t.Errorf("%d tries", n)
				}
			})
		}
	}
}

func TestBackoffGrowsToItsLimit(t *testing.T) {
	b := &Bridge{retryMin: time.Second, retryMax: time.Minute}
	for fails, want := range map[int]time.Duration{0: time.Second, 1: 2 * time.Second, 5: 32 * time.Second, 6: time.Minute, 1 << 20: time.Minute} {
		if got := b.backoff(fails); got != want {
			t.Errorf("%d fails: got %v", fails, got)
		}
	}
}

// A decision that is not on the disk must not act.
func TestDiskFailureStopsBeforeTheBot(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	err := w.runs(w.bridge(false), func() {
		w.eventually("stream", func() bool { return w.server.open() > 0 })
		// The start of kali post would make the state folder again, or put its
		// socket there while the folder goes away. A long path has no socket.
		w.eventually("kali post", func() bool {
			_, err := os.Lstat(socketPath(w.cfg))
			return err == nil || strings.Contains(w.log.String(), "kali post does not work")
		})
		if err := os.RemoveAll(filepath.Dir(w.cfg.StateFile)); err != nil {
			t.Fatal(err)
		}
		w.server.say(message(11, owner, "@kali hello"))
	})
	if err == nil || !strings.Contains(err.Error(), "save state") {
		t.Errorf("got %v", err)
	}
	if n := len(w.calls("send")); n != 0 || len(w.server.texts()) != 0 {
		t.Errorf("%d sends, posts %q", n, w.server.texts())
	}
}
