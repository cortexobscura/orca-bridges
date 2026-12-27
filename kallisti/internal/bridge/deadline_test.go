package bridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/orca"
)

// A mail check that hangs must not stop all later answers.
func TestMailIsReadAgainAfterACheckThatHangs(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.steps("all", step{Until: "never"})
	b := w.bridge(false)
	b.orca.AllLimit = 2 * time.Second
	w.begin(b)
	w.server.say(message(11, owner, "@kali hello"))
	w.expect("answer 1")
	if n := len(w.calls("all")); n < 2 {
		t.Errorf("%d checks of all mail", n)
	}
	// Without a limit, the program of the test ends by itself and the answer comes too.
	if !strings.Contains(w.log.String(), "mail check failed") {
		t.Errorf("the log does not name the check that hung:\n%s", w.log)
	}
}

// One chat that hangs has more questions than the others, and comes first.
func TestOneHungChatLeavesTheOtherLostQuestions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "orca")
	chatB := strings.Replace(chatID, "0003", "0009", 1)
	script := `#!/bin/sh
echo "$3" >> '` + dir + `/calls'
case "$3" in *` + chatID + `) exec sleep 60;; esac
printf '{"ok":true,"result":{"state":"done","entries":[`
	for i, id := range []string{"msg_4", "msg_5"} {
		if i > 0 {
			script += ","
		}
		script += `{"kind":"message","role":"user","text":"x\\n[Reply: orca orchestration reply --id ` + id + ` --body x]"},{"kind":"message","role":"assistant","text":"for ` + id + `"}`
	}
	script += "]}}'\n"
	// #nosec G306 -- the stand-in must be executable.
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	b := newWorld(t, "answer").bridge(false)
	b.orca = orca.New(bin)
	b.lostWait = 2 * time.Second
	_, ended, _, err := b.readLost(t.Context(), nil, []question{
		{ID: "msg_1", Chat: chatID}, {ID: "msg_2", Chat: chatID}, {ID: "msg_3", Chat: chatID},
		{ID: "msg_4", Chat: chatB}, {ID: "msg_5", Chat: chatB},
	})
	if err == nil {
		t.Error("the chat that hung is no error")
	}
	if len(ended) != 2 || ended[0].text != "for msg_4" || ended[1].text != "for msg_5" {
		t.Errorf("got %+v", ended)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(calls), "\n"); n != 2 {
		t.Errorf("%d reads of 2 chats", n)
	}
}
