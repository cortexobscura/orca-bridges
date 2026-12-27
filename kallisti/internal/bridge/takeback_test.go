package bridge

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// replies returns the message that each post answers.
func (w *world) replies() []int64 {
	w.server.mu.Lock()
	defer w.server.mu.Unlock()
	var ids []int64
	for _, p := range w.server.posts {
		id, _ := p["reply"].(float64) // It is 0 for a post with no link.
		ids = append(ids, int64(id))
	}
	return ids
}

func TestTakenBackWhileOrcaIsClosed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(*chatServer)
		late   []string
		posts  []string
		reply  []int64
	}{
		"all deleted":  {func(s *chatServer) { s.remove(11, 12, 13) }, nil, []string{offlineNow}, []int64{11}},
		"one deleted":  {func(s *chatServer) { s.remove(12) }, []string{"one", "three"}, []string{offlineNow, "answer 1"}, []int64{11, 13}},
		"last deleted": {func(s *chatServer) { s.remove(13) }, []string{"one", "two"}, []string{offlineNow, "answer 1"}, []int64{11, 12}},
		"one edited": {func(s *chatServer) { s.edit(12, "@kali do NOT") }, []string{"one", "three"},
			[]string{offlineNow, sayTakenBack, "answer 1"}, []int64{11, 12, 13}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "offline")
			stop := w.begin(w.asService())
			for i, text := range []string{"one", "two", "three"} {
				w.server.say(message(int64(11+i), owner, "@kali "+text))
			}
			w.held(3)
			// No event says it, as in a break of the stream or a restart.
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			c.change(w.server)
			w.begin(w.asService())
			w.mode("answer")
			w.logs(1, "deleted or edited before the bot got it")
			w.expect(c.posts...)
			if c.late == nil {
				w.stays(0, c.posts...)
			} else if got, texts := w.caughtUp(1); !slices.Equal(texts, c.late) || strings.Contains(w.questions()[0], `"recent_messages":`) {
				t.Errorf("got %+v", got)
			}
			if got := w.replies(); !slices.Equal(got, c.reply) {
				t.Errorf("replies to %v", got)
			}
		})
	}
}

// The other question waits behind an open one, also in a break of the stream.
func TestTakenBackInTheQueue(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		texts  []string
		change func(*chatServer)
		posts  []string
		reply  int64
	}{
		"deleted":     {[]string{"@kali deploy"}, func(s *chatServer) { s.remove(20) }, nil, 0},
		"edited":      {[]string{"@kali deploy"}, func(s *chatServer) { s.edit(20, "@kali do NOT deploy") }, []string{sayTakenBack}, 20},
		"middle part": {[]string{"@kali deploy", "to production", "now"}, func(s *chatServer) { s.remove(21) }, []string{sayTakenBack}, 22},
		"last part":   {[]string{"@kali deploy", "to production", "now"}, func(s *chatServer) { s.remove(22) }, []string{sayTakenBack}, 21},
		"all parts":   {[]string{"@kali deploy", "to production", "now"}, func(s *chatServer) { s.remove(20, 21, 22) }, nil, 0},
		"no address":  {[]string{"deploy", "now"}, func(s *chatServer) { s.edit(20, "wait") }, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := natural(t, "silent")
			b := w.bridge(false)
			b.quiet = 500 * time.Millisecond
			w.begin(b)
			w.server.say(message(11, owner, "@kali long work"))
			w.asked(1)
			w.eventually("the first is open", func() bool { q := w.saved().Open; return q != nil && q.ID != "" })
			for i, text := range c.texts {
				w.server.say(message(int64(20+i), owner, text))
			}
			w.eventually("the question", func() bool {
				q := w.saved().Queue
				return len(q) == 1 && len(q[0].ids()) == len(c.texts)
			})
			time.Sleep(b.quiet) // An edit before the end of it is a repair.
			w.server.cutStreams()
			c.change(w.server)
			w.mail(answerMail(1, "done"))
			w.logs(1, "deleted or edited before the bot got it")
			w.expect(append([]string{"done"}, c.posts...)...)
			w.stays(1, append([]string{"done"}, c.posts...)...)
			if r := w.replies(); len(c.posts) > 0 && r[1] != c.reply {
				t.Errorf("replies to %v", r)
			}
		})
	}
}

// Orca has the first attempt already, and its answer still counts.
func TestTakenBackBeforeTheSecondAttempt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(*chatServer)
		posts  []string
	}{
		"deleted": {func(s *chatServer) { s.remove(11) }, nil},
		"edited":  {func(s *chatServer) { s.edit(11, "never mind") }, []string{sayFailed}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "silent")
			w.asked1()
			w.seed(func(s *state) { s.Queue = []question{failedOnce(owner, false)} })
			c.change(w.server)
			w.begin(w.bridge(false))
			w.logs(1, "deleted or edited before the bot got it")
			w.expect(c.posts...)
			w.stays(1, c.posts...)
			w.mail(answerMail(1, "the disk"))
			w.expect(append(slices.Clone(c.posts), "the disk")...)
		})
	}
}

// The bot had both messages in its first turn. The second one has only the rest,
// says so, and is still the last one.
func TestPartlyTakenBackBeforeTheSecondAttempt(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	w.asked1()
	w.seed(func(s *state) {
		q := failedOnce(owner, false)
		one, two := q, q
		one.Failed, two.Failed = nil, nil
		one.Text, two.Message, two.Text = "show the log", 12, "deploy production"
		q.Message, q.First, q.Text, q.Missed = 12, 11, "", []question{one, two}
		s.Queue = []question{q}
	})
	w.server.edit(12, "@kali do NOT deploy")
	w.begin(w.bridge(false))
	if _, texts := w.caughtUp(2); !slices.Equal(texts, []string{"show the log"}) {
		t.Errorf("got %q", texts)
	}
	if q := w.questions()[1]; !strings.Contains(q, retryInstructions+fewerInstructions) {
		t.Errorf("the bot does not hear that a message was taken back: %q", q)
	}
	w.eventually("the second is sent", func() bool { s := w.saved(); return s.find("msg_q2") != nil })
	w.mail(failedMail(2))
	w.eventually("the end", func() bool { l := w.saved().Late; return len(l) == 1 && l[0].Ended })
	w.expect(sayTakenBackLate, sayFailed)
	w.stays(2, sayTakenBackLate, sayFailed)
	if got := w.replies(); !slices.Equal(got, []int64{12, 11}) {
		t.Errorf("replies to %v", got)
	}
}

// The newest message is gone, so a late answer replies to the one before it.
func TestLateAnswerRepliesToAMessageThatIsThere(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "silent")
	w.asked1()
	w.seed(func(s *state) {
		q := failedOnce(owner, false)
		q.Message, q.First, q.Parts = 12, 11, []int64{11, 12}
		s.Queue = []question{q}
	})
	w.server.remove(12)
	w.begin(w.bridge(false))
	w.expect(sayFailed)
	w.mail(answerMail(1, "the disk"))
	w.expect(sayFailed, "the disk")
	if got := w.replies(); !slices.Equal(got, []int64{11, 11}) {
		t.Errorf("replies to %v", got)
	}
}

// A file goes with its message, also when the owner only took the file off it. A
// message that the server sends again with a preview is not an edited one.
func TestTakenBackWithAFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "offline")
	w.begin(w.asService())
	for i, name := range []string{"deleted.png", "edited.png", "stays.png"} {
		w.server.say(withFiles(message(int64(11+i), owner, "@kali look"), upload(name)))
	}
	w.server.say(withFiles(message(14, owner, "@kali"), upload("alone.png")))
	w.held(4)
	w.server.remove(11, 14)
	w.server.edit(12, "@kali look")
	w.server.event("message-edited", withFiles(message(13, owner, "@kali look"), upload("stays.png")))
	w.mode("answer")
	w.expect(offlineNow, sayTakenBack, "answer 1")
	q := w.questions()[0]
	if !strings.Contains(q, "stays.png") || strings.Contains(q, "deleted.png") || strings.Contains(q, "edited.png") || strings.Contains(q, "alone.png") {
		t.Errorf("got %q", q)
	}
}

func TestContextHasNoDeletedMessage(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "a secret"))
	w.server.say(message(12, owner, "an old text"))
	w.server.say(message(13, owner, "it stays"))
	w.server.remove(11)
	w.server.edit(12, "a new text")
	w.server.say(message(14, owner, "@kali hello"))
	if r := w.asked(1).Recent; len(r) != 1 || r[0].Text != "it stays" {
		t.Errorf("got %+v", r)
	}
}

// When the server does not say if the message is still there, it waits.
func TestQuestionWaitsUntilItIsReadAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	var down atomic.Bool
	down.Store(true)
	w.front(func(rw http.ResponseWriter, r *http.Request) bool {
		if isHistory(r) && r.URL.Query().Has("before") && down.Load() {
			rw.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	})
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali hello"))
	w.logs(3, "could not be read again")
	w.stays(0)
	down.Store(false)
	w.expect("answer 1")
}

func TestReread(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	for id := range int64(500) {
		if id != 40 {
			w.server.messages = append(w.server.messages, message(id+1, owner, "x"))
		}
	}
	w.server.edit(300, "y")
	w.server.calls = 0
	there, err := w.bridge(false).reread(context.Background(), []int64{41, 450, 300, 449, 42, 900})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64][2]bool{41: {false, false}, 42: {true, true}, 300: {false, true}, 449: {true, true}, 450: {true, true}, 900: {false, false}} {
		if m, ok := there[id]; (ok && m.Edited == 0) != want[0] || ok != want[1] {
			t.Errorf("message %d: got %+v, %v", id, m, ok)
		}
	}
	// 401 to 500, 201 to 300, and the first 42.
	if w.server.calls != 3 {
		t.Errorf("%d calls", w.server.calls)
	}
}

// A question that an older version joined has only two of its messages.
func TestPartsOfAnOldQuestion(t *testing.T) {
	for _, c := range []struct {
		q    question
		want []int64
	}{
		{question{Message: 5}, []int64{5}},
		{question{Message: 5, First: 3}, []int64{3, 5}},
		{join(question{Message: 5, First: 3}, question{Message: 6}), []int64{3, 5, 6}},
	} {
		if got := c.q.ids(); !slices.Equal(got, c.want) {
			t.Errorf("got %v, want %v", got, c.want)
		}
	}
}
