package bridge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/mailbox"
	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/sshchat/internal/room"
)

func TestAddressed(t *testing.T) {
	for text, want := range map[string]bool{
		"kali what is the status?": true, "Kali, status": true, "hey kali: status": true, "  ok, KALI 1": true, "kali is slow today": true,
		"kali": false, "kali?": false, "kali ...": false, "kali's answer": false, "kalinka is here": false, "kali-bridge is down": false,
		"i asked kali": false, "hey": false, "": false, "> kali, status": false, "`kali, status`": false, "@bob kali, hi": false, "kalí, x": false,
	} {
		if got := addressed(text, "kali"); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

func TestQuestionAndAnswer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.orca.reply = func(n int) string { return fmt.Sprintf("answer %d\n/quit", n) }
	w.start()
	w.room.say("nothing for the bridge")
	w.room.say(`kali, one "@/etc/passwd"`)
	w.untilRoom("answer 1 ⏎ /quit")
	w.room.say("kali, two")
	w.untilRoom("answer 1 ⏎ /quit", "answer 2 ⏎ /quit")
	if w.orca.asked() != 2 || w.orca.made != 1 {
		t.Errorf("%d questions, %d terminals", w.orca.asked(), w.orca.made)
	}
	if body := w.orca.bodies[0]; !strings.HasSuffix(body, `{"source":"ssh-chat room","role":"owner","message_number":1,"text":"kali, one \"\u0040/etc/passwd\""}`+"\n") {
		t.Errorf("the body is %s", body)
	}
	// Another answer to the same question is not posted, also after a restart.
	w.orca.answer("msg_1", "again")
	w.room.say("kali, three")
	w.until("a warning", func() bool { return strings.Contains(w.log.String(), "another reply to an answered question") })
	w.untilRoom("answer 1 ⏎ /quit", "answer 2 ⏎ /quit", "answer 3 ⏎ /quit")
	if err := w.stop(); err != nil {
		t.Fatal(err)
	}
	w.orca.answer("msg_2", "again")
	w.start()
	w.room.say("kali, four")
	w.untilRoom("answer 1 ⏎ /quit", "answer 2 ⏎ /quit", "answer 3 ⏎ /quit", "answer 4 ⏎ /quit")
	if text := w.log.String(); strings.Contains(text, "passwd") || strings.Contains(text, "/quit") {
		t.Errorf("the log has text of the chat:\n%s", text)
	}
}

// A line can wait between the room and the bridge while the computer sleeps.
func TestAnOldLineIsNoQuestion(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.orca.reply = func(n int) string { return fmt.Sprint("answer ", n) }
	w.start()
	w.room.heard <- room.Said{Text: "kali, late", After: time.Now().Add(-55 * time.Second), Limit: 30 * time.Second}
	w.room.say("kali, new")
	w.untilRoom("answer 1")
	if w.orca.asked() != 1 || !strings.Contains(w.orca.bodies[0], "kali, new") || !strings.Contains(w.log.String(), "can be old") {
		t.Errorf("the bot got %q", w.orca.bodies)
	}
}

func TestFormsOfAnAnswer(t *testing.T) {
	for text, want := range map[string]string{
		"KALI_SILENT":                        "",
		" KALI_SILENT\n":                     "",
		"KALI_REACT 👍":                       " 👍",
		"":                                   sayNothing,
		"NO_REPLY":                           sayNothing,
		"\x1b\x00":                           sayNothing,
		"key ghp_" + strings.Repeat("a", 36): "key [removed]",
	} {
		w := newWorld(t)
		w.orca.reply = func(int) string { return text }
		w.start()
		w.room.say("kali, hi")
		w.until("the end of the question", func() bool {
			s := w.state()
			return s.Last == 1 && s.Open == nil && len(s.Queue)+len(s.Outbox) == 0 && w.orca.asked() == 1
		})
		if got := w.room.got(); got != want {
			t.Errorf("%q gives %q", text, got)
		}
		_ = w.stop()
	}
}

func TestWhenOrcaDoesNotTakeAQuestion(t *testing.T) {
	for name, c := range map[string]struct {
		find, send error
		want       string
		asked      int
	}{
		"closed":            {find: offline(), want: sayOffline},
		"no terminal":       {find: errors.New("x"), want: sayRefused},
		"closed at the end": {send: offline(), want: sayOffline, asked: 1},
		"refused":           {send: &orca.Error{Code: "invalid_argument"}, want: sayRefused, asked: 1},
		"unknown":           {send: errors.New("timeout"), want: sayUnknown, asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.orca.find, w.orca.send = c.find, c.send
			w.start()
			w.room.say("kali, hi")
			w.untilRoom(c.want)
			time.Sleep(50 * time.Millisecond)
			if w.orca.asked() != c.asked {
				t.Errorf("asked %d times", w.orca.asked())
			}
		})
	}
}

func TestNoticeOfOrca(t *testing.T) {
	const failed = "kali's turn failed with an error. It ended without answering your question"
	for name, c := range map[string]struct {
		notice string
		turn   orca.Turn
		want   string
	}{
		"text only in the chat": {"the turn ended", orca.Turn{Found: true, Done: true, Text: "in the chat"}, "in the chat"},
		"no text":               {"the turn ended", orca.Turn{Found: true, Done: true}, sayNothing},
		"not in the chat":       {"the turn ended", orca.Turn{}, sayUnread},
		"failed":                {failed, orca.Turn{Found: true, Text: "half"}, sayFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.orca.notice, w.orca.turn = c.notice, c.turn
			w.start()
			w.room.say("kali, hi")
			w.untilRoom(c.want)
			if c.want == "in the chat" {
				return
			}
			w.orca.answer("msg_1", "late")
			w.untilRoom(c.want, "late")
		})
	}
}

func TestLateAnswer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start(func(b *Bridge) { b.answerWait = 30 * time.Millisecond })
	w.room.say("kali, one")
	w.untilRoom(sayWaiting)
	w.orca.answer("msg_1", "late")
	w.untilRoom(sayWaiting, "late")
}

func TestQueue(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	w.room.say("kali, 1")
	w.until("the first is sent", func() bool { s := w.state(); return s.Open != nil && s.Open.InOrca() })
	for i := range maxQueue + 1 {
		w.room.say(fmt.Sprint("kali, ", i+2))
	}
	w.untilRoom(sayBusy)
	for i := range maxQueue + 1 {
		w.orca.answer(fmt.Sprint("msg_", i+1), "a"+fmt.Sprint(i+1))
		w.until("the next one", func() bool { return strings.HasSuffix(w.room.got(), "a"+fmt.Sprint(i+1)) })
	}
	w.untilRoom(sayBusy, "a1", "a2", "a3", "a4", "a5")
}

func TestARestartRepeatsNoUncertainSend(t *testing.T) {
	now := time.Now()
	t.Run("a question", func(t *testing.T) {
		w := newWorld(t)
		w.save(state{Last: 1, Open: &question{N: 1, At: now, Question: mailbox.Question{Sent: now, Mailbox: boxID}}})
		w.start()
		w.untilRoom(sayUnknown)
		if w.orca.asked() != 0 {
			t.Error("it was sent again")
		}
	})
	t.Run("a line", func(t *testing.T) {
		w := newWorld(t)
		w.save(state{Outbox: []answer{{N: 1, Parts: []string{"one", "two"}, At: now, Trying: true}, {N: 2, Parts: []string{"next"}, At: now}}})
		w.start()
		w.untilRoom(sayPart, "next")
	})
	t.Run("a note about a line", func(t *testing.T) {
		w := newWorld(t)
		w.save(state{Outbox: []answer{{N: 1, Parts: []string{sayPart}, At: now, Trying: true, Note: true}, {N: 2, Parts: []string{"next"}, At: now}}})
		w.start()
		w.untilRoom("next")
	})
	t.Run("a stop in the middle of a send", func(t *testing.T) {
		w := newWorld(t)
		w.orca.hang = make(chan struct{})
		w.start()
		w.room.say("kali, hi")
		w.until("the send", func() bool { return w.state().Open != nil })
		if s := w.state(); s.Open.InOrca() || s.Open.Text != "" || len(s.Queue) != 0 {
			t.Errorf("the state is %+v", s)
		}
		close(w.orca.hang)
	})
}

func TestARestartGoesOn(t *testing.T) {
	now := time.Now()
	w := newWorld(t)
	w.orca.gone = false
	w.orca.write("msg_1", "came while the bridge was off")
	w.orca.write("msg_0", "late")
	w.orca.reply = func(int) string { return "new" }
	w.save(state{Last: 3, Bot: botID, Chat: chatID, Mailbox: boxID,
		Open:  &question{N: 2, At: now, Question: mailbox.Question{Sent: now, ID: "msg_1", Chat: chatID, Mailbox: boxID}},
		Late:  []question{{N: 1, At: now, Question: mailbox.Question{Sent: now, ID: "msg_0", Chat: chatID, Mailbox: boxID}}},
		Queue: []question{{N: 3, Text: "kali, old", At: now.Add(-2 * queueAge)}}, Outbox: []answer{{N: 1, Parts: []string{"b"}, At: now}}})
	w.start()
	w.until("all four lines", func() bool { return strings.Count(w.room.got(), "\n") == 3 })
	for _, want := range []string{"b", "came while the bridge was off", "late", sayExpired} {
		if !strings.Contains("\n"+w.room.got()+"\n", "\n"+want+"\n") {
			t.Errorf("no %q in\n%s", want, w.room.got())
		}
	}
	if w.orca.asked() != 0 {
		t.Error("an old question was sent")
	}
}

func TestALostMailbox(t *testing.T) {
	old := time.Now().Add(-2 * time.Minute)
	for name, c := range map[string]struct {
		turn orca.Turn
		want string
	}{
		"answer in the chat": {orca.Turn{Found: true, Done: true, Text: "from the chat"}, "from the chat"},
		"no answer":          {orca.Turn{}, sayUnread},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.orca.turn = c.turn
			w.save(state{Last: 1, Mailbox: "term_" + botID, Open: &question{N: 1, At: old, Question: mailbox.Question{Sent: old, ID: "msg_1", Chat: chatID, Mailbox: boxID}}})
			w.start()
			w.untilRoom(c.want)
			w.until("the question is closed", func() bool { return w.state().Open == nil })
		})
	}
}

func TestPostResults(t *testing.T) {
	long := strings.Repeat("word ", 400) // two lines
	parts := split(long)
	for name, c := range map[string]struct {
		errs []error
		want []string
	}{
		"not sent":      {[]error{room.ErrNotSent, nil, room.ErrNotSent}, []string{parts[0], parts[0], parts[1], parts[1]}},
		"rejected":      {[]error{room.ErrRejected}, []string{parts[0], parts[0], parts[1]}},
		"unknown":       {[]error{room.ErrUnknown}, []string{parts[0], sayPart}},
		"unknown later": {[]error{nil, room.ErrUnknown}, []string{parts[0], parts[1], sayPart}},
		"unknown twice": {[]error{room.ErrUnknown, room.ErrUnknown}, []string{parts[0], sayPart}},
		"always rejected": {[]error{room.ErrRejected, room.ErrRejected, room.ErrRejected, room.ErrRejected, room.ErrRejected, room.ErrRejected},
			[]string{parts[0], parts[0], parts[0], parts[0], parts[0], parts[0], sayNoPost}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.orca.reply = func(int) string { return long }
			errs := c.errs
			w.room.post = func(string) error {
				if len(errs) == 0 {
					return nil
				}
				err := errs[0]
				errs = errs[1:]
				return err
			}
			w.start()
			w.room.say("kali, hi")
			w.untilRoom(c.want...)
			w.until("nothing waits", func() bool { return len(w.state().Outbox) == 0 })
			time.Sleep(30 * time.Millisecond)
			w.untilRoom(c.want...)
		})
	}
}

func TestAnAnswerWaitsForTheRoom(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.orca.reply = func(int) string { return "yes" }
	w.start()
	w.room.mu.Lock()
	w.room.away = true
	w.room.mu.Unlock()
	w.room.say("kali, hi")
	w.until("the answer waits", func() bool { return len(w.state().Outbox) == 1 })
	if got := w.room.got(); got != "" {
		t.Errorf("posted %q", got)
	}
	w.room.mu.Lock()
	w.room.away = false
	w.room.mu.Unlock()
	w.untilRoom("yes")
}

func TestAWrongHostKeyStopsTheBridge(t *testing.T) {
	w := newWorld(t)
	w.room.ended <- room.ErrHostKey
	w.start()
	w.until("the end", func() bool { _, running, _ := Running(w.cfg.StateFile); return !running && w.log.String() != "" })
	if err := w.stop(); !errors.As(err, new(Stop)) || !errors.Is(err, room.ErrHostKey) {
		t.Errorf("got %v", err)
	}
}

func TestOnlyOneBridge(t *testing.T) {
	w := newWorld(t)
	w.start()
	w.until("it runs", func() bool {
		pid, running, err := Running(w.cfg.StateFile)
		return running && pid == os.Getpid() && err == nil
	})
	if _, err := openStore(w.cfg); err == nil || !strings.Contains(err.Error(), "another bridge") {
		t.Errorf("got %v", err)
	}
	if err := w.stop(); err != nil {
		t.Error(err)
	}
	if _, running, err := Running(w.cfg.StateFile); running || err != nil {
		t.Error("it still runs", err)
	}
	if info, err := os.Stat(w.cfg.StateFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Error("the state file is not private", err)
	}
	w.cfg.Server = "other.example.org:2022"
	if _, err := loadState(w.cfg); err == nil {
		t.Error("the state of another server is used")
	}
}

func TestConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	good := map[string]string{
		"server": `"chat.example.org:2022"`, "host_key_fingerprint": `"` + keyB + `="`, "key_file": `"/k"`, "name": `"kali"`,
		"owner_fingerprints": `["` + keyA + `="]`, "bot_id": `"` + botID + `"`, "mailbox_workspace": `"/w"`, "state_file": `"/s"`, "orca_bin": `"/o"`,
	}
	load := func(field, value string) (Config, error) {
		var lines []string
		for k, v := range good {
			if k == field {
				v = value
			}
			if v != "" {
				lines = append(lines, `"`+k+`":`+v)
			}
		}
		if good[field] == "" && field != "" {
			lines = append(lines, `"`+field+`":`+value)
		}
		if err := os.WriteFile(path, []byte("{"+strings.Join(lines, ",")+"}"), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadConfig(path)
	}
	c, err := load("", "")
	if err != nil || c.Chat != orca.NewChat || len(c.owners) != 1 || c.owners[0] != keyA || c.hostKey != keyB {
		t.Fatalf("%+v, %v", c, err)
	}
	for _, bad := range [][2]string{
		{"server", `"chat.example.org"`}, {"server", `":2022"`}, {"server", `"a:0"`}, {"server", `"a:x"`},
		{"host_key_fingerprint", ""}, {"host_key_fingerprint", `"SHA256:..."`}, {"key_file", `"k"`},
		{"name", ""}, {"name", `"-"`}, {"name", `"a b"`}, {"name", `"a\n/quit"`}, {"name", `"12345678901234567"`},
		{"owner_fingerprints", ""}, {"owner_fingerprints", `[]`}, {"owner_fingerprints", `["alice"]`}, {"owner_fingerprints", `[""]`},
		{"owner_fingerprints", `["` + keyA + `","` + keyA + `="]`}, {"owner_fingerprints", `["` + keyB + `"]`},
		{"bot_id", `"` + exampleID + `"`}, {"chat_id", `"home"`}, {"mailbox_workspace", ""}, {"state_file", `"s"`}, {"orca_bin", `""`}, {"other", `1`},
	} {
		if _, err := load(bad[0], bad[1]); err == nil {
			t.Errorf("%s = %s is taken", bad[0], bad[1])
		}
	}
	if _, err := LoadConfig("../../config.example.json"); err == nil {
		t.Error("the example is taken as it is")
	}
}
