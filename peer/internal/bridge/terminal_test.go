package bridge

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
)

const inTerminal = "ORCA_PEER_TEST_IN_TERMINAL"

// TestInTerminal is the program of TestPasteInTerminal: b pairs over the real terminal, and
// a with the false one. It says before what somebody in the middle could know.
func TestInTerminal(t *testing.T) {
	if os.Getenv(inTerminal) == "" {
		t.Skip("only for TestPasteInTerminal")
	}
	w := newWorld(t)
	w.a.setup()
	w.b.setup()
	real, err := OpenTerminal()
	if err != nil {
		t.Fatal(err)
	}
	var a sync.WaitGroup
	a.Go(func() { _ = w.a.pair(How{}) })
	link, err := w.a.to.wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	shown := code(engine.Keys{Self: w.a.bot.Key, Peer: w.b.bot.Key, People: [2]string{w.a.person.Key, w.b.person.Key}}, fewRounds)
	fmt.Printf("LINK=%s CODE=%s.\n", link, strings.ReplaceAll(shown, " ", "-"))
	err = w.b.f.Pair(t.Context(), real, How{Join: true})
	fmt.Printf("RESULT=%v %v.\n", err, w.b.pairing().complete())
	a.Wait()
}

// TestPasteInTerminal: with a real terminal, lines that were pasted with the link do not
// answer the question about the code. The false terminal cannot show each such fault.
func TestPasteInTerminal(t *testing.T) {
	t.Parallel()
	words := []string{"-q", "/dev/null", os.Args[0], "-test.run=^TestInTerminal$"}
	if runtime.GOOS == "linux" {
		words = []string{"-qec", "'" + os.Args[0] + "' -test.run='^TestInTerminal$'", "/dev/null"}
	}
	cmd := exec.CommandContext(t.Context(), "script", words...) // #nosec G204 -- this test itself
	cmd.Env = append(os.Environ(), inTerminal+"=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	defer func() { _ = cmd.Process.Kill(); <-ended }()
	find := func(form string) string {
		t.Helper()
		for begin := time.Now(); time.Since(begin) < 30*time.Second; time.Sleep(50 * time.Millisecond) {
			if found := regexp.MustCompile(form).FindStringSubmatch(out.String()); found != nil {
				return found[len(found)-1]
			}
		}
		t.Fatalf("no %q in %s", form, bytes.ReplaceAll([]byte(out.String()), []byte("\r"), nil))
		return ""
	}
	link, groups := find(`LINK=(\S+)`), strings.Split(find(`CODE=([\d-]{35})\.`), "-")
	find("paste the invite link")
	if _, err := io.WriteString(in, link+"\n\nyes\nyes\n"+strings.Repeat(groups[5]+"\n", 4)+"999"); err != nil {
		t.Fatal(err)
	}
	number := find(groupForm.String())
	find("write no: ")
	time.Sleep(time.Second)
	if strings.Contains(out.String(), "RESULT") {
		t.Fatalf("the paste answered the question: %s", find(`RESULT=([^\n]*)`))
	}
	// The 999 has no line end, and is not a part of the answer.
	if _, err := io.WriteString(in, groups[number[0]-'1']+"\n"); err != nil {
		t.Fatal(err)
	}
	if got := find(`RESULT=([^\r\n]*)\.`); got != "<nil> true" {
		t.Errorf("got %s", got)
	}
}
