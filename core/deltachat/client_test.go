package deltachat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary is also the fake rpc server: TestMain runs it when the first
// argument says so, and the second one names what it does wrong.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "fake-core" {
		fakeCore(os.Args[2])
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const goodMessage = `{"id":7,"chatId":10,"fromId":11,"text":"hi","viewType":"Text","isInfo":false,` +
	`"isForwarded":false,"isEdited":false,"downloadState":"Done","timestamp":5,"state":10,"quote":null,"systemMessageType":"Unknown","newField":[1]}`

func fakeCore(mode string) {
	in := bufio.NewReader(os.Stdin)
	next := func() (id uint64, method string, params string) {
		line, err := in.ReadBytes('\n')
		if err != nil {
			if mode == "ignores the end of stdin" {
				signal.Ignore(syscall.SIGTERM)
				time.Sleep(time.Minute)
			}
			os.Exit(0)
		}
		var r struct {
			ID     uint64
			Method string
			Params json.RawMessage
		}
		if err := json.Unmarshal(line, &r); err != nil {
			panic(err)
		}
		return r.ID, r.Method, string(r.Params)
	}
	answer := func(id uint64, result string) {
		fmt.Printf(`{"jsonrpc":"2.0","id":%d,"result":%s}`+"\n", id, result)
	}
	if mode == "follows the contract" {
		followContract(in)
	}
	if mode == "does not read" {
		time.Sleep(time.Minute)
	}
	if mode == "another order" {
		first, _, a := next()
		second, _, b := next()
		answer(second, b)
		answer(first, a)
	}
	if result, ok := strings.CutPrefix(mode, "answers "); ok {
		id, _, _ := next()
		answer(id, result)
	}
	for {
		id, method, params := next()
		switch mode {
		case "never answers":
		case "a line too long":
			if method == "add_account" {
				answer(id, `"`+strings.Repeat("x", MaxLine)+`"`)
			} else {
				answer(id, "[1]")
			}
		case "dies":
			fmt.Fprintln(os.Stderr, "the reason")
			os.Exit(3)
		case "slow":
			time.Sleep(200 * time.Millisecond)
			answer(id, "42")
		case "shows its process":
			mask := syscall.Umask(0)
			env, _ := json.Marshal(append(os.Environ(), fmt.Sprintf("umask=%03o", mask),
				fmt.Sprintf("leader=%v", syscall.Getpgrp() == os.Getpid())))
			quoted, _ := json.Marshal(string(env))
			answer(id, string(quoted))
		case "an rpc error":
			fmt.Printf(`{"jsonrpc":"2.0","id":%d,"error":{"code":-1,"message":"no such message"}}`+"\n", id)
		case "junk":
			fmt.Print("not json\n", `{"id":null,"error":{"code":-32700,"message":"x"}}`, "\n", `{"id":999,"result":1}`, "\n")
			answer(id, "[1]")
		default:
			answer(id, params)
		}
	}
}

// followContract gives the answers in the folder, and keeps the requests there.
func followContract(in *bufio.Reader) {
	dir := os.Getenv("DC_ACCOUNTS_PATH")
	raw, err := os.ReadFile(filepath.Join(dir, "answers"))
	if err != nil {
		panic(err)
	}
	var answers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &answers); err != nil {
		panic(err)
	}
	requests, err := os.Create(filepath.Join(dir, "requests"))
	if err != nil {
		panic(err)
	}
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		var r request
		if err := json.Unmarshal(line, &r); err != nil {
			panic(err)
		}
		if _, err := requests.Write(line); err != nil {
			panic(err)
		}
		if answer, ok := answers[r.Method]; ok {
			fmt.Printf(`{"id":%d,"result":%s}`+"\n", r.ID, answer)
		} else {
			fmt.Printf(`{"id":%d,"error":{"code":-32601,"message":"not in the contract"}}`+"\n", r.ID)
		}
	}
}

func startFake(t *testing.T, mode string) *Client {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := start(exec.Command(os.Args[0], "fake-core", mode), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Kill)
	return c
}

func TestAnswersInAnotherOrder(t *testing.T) {
	c := startFake(t, "another order")
	type result struct {
		want, got string
		err       error
	}
	results := make(chan result)
	for _, text := range []string{"a", "b"} {
		go func() {
			raw, err := c.call(t.Context(), c.callDeadline, "echo", text)
			results <- result{`["` + text + `"]`, string(raw), err}
		}()
	}
	for range 2 {
		if r := <-results; r.err != nil || r.got != r.want {
			t.Errorf("got %s, %v; want %s", r.got, r.err, r.want)
		}
	}
}

func TestDeadline(t *testing.T) {
	for _, mode := range []string{"never answers", "does not read"} {
		c := startFake(t, mode)
		c.callDeadline = 100 * time.Millisecond
		// The second call must not wait behind the first one. The text is larger
		// than the buffer of a pipe.
		for range 2 {
			begin := time.Now()
			err := c.SetConfig(t.Context(), 1, "displayname", strings.Repeat("x", 1<<20))
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: got %v", mode, err)
			}
			if d := time.Since(begin); d > 5*time.Second {
				t.Errorf("%s: the call took %s", mode, d)
			}
		}
	}
}

func TestEventsHaveNoDeadline(t *testing.T) {
	c := startFake(t, "never answers")
	c.callDeadline = time.Millisecond
	begin := time.Now() // before the context, whose time starts when it is made
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.Events(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
	if time.Since(begin) < 200*time.Millisecond {
		t.Error("the event call ended before its context")
	}
}

// TestLineTooLong: its call ends at once with ErrAnswer, and the next one works.
func TestLineTooLong(t *testing.T) {
	c := startFake(t, "a line too long")
	begin := time.Now()
	if _, err := c.AddAccount(t.Context()); !errors.Is(err, ErrAnswer) || time.Since(begin) > callDeadline/2 {
		t.Errorf("got %v after %s", err, time.Since(begin))
	}
	ids, err := c.AccountIDs(t.Context())
	if err != nil || !slices.Equal(ids, []uint32{1}) {
		t.Errorf("the next call: %v, %v", ids, err)
	}
}

func TestReadLineLimit(t *testing.T) {
	r := bufio.NewReaderSize(strings.NewReader("12345678901234567890\n1234567890123456789012\nok\n"), 16)
	for _, want := range []string{"12345678901234567890\n", "1234567890123456789012\n", "ok\n"} {
		if line, long, err := readLine(r, 21); err != nil || string(line) != want || long != (len(want) > 21) {
			t.Errorf("got %q, %v, %v; want %q", line, long, err, want)
		}
	}
	if _, _, err := readLine(r, 21); err != io.EOF {
		t.Errorf("got %v at the end", err)
	}
	r = bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", 5000)+"\n"), 16)
	if line, long, err := readLine(r, 1000); err != nil || !long || len(line) != lineHead {
		t.Errorf("%d bytes are kept, %v, %v", len(line), long, err)
	}
}

// TestLineID: only the id of the answer itself counts, and not one in a text.
func TestLineID(t *testing.T) {
	for head, want := range map[string]uint64{
		`{"jsonrpc":"2.0","id":37,"result":{"text":"aaa`:            37,
		`{"jsonrpc":"2.0","result":"{\"jsonrpc\":\"2.0\",\"id\":5,`: 0,
		`{"jsonrpc":"2.0","id":null,"error":`:                       0,
		`x{"jsonrpc":"2.0","id":37,`:                                0,
		`{"jsonrpc":"2.0","id":37`:                                  0,
	} {
		if id := lineID([]byte(head)); (id == nil) != (want == 0) || id != nil && *id != want {
			t.Errorf("%s: %v", head, id)
		}
	}
}

func TestChildDies(t *testing.T) {
	c := startFake(t, "dies")
	waiting := make(chan error)
	go func() {
		_, err := c.Events(t.Context(), 1)
		waiting <- err
	}()
	_, sendErr := c.Send(t.Context(), 1, 10, "x", 0)
	_, laterErr := c.AccountIDs(t.Context())
	for _, err := range []error{<-waiting, sendErr, laterErr} {
		if err == nil || !strings.Contains(err.Error(), "exit status 3: the reason") {
			t.Errorf("got %v", err)
		}
	}
	c.Stop()
}

func TestMissingFieldIsAnError(t *testing.T) {
	ctx := t.Context()
	m, err := startFake(t, "answers "+goodMessage).Message(ctx, 1, 7)
	if err != nil || m.Text != "hi" || m.FromID != 11 || m.Quote != nil {
		t.Fatalf("got %+v, %v", m, err)
	}
	m, err = startFake(t, "answers "+strings.Replace(goodMessage, `"quote":null`,
		`"quote":{"kind":"WithMessage","text":"q"}`, 1)).Message(ctx, 1, 7)
	if err != nil || m.Quote == nil || m.Quote.Text != "q" {
		t.Fatalf("got %+v, %v", m, err)
	}
	wrong := map[string]string{
		`the field "text"`:    strings.Replace(goodMessage, `"quote":null`, `"quote":{"kind":"New"}`, 1),
		`the field "isInfo"`:  strings.Replace(goodMessage, `"isInfo":false`, `"isInfo":null`, 1),
		"cannot unmarshal":    strings.Replace(goodMessage, `"state":10`, `"state":"new"`, 1),
		"null and not a valu": "null",
	}
	for _, name := range []string{"chatId", "fromId", "viewType", "isForwarded", "isEdited", "downloadState", "timestamp", "state"} {
		wrong[`the field "`+name+`"`] = strings.Replace(goodMessage, `"`+name+`"`, `"other"`, 1)
	}
	for want, message := range wrong {
		if _, err := startFake(t, "answers "+message).Message(ctx, 1, 7); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	if _, err := startFake(t, "answers null").AddAccount(ctx); err == nil {
		t.Error("null was read as the account 0")
	}
}

func TestEvents(t *testing.T) {
	const batch = `[{"contextId":1,"event":{"kind":"Info","msg":"x"}},` +
		`{"contextId":2,"event":{"kind":"IncomingMsg","chatId":1,"msgId":1}},` +
		`{"contextId":1,"event":{"kind":"IncomingMsg","chatId":10,"msgId":12}},` +
		`{"contextId":1,"event":{"kind":"IncomingReaction","chatId":10,"contactId":11,"msgId":12,"reaction":"x"}},` +
		`{"contextId":1,"event":{"kind":"ReactionsChanged","chatId":10,"contactId":11,"msgId":12}},` +
		`{"contextId":1,"event":{"kind":"ImapInboxIdle"}}]`
	events, err := startFake(t, "answers "+batch).Events(t.Context(), 1)
	want := []Event{{Kind: IncomingMsg, ChatID: 10, MsgID: 12}, {IncomingReaction, 10, 12, 11, "x"}, {ReactionsChanged, 10, 12, 11, ""}, {Kind: ImapInboxIdle}}
	if err != nil || !slices.Equal(events, want) {
		t.Errorf("got %+v, %v", events, err)
	}
	if _, err := startFake(t, "answers "+strings.Replace(batch, `"contactId":11,`, "", 1)).Events(t.Context(), 1); err == nil {
		t.Error("an event with no contactId was read")
	}
}

func TestOtherLines(t *testing.T) {
	if ids, err := startFake(t, "junk").AccountIDs(t.Context()); err != nil || !slices.Equal(ids, []uint32{1}) {
		t.Errorf("got %v, %v", ids, err)
	}
	_, err := startFake(t, "an rpc error").Message(t.Context(), 1, 7)
	if e, ok := errors.AsType[*RPCError](err); !ok || e.Code != -1 {
		t.Errorf("got %v", err)
	}
}

func TestStopWaitsForSend(t *testing.T) {
	c := startFake(t, "slow")
	ctx, cancel := context.WithCancel(t.Context())
	sent := make(chan error)
	go func() {
		id, err := c.Send(ctx, 1, 10, "x", 0)
		if id != 42 && err == nil {
			err = fmt.Errorf("got the id %d", id)
		}
		sent <- err
	}()
	time.Sleep(100 * time.Millisecond) // the send is open now
	cancel()
	go c.Stop()
	if err := <-sent; err != nil {
		t.Errorf("the open send: %v", err)
	}
	<-c.Done()
	if _, err := c.Send(t.Context(), 1, 10, "x", 0); err == nil {
		t.Error("a send after the stop was accepted")
	}
}

func TestStopKillsAChildThatStays(t *testing.T) {
	c := startFake(t, "ignores the end of stdin")
	c.stopDeadline = 100 * time.Millisecond
	c.Stop()
	if _, err := c.AccountIDs(t.Context()); err == nil || !strings.Contains(err.Error(), "killed") {
		t.Errorf("got %v", err)
	}
}

func TestChildProcess(t *testing.T) {
	t.Setenv("ORCA_TOKEN", "secret")
	c := startFake(t, "shows its process")
	text, err := c.InviteLink(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatal(err)
	}
	want := []string{"RUST_LOG=warn", "umask=077", "leader=true"}
	if len(got) != 4 || !strings.HasPrefix(got[0], "DC_ACCOUNTS_PATH=/") || !slices.Equal(got[1:], want) {
		t.Errorf("got %q", got)
	}
}

func TestStartRefusesAFolder(t *testing.T) {
	open := t.TempDir()
	if err := os.Chmod(open, 0o755); err != nil { // #nosec G302 -- the test needs it
		t.Fatal(err)
	}
	for _, dir := range []string{open, open + "/missing"} {
		if _, err := start(exec.Command(os.Args[0], "fake-core", ""), dir); err == nil {
			t.Errorf("%s was accepted", dir)
		}
	}
}

func TestParseFingerprints(t *testing.T) {
	const a, b = "AAAA 1111 2222 3333 4444\n5555 6666 7777 8888 9999", "BBBB 1111 2222 3333 4444\n5555 6666 7777 8888 9999"
	got, err := parseFingerprints("Messages are end-to-end encrypted.\nFingerprints:\n\n" +
		"AAAA BBBB CCCC:\n" + a + "\n\nMe:\n" + b + "\n\nRelays:\nx@example.org")
	want := [2]string{"AAAA111122223333444455556666777788889999", "BBBB111122223333444455556666777788889999"}
	if err != nil || got != want {
		t.Errorf("got %q, %v", got, err)
	}
	for _, text := range []string{"", "Me:\n" + a, "Me:\n" + a + "\n\nx:\n" + a, "Me:\n" + a + "\n\nx:\nBBBB 1111"} {
		if _, err := parseFingerprints(text); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
}

func TestHide(t *testing.T) {
	const link = "https://i.example.org/#ABCDEF0123456789&i=INVITENUMBER&s=AUTHTOKEN&n=x"
	cause := &RPCError{Code: -1, Message: "bad " + link + " or AUTHTOKEN in the text"}
	err := Hide(fmt.Errorf("call: %w", cause), link, "CODE2345")
	if got := err.Error(); got != "call: core error -1: bad [hidden] or [hidden] in the text" {
		t.Errorf("got %s", got)
	}
	if _, ok := errors.AsType[*RPCError](err); !ok {
		t.Error("the kind of the error is lost")
	}
	if Hide(nil, link) != nil {
		t.Error("no error became one")
	}
}
