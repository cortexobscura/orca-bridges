package bridge

import (
	"os"
	"strings"
	"testing"
)

func TestQuestionAndAnswer(t *testing.T) {
	in(t, func(t *testing.T, w *world) {
		w.ready()
		w.server.write(alice, `one "@/etc/passwd"`)
		w.untilGot("alice: answer 1")
		w.server.write(bob, "two")
		w.untilGot("alice: answer 1", "bob: answer 2")
		if w.orca.made != 1 {
			t.Errorf("%d terminals", w.orca.made)
		}
		if b := w.orca.bodies[0]; !strings.Contains(b, `"source":"xmpp, one to one chat","role":"owner","account":"alice\u0040chat.test"`) || !strings.Contains(b, `"text":"one \"\u0040/etc/passwd\""}`) {
			t.Errorf("the body is %s", b)
		}
		// another answer to the same question is not sent
		w.orca.answer("msg_1", "again")
		w.server.write(alice, "three")
		w.untilGot("alice: answer 1", "bob: answer 2", "alice: answer 3")
		w.untilLog("another reply to an answered question")
		if err := w.stop(); err != nil {
			t.Error(err)
		}
		state, err := os.ReadFile(w.cfg.StateFile)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"passwd", "answer 1", password} {
			if strings.Contains(w.log.String(), secret) || strings.Contains(string(state), secret) {
				t.Errorf("%q is in the log or in the state", secret)
			}
		}
		// the bot never says that it has keys, and never asks for copies of its chats.
		wire := w.server.wire.String()
		for _, never := range []string{"omemo", "axolotl", "carbons", "pubsub", password} {
			if strings.Contains(wire, never) {
				t.Errorf("the bot sends %q", never)
			}
		}
		if !strings.Contains(wire, "to=\"alice@chat.test\"") || strings.Contains(wire, "/phone") {
			t.Error("an answer goes to one device")
		}
	})
}
