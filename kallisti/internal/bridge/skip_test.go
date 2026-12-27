package bridge

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	w.server.say(message(12, owner, "kali-AB2CD-EF3GH"))
	if err := SkipTo(w.cfg, 12, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	// A code after that point, such as one of a setup that failed.
	w.server.say(message(13, owner, " KALI-ab2cd-ef7gh\n"))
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
		if SetupCode.MatchString(r.Text) || r.Text == " KALI-ab2cd-ef7gh\n" {
			t.Errorf("the bot got %q", r.Text)
		}
	}
	// The owner can find out why nothing came, and the log does not have the code.
	log := w.log.String()
	if !strings.Contains(log, `level=INFO msg="message dropped" message=13 `) || !strings.Contains(log, aCode) {
		t.Errorf("no word about the code in\n%s", log)
	}
	if strings.Contains(strings.ToLower(log), "ab2cd") {
		t.Errorf("the log has the code\n%s", log)
	}
}

// Only the form of a code is dropped, and no words of the owner.
func TestOnlyCodesAreDropped(t *testing.T) {
	c := defaults()
	c.Username, c.Channel, c.Users = "kali", channel, []User{{owner, roleOwner}}
	for text, code := range map[string]bool{
		"kali-AB2CD-EF3GH": true, " kali-ab2cd-ef3gh\n": true, "kali-22222-33333": true,
		"kali-stop-that": false, "kali-ship-this": false, "kali-ABCD-EF23": false, "kali-start-again": false,
		"kali-24hrs-7days": false, "kali-part2-step3": false, "kali-AB2CD-EF3GH now": false, "kali-AB2CD": false, "kali, status": false,
	} {
		_, by, why := gate(c, nil, decoded(t, message(100, owner, text)))
		if (why == aCode) != code || (by == "") != code {
			t.Errorf("%q: got %q, %q", text, by, why)
		}
	}
}

// When the step after the new floor fails, the bridge that stays must not skip
// messages.
func TestSkipToPutsTheFloorBack(t *testing.T) {
	errThen, errDisk := errors.New("then"), errors.New("disk")
	c := Config{Server: "https://chat.example.org", Channel: channel, StateFile: filepath.Join(t.TempDir(), "state.json")}
	s, err := openStore(c)
	if err != nil {
		t.Fatal(err)
	}
	s.Started, s.Floor = true, 20
	if err = s.save(); err != nil {
		t.Fatal(err)
	}
	s.close()
	floor := func() int64 {
		got, err := loadState(c)
		if err != nil {
			t.Fatal(err)
		}
		return got.Floor
	}
	err = SkipTo(c, 50, func() error {
		if got := floor(); got != 50 {
			t.Errorf("floor %d before the step", got)
		}
		return errThen
	})
	if !errors.Is(err, errThen) || floor() != 20 {
		t.Errorf("floor %d, %v", floor(), err)
	}
	// A folder that takes no file keeps the new floor, and the error says it.
	dir := filepath.Dir(c.StateFile)
	err = SkipTo(c, 50, func() error { return errors.Join(errDisk, os.Chmod(dir, 0o500)) }) // #nosec G302 -- a folder.
	if back := os.Chmod(dir, 0o700); back != nil {                                          // #nosec G302 -- a folder.
		t.Fatal(back)
	}
	if os.Geteuid() != 0 && (!errors.Is(err, errDisk) || !strings.Contains(err.Error(), "up to id 50")) {
		t.Errorf("got %v", err)
	}
}
