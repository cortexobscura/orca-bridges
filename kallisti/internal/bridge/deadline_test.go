package bridge

import (
	"strings"
	"testing"
	"time"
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
