package probe

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb"
	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb/chatdbtest"
)

var codeForm = regexp.MustCompile(`(?m)^  ([A-Z2-7]{8})$`)

type pairing struct {
	Pairer
	ahead *atomic.Int64 // the clock is so much ahead
	t     *testing.T
	db    chatdbtest.DB
	out   *screen
	in    *io.PipeWriter
	done  chan error
	code  string
}

// startPairing runs a pairing and waits for its code.
func startPairing(t *testing.T) *pairing {
	t.Helper()
	db, out := chatdbtest.New(t), &screen{}
	in, w := io.Pipe()
	ahead, clock := &atomic.Int64{}, fast()
	now := func() time.Time { return clock().Add(time.Duration(ahead.Load())) }
	p := &pairing{ahead: ahead, t: t, db: db, out: out, in: w, done: make(chan error, 1), Pairer: Pairer{Dir: filepath.Join(t.TempDir(), "bot"),
		DB: db.Reader(), Owner: "Owner@example.org", Bot: chatdbtest.Bot, In: in, Out: out, Poll: 10 * time.Millisecond, Now: now}}
	go func() { p.done <- p.Run(t.Context()) }()
	p.until("the code")
	p.code = codeForm.FindStringSubmatch(out.String())[1]
	return p
}

func (p *pairing) until(text string) {
	p.t.Helper()
	if text == "the code" {
		text = "10 minutes"
	}
	for end := time.Now().Add(20 * time.Second); !strings.Contains(p.out.String(), text); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			p.t.Fatalf("%q did not come:\n%s", text, p.out)
		}
	}
}

func (p *pairing) end() error {
	p.t.Helper()
	select {
	case err := <-p.done:
		return err
	case <-time.After(30 * time.Second):
		p.t.Fatalf("no end:\n%s", p.out)
		return nil
	}
}

func (p *pairing) unpaired() {
	p.t.Helper()
	if _, err := os.Stat(statePath(p.Dir)); !os.IsNotExist(err) {
		p.t.Error("there is a pairing")
	}
}

func TestPair(t *testing.T) {
	t.Parallel()
	p := startPairing(t)
	sent := time.Now().Add(-time.Second)
	p.db.Add(t, msg{Text: " " + strings.ToLower(p.code) + "\n", Time: sent})
	p.until("type yes")
	p.db.Add(t, msg{Text: "too early"})
	p.unpaired()
	_, _ = io.WriteString(p.in, "yes\n")
	if err := p.end(); err != nil {
		t.Fatal(err)
	}
	s, err := load(p.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.Pairing.Owner != chatdbtest.Owner || s.Pairing.Bot != chatdbtest.Bot || s.Pairing.Chat != chatdbtest.Chat ||
		s.Pairing.Row != 3 || s.After != 3 || s.Pairing.Date != sent.Sub(time.Unix(978307200, 0)).Nanoseconds() || s.File == "" {
		t.Errorf("got %+v", s)
	}
	b, err := os.ReadFile(statePath(p.Dir))
	if err != nil || strings.Contains(strings.ToUpper(string(b)), p.code) {
		t.Error("the code is on the disk", err)
	}
	if info, err := os.Stat(statePath(p.Dir)); err != nil || info.Mode().Perm() != 0o600 {
		t.Error("others can read the state", err)
	}
	if err = p.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "paired already") {
		t.Errorf("a second pairing: got %v", err)
	}
}

func TestPairNeedsAYes(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"no\n", "\n", "y\n"} {
		p := startPairing(t)
		p.db.Add(t, msg{Text: p.code})
		p.until("type yes")
		_, _ = io.WriteString(p.in, answer)
		if err := p.end(); err == nil {
			t.Errorf("%q paired", answer)
		}
		p.unpaired()
	}
	p := startPairing(t)
	p.db.Add(t, msg{Text: p.code})
	p.until("type yes")
	_ = p.in.Close()
	if err := p.end(); err == nil {
		t.Error("no answer paired")
	}
	p.unpaired()
}

// TestPairOnlyTheOwner has the right code from all others.
func TestPairOnlyTheOwner(t *testing.T) {
	t.Parallel()
	p := startPairing(t)
	for range 2 * maxTries { // these do not use up the tries of the owner
		p.db.Add(t, msg{Text: p.code, Handle: 2, Chat: 2})
	}
	p.db.Add(t, msg{Text: p.code, Handle: 3, Set: "service = 'SMS'"})
	p.db.Add(t, msg{Text: p.code, Chat: 3})
	p.db.Add(t, msg{Text: p.code, Mine: true})
	p.db.Add(t, msg{Text: p.code, Set: "destination_caller_id = 'other@example.org'"})
	p.until("the address of the bot")
	if strings.Contains(p.out.String(), "type yes") || strings.Contains(p.out.String(), chatdbtest.Stranger) {
		t.Error(p.out)
	}
	p.db.Add(t, msg{Text: p.code})
	p.until("type yes")
	_, _ = io.WriteString(p.in, "no\n")
	_ = p.end()
	p.unpaired()
}

func TestPairFewTries(t *testing.T) {
	t.Parallel()
	p := startPairing(t)
	for range maxTries {
		p.db.Add(t, msg{Text: "AAAAAAAA"})
	}
	p.db.Add(t, msg{Text: p.code})
	if err := p.end(); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Errorf("got %v", err)
	}
	p.unpaired()
}

func TestPairTakesTenMinutes(t *testing.T) {
	t.Parallel()
	start := time.Now()
	jump := func() time.Time { return start.Add(20 * time.Since(start) * 30) } // 10 minutes in one second
	p := Pairer{Dir: filepath.Join(t.TempDir(), "bot"), DB: chatdbtest.New(t).Reader(), Owner: chatdbtest.Owner, Bot: chatdbtest.Bot,
		Out: &screen{}, Poll: 10 * time.Millisecond, Now: jump}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := p.Run(ctx); err == nil || !strings.Contains(err.Error(), "in time") || ctx.Err() != nil {
		t.Errorf("got %v", err)
	}
}

// TestPairYesIsTooLate has the code in time, and the yes after the 10 minutes.
func TestPairYesIsTooLate(t *testing.T) {
	t.Parallel()
	p := startPairing(t)
	p.db.Add(t, msg{Text: p.code})
	p.until("type yes")
	p.ahead.Store(int64(pairTime))
	_, _ = io.WriteString(p.in, "yes\n")
	if err := p.end(); err == nil || err.Error() != "not paired" {
		t.Errorf("got %v", err)
	}
	p.unpaired()
}

func TestPairWithAReplacedDatabase(t *testing.T) {
	t.Parallel()
	p := startPairing(t)
	other := chatdbtest.New(t)
	other.Add(t, msg{Text: p.code})
	if err := os.Rename(other.Path, p.db.Path); err != nil {
		t.Fatal(err)
	}
	if err := p.end(); !errors.Is(err, chatdb.ErrReplaced) {
		t.Errorf("got %v", err)
	}
	p.unpaired()
}

func TestPairNeedsTwoAddresses(t *testing.T) {
	t.Parallel()
	for _, c := range [][2]string{{"", chatdbtest.Bot}, {"owner", chatdbtest.Bot}, {chatdbtest.Owner, "Owner@Example.org"}, {"5550100", chatdbtest.Bot}} {
		p := Pairer{Dir: filepath.Join(t.TempDir(), "bot"), Owner: c[0], Bot: c[1]}
		want := "an address is"
		if strings.EqualFold(c[0], c[1]) {
			want = "account of its own"
		}
		if err := p.Run(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v", c, err)
		}
	}
}
