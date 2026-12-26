package bridge

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// posting gives a world a short path for the state, because the path of a
// socket has a limit of 104 bytes on a mac.
func posting(t *testing.T) *world {
	w := newWorld(t, "answer")
	dir, err := os.MkdirTemp("/tmp", "kali")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	w.cfg.StateFile = filepath.Join(dir, "state.json")
	return w
}

func (w *world) listens() {
	w.t.Helper()
	w.eventually("socket", func() bool {
		// The file is there a moment before the bridge listens.
		c, err := net.Dial("unix", socketPath(w.cfg))
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	})
}

func TestPost(t *testing.T) {
	t.Parallel()
	w := posting(t)
	// What a bridge leaves that was killed, in a folder that is open to all.
	if err := os.MkdirAll(filepath.Dir(socketPath(w.cfg)), 0o755); err != nil {
		t.Fatal(err)
	}
	b := w.bridge(false)
	stop := w.begin(b)
	w.listens()
	if info, err := os.Stat(filepath.Dir(socketPath(w.cfg))); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("got %v, %v", info.Mode(), err)
	}
	r, err := Post(w.cfg, "  the worker is done @everyone "+silentForm+"\n")
	if err != nil || !slices.Equal(r.Messages, []int64{5000}) {
		t.Fatalf("got %+v, %v", r, err)
	}
	if got := w.server.texts(); len(got) != 1 || got[0] != "the worker is done @\u200beveryone" || w.server.posts[0]["reply"] != nil {
		t.Fatalf("got %q", got)
	}
	// A reply to it is an address, also after a restart.
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	stop = w.begin(w.bridge(false))
	w.server.say(replyTo(message(6000, owner, "which one?"), 5000))
	w.expect("the worker is done @\u200beveryone", "answer 1")
	if a := w.asked(1); !a.Clear || a.Text != "which one?" {
		t.Errorf("got %+v", a)
	}
	w.listens()
	if r, err = Post(w.cfg, strings.Repeat("a", 2*partChars)+"b"); err != nil || len(r.Messages) != 3 {
		t.Errorf("got %+v, %v", r, err)
	}
	for text, want := range map[string]string{
		" \n":                      "no text",
		silentForm:                 "no text",
		"\xff":                     "utf-8",
		strings.Repeat("a", 6001):  "can have 6000",
		strings.Repeat("a", 1<<19): "too long",
	} {
		if _, err := Post(w.cfg, text); err == nil || !strings.Contains(err.Error(), "not posted") || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	if strings.Contains(w.log.String(), "worker is done") {
		t.Error("the log holds the text")
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := Post(w.cfg, "x"); err == nil || !strings.Contains(err.Error(), "no bridge takes posts") {
		t.Errorf("got %v", err)
	}
	if n := len(w.server.texts()); n != 5 {
		t.Errorf("%d posts", n)
	}
}

func TestPostIsLimited(t *testing.T) {
	t.Parallel()
	w := posting(t)
	w.begin(w.bridge(false))
	w.listens()
	for range postsPerMinute {
		if _, err := Post(w.cfg, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Post(w.cfg, "x"); err == nil || !strings.Contains(err.Error(), "too many posts") {
		t.Errorf("got %v", err)
	}
	if n := len(w.server.texts()); n != postsPerMinute {
		t.Errorf("%d posts", n)
	}
}

func TestPostFailures(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		fail, status int
		lose         bool
		want         string
	}{
		"a lost answer":    {2, 502, true, ""},
		"slow mode":        {2, 429, false, ""},
		"refused":          {1, 403, false, "0 of 1 messages posted: kallisti answered http 403"},
		"refused for long": {100, 400, false, "0 of 1 messages posted: kallisti answered http 400"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := posting(t)
			w.server.failPosts, w.server.status, w.server.lose = c.fail, c.status, c.lose
			w.begin(w.bridge(false))
			w.listens()
			r, err := Post(w.cfg, "x")
			if c.want == "" && (err != nil || len(r.Messages) != 1 || len(w.server.texts()) != 1) {
				t.Errorf("got %+v, %v", r, err)
			}
			if c.want != "" && (err == nil || err.Error() != c.want) {
				t.Errorf("got %v", err)
			}
		})
	}
}

// A stop during a post ends it, and the caller learns that the result is open.
func TestStopDuringALocalPost(t *testing.T) {
	t.Parallel()
	w := posting(t)
	w.server.failPosts, w.server.status = 1000, 502
	stop := w.begin(w.bridge(false))
	w.listens()
	got := make(chan error, 1)
	go func() { _, err := Post(w.cfg, "x"); got <- err }()
	w.eventually("a try", func() bool { w.server.mu.Lock(); defer w.server.mu.Unlock(); return w.server.failPosts < 1000 })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-got:
		if err == nil || !strings.Contains(err.Error(), "may be in the channel") {
			t.Errorf("got %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the caller waits")
	}
}

func TestPostCommandInTheQuestion(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	b := w.bridge(false)
	b.PostCommand = "'/x/kali' post -config '/y'"
	w.begin(b)
	w.server.say(message(11, owner, "@kali say `kali post`"))
	w.expect("answer 1")
	if q := w.questions()[0]; !strings.Contains(q, "with `'/x/kali' post -config '/y'`.") || !strings.Contains(q, "\"say `kali post`\"") {
		t.Errorf("got %q", q)
	}
}
