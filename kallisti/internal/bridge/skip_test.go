package bridge

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSkipTo(t *testing.T) {
	errThen := errors.New("then")
	c := Config{Server: "https://chat.example.org", Channel: channel, StateFile: filepath.Join(t.TempDir(), "state.json")}
	if err := SkipTo(c, 50, func() error { return errThen }); !errors.Is(err, errThen) {
		t.Errorf("got %v", err)
	}
	if _, err := os.Lstat(c.StateFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("made a state file: %v", err)
	}
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	s.Started, s.Floor = true, 20
	if err = s.save(); err != nil {
		t.Fatal(err)
	}
	if err = SkipTo(c, 50, func() error { t.Error("called beside a bridge"); return nil }); err == nil {
		t.Error("no error beside a bridge")
	}
	s.close()
	for _, x := range []struct{ to, want int64 }{{50, 50}, {30, 50}} {
		err = SkipTo(c, x.to, func() error {
			if _, running, err := Running(c.StateFile); err != nil || !running {
				t.Errorf("a bridge could start: %v", err)
			}
			return nil
		})
		if got, loaded := loadState(c); err != nil || loaded != nil || got.Floor != x.want {
			t.Errorf("to %d: floor %d, %v, %v", x.to, got.Floor, err, loaded)
		}
	}
}

// With a state file of an earlier run, the bridge reads the last minutes back.
// The messages of kali setup are in them.
func TestSetupMessagesNeverReachTheBot(t *testing.T) {
	t.Parallel()
	w := natural(t, "answer")
	stop := w.begin(w.bridge(false))
	w.eventually("the first start", func() bool { return w.server.open() == 1 && w.idle() })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	w.server.say(message(11, owner, "before the new setup"))
	w.server.say(message(12, owner, "kali-ABCD-EF23"))
	if err := SkipTo(w.cfg, 12, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	// A code after that point, such as one of a setup that failed.
	w.server.say(message(13, owner, " KALI-abcd-ef27\n"))
	w.begin(w.bridge(false))
	w.eventually("the second start", func() bool { return w.server.open() == 1 })
	m := message(20, owner, "kali, are you there?")
	m["at"] = time.Now().UnixMilli()
	w.server.say(m)
	w.server.event("message", m)
	w.expect("answer 1")
	if n := len(w.questions()); n != 1 {
		t.Errorf("%d questions", n)
	}
	for _, r := range w.asked(1).Recent {
		if SetupCode.MatchString(r.Text) || r.Text == " KALI-abcd-ef27\n" {
			t.Errorf("the bot got %q", r.Text)
		}
	}
	for text, code := range map[string]bool{"kali-ABCD-EF23": true, "kali-ABCD-EF2": false, "kali-ABCD-EF23 now": false, "kali, status": false} {
		if SetupCode.MatchString(text) != code {
			t.Errorf("%q", text)
		}
	}
}
