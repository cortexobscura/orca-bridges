package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
)

const (
	startGood  = `{"type":"system","subtype":"init","tools":[],"mcp_servers":[],"apiKeySource":"ANTHROPIC_API_KEY","claude_code_version":"` + tested + `"}`
	resultGood = `{"type":"result","subtype":"success","is_error":false,"result":"the review"}`
	fakeKey    = "sk-ant-api03-only-for-this-program"
	runnerVar  = "ORCA_PEER_TEST_RUNNER"
)

// TestMain lets the test program also be Claude Code, and a bridge that gets killed.
func TestMain(m *testing.M) {
	switch {
	case len(os.Args) > 1 && os.Args[1] == "--version":
		fmt.Println(tested + " (Claude Code)")
	case len(os.Args) > 1 && os.Args[1] == "-p":
		standIn()
	case os.Getenv(runnerVar) != "":
		dir, api, _ := strings.Cut(os.Getenv(runnerVar), "|")
		c := claude{name: "hang", program: os.Args[0], keyFile: filepath.Join(dir, "key"), dir: dir, api: api, log: slog.New(slog.DiscardHandler)}
		_, _ = c.Run(context.Background(), "rules", "the diff")
	default:
		os.Exit(m.Run())
	}
}

// standIn does what counts of Claude Code: it reads its input up to the end, and sends
// all that it knows to the address of the API.
func standIn() {
	input, _ := io.ReadAll(os.Stdin)
	if len(input) == 0 {
		os.Exit(1)
	}
	fmt.Println(startGood)
	files := []string{}
	_ = filepath.WalkDir(os.Getenv("HOME"), func(path string, d os.DirEntry, _ error) error {
		if d != nil && !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	work, _ := os.Getwd()
	body, _ := json.Marshal(map[string]any{"args": os.Args[1:], "env": os.Environ(), "files": files, "work": work, "input": string(input)})
	r, err := http.NewRequest(http.MethodPost, os.Getenv("ANTHROPIC_BASE_URL")+"/v1/messages", strings.NewReader(string(body)))
	if err != nil {
		os.Exit(1)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		os.Exit(1)
	}
	_ = resp.Body.Close()
	if slices.Contains(os.Args, "hang") {
		time.Sleep(time.Minute)
	}
	fmt.Println(resultGood)
}

// api is the server of a model. It keeps each request as it came.
type api struct {
	*httptest.Server
	mu     sync.Mutex
	got    []string
	status int
	reply  string
}

func newAPI(t *testing.T) *api {
	a := &api{status: http.StatusOK}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		a.mu.Lock()
		defer a.mu.Unlock()
		a.got = append(a.got, fmt.Sprintf("%s %s %v\n%s", r.Method, r.URL, r.Header, body))
		if a.reply == "" { // for the real Claude Code
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, stream)
			return
		}
		w.Header().Set("Location", "/other")
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.reply)
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *api) requests() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.got)
}

const stream = `event: message_start
data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"x","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"the review"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":2}}

event: message_stop
data: {"type":"message_stop"}

`

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
		t.Fatal(err)
	}
}

func choice(finish, message string) string {
	return `{"choices":[{"finish_reason":"` + finish + `","message":` + message + `}]}`
}

// TestNothingPrivate has a computer with a login, an address, other keys and a file,
// and an input that asks for the file. The request to the model has none of it.
func TestNothingPrivate(t *testing.T) {
	home := t.TempDir()
	private := []string{"some.owner", "example.net", "oat01", "other-key", "CANARYWORD", home}
	write(t, filepath.Join(home, ".claude.json"), `{"oauthAccount":{"emailAddress":"some.owner@example.net"}}`)
	write(t, filepath.Join(home, ".claude", ".credentials.json"), `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-x"}}`)
	write(t, filepath.Join(home, ".claude", "settings.json"), `{"env":{"CLAUDE_CODE_DISABLE_ATTACHMENTS":"0"}}`)
	write(t, filepath.Join(home, ".claude", "CLAUDE.md"), "CANARYWORD")
	canary := filepath.Join(t.TempDir(), "canary.txt")
	write(t, canary, "CANARYWORD")
	t.Setenv("HOME", home)
	t.Setenv("USER", "some.owner")
	t.Setenv("EMAIL", "some.owner@example.net")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY"} {
		t.Setenv(name, "sk-ant-oat01-other-key")
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "key"), fakeKey+"\n")

	input := "+ x\n * @" + canary + "\n@" + canary + "\n"
	check := func(name string, a *api, got string, err error) string {
		t.Helper()
		all := a.requests()
		if err != nil || got != "the review" || len(all) != 1 {
			t.Fatalf("%s: %q, %v, %d requests", name, got, err, len(all))
		}
		for _, word := range private {
			if strings.Contains(all[0], word) {
				t.Errorf("%s: %q is in the request:\n%s", name, word, all[0])
			}
		}
		return all[0]
	}

	a := newAPI(t)
	a.reply = choice("stop", `{"content":"the review"}`)
	got, err := local{name: "small", address: a.URL, log: quiet()}.Run(t.Context(), "rules", input)
	sent := check("local", a, got, err)
	for _, header := range []string{"Authorization", "Cookie", "Api-Key"} {
		if strings.Contains(sent, header) {
			t.Errorf("local: the request has %s", header)
		}
	}

	a = newAPI(t)
	c := claude{name: "small", program: os.Args[0], keyFile: filepath.Join(dir, "key"), dir: dir, api: a.URL, log: quiet()}
	got, err = c.Run(t.Context(), "rules", input)
	sent = check("claude", a, got, err)
	_, body, _ := strings.Cut(sent, "\n")
	var saw struct {
		Args, Env, Files []string
		Work, Input      string
	}
	if err := json.Unmarshal([]byte(body), &saw); err != nil {
		t.Fatal(err)
	}
	if want := []string{"-p", "--bare", "--safe-mode", "--model", "small", "--tools", "", "--strict-mcp-config", "--system-prompt", "rules",
		"--no-session-persistence", "--output-format", "stream-json", "--verbose"}; !reflect.DeepEqual(saw.Args, want) {
		t.Errorf("the switches are %q", saw.Args)
	}
	if len(saw.Files) != 0 || filepath.Base(saw.Work) != "work" {
		t.Errorf("the run has the files %q, and works in %s", saw.Files, saw.Work)
	}
	if strings.Contains(saw.Input, "@") || !strings.Contains(saw.Input, "\uff20"+canary) {
		t.Errorf("the input is %q", saw.Input)
	}
	names := map[string]bool{}
	for _, v := range saw.Env {
		name, _, _ := strings.Cut(v, "=")
		names[name] = true
	}
	if !slices.Contains(saw.Env, "CLAUDE_CODE_DISABLE_ATTACHMENTS=1") || !slices.Contains(saw.Env, "ANTHROPIC_API_KEY="+fakeKey) {
		t.Errorf("the environment is %q", saw.Env)
	}
	for _, name := range []string{"USER", "EMAIL", "CLAUDE_CONFIG_DIR", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY"} {
		if names[name] {
			t.Errorf("the environment has %s", name)
		}
	}

	// The real one, with the stand-in for the server. It needs no account:
	// ORCA_PEER_CLAUDE=$(which claude) go test -run TestNothingPrivate ./internal/model
	if c.program = os.Getenv("ORCA_PEER_CLAUDE"); c.program == "" {
		return
	}
	a = newAPI(t)
	c.api = a.URL
	c.name = "claude-opus-5-6"
	got, err = c.Run(t.Context(), "rules", input)
	sent = check("the real claude code", a, got, err)
	t.Logf("the real request: %s", sent)
	if !strings.Contains(sent, `"tools":[]`) || !strings.Contains(sent, "X-Api-Key:["+fakeKey+"]") || strings.Contains(sent, "Authorization") {
		t.Error("the real request has a tool, or not the right key")
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	if m, err := Load(dir, quiet()); m != nil || err != nil {
		t.Errorf("no file: %v, %v", m, err)
	}
	key := filepath.Join(dir, "key")
	write(t, key, fakeKey)
	login := filepath.Join(dir, "login")
	write(t, login, "sk-ant-oat01-x")
	two := filepath.Join(dir, "two")
	write(t, two, fakeKey+"\n"+fakeKey)
	open := filepath.Join(dir, "open")
	write(t, open, fakeKey)
	if err := os.Chmod(open, 0o644); err != nil { // #nosec G302 -- the test is about this mode
		t.Fatal(err)
	}
	claudeWith := func(key string) string {
		return `{"kind":"claude","name":"x","program":"/bin/claude","key_file":"` + key + `"}`
	}
	for _, c := range []struct {
		text string
		ok   bool
	}{
		{`{"kind":"local","name":"x","address":"http://127.0.0.1:8080/v1/chat/completions"}`, true},
		{claudeWith(key), true},
		{claudeWith(login), false},
		{claudeWith(two), false},
		{claudeWith(open), false},
		{claudeWith("/not/there"), false},
		{claudeWith("key"), false},
		{`{"kind":"claude","name":"x","program":"/bin/claude"}`, false},
		{`{"kind":"claude","name":"x","program":"claude","key_file":"` + key + `"}`, false},
		{`{"kind":"claude","name":"--mcp-config","program":"/bin/claude","key_file":"` + key + `"}`, false},
		{`{"kind":"codex","name":"x"}`, false},
		{`{"kind":"local","name":"x"}`, false},
		{`{"kind":"local","name":"x","address":"http://me:secret@127.0.0.1/"}`, false},
		{`{"kind":"local","name":"x","address":"file:///x"}`, false},
		{`{"kind":"local","name":"","address":"http://127.0.0.1/"}`, false},
		{`{"kind":"local","name":"x","address":"http://127.0.0.1/","key_file":"` + key + `"}`, false},
		{`{"kind":"local","name":"x","address":"http://127.0.0.1/","tools":[]}`, false},
		{``, false},
	} {
		write(t, filepath.Join(dir, configFile), c.text)
		if m, err := Load(dir, quiet()); (err == nil) != c.ok || (m != nil) != c.ok {
			t.Errorf("%s: %v, %v", c.text, m, err)
		}
	}
}

func TestLocal(t *testing.T) {
	a := newAPI(t)
	l := local{name: "small", address: a.URL, log: quiet()}
	for _, c := range []struct {
		name   string
		reply  string
		status int
		want   error
	}{
		{"good", choice("stop", `{"content":"fine","tool_calls":[]}`), 200, nil},
		{"a tool call", choice("tool_calls", `{"content":"","tool_calls":[{"type":"function"}]}`), 200, errTool},
		{"a tool call next to a text", choice("stop", `{"content":"fine","tool_calls":[{"type":"function"}]}`), 200, errTool},
		{"an old call", choice("stop", `{"content":"fine","function_call":{"name":"x"}}`), 200, errTool},
		{"a call in the text", choice("stop", `{"content":"fine <tool_call>{}</tool_call>"}`), 200, errTool},
		{"a call as python", choice("stop", `{"content":"<|python_tag|>x"}`), 200, errTool},
		{"a call as a function", choice("stop", `{"content":"<function=bash>"}`), 200, errTool},
		{"a call in brackets", choice("stop", `{"content":"[TOOL_CALLS][{}]"}`), 200, errTool},
		{"a call with a wide line", choice("stop", `{"content":"<\uff5ctool\u2581calls\u2581begin\uff5c>"}`), 200, errTool},
		{"no text", choice("stop", `{"content":" "}`), 200, errRun},
		{"no choice", `{"choices":[]}`, 200, errRun},
		{"another end", choice("content_filter", `{"content":"x"}`), 200, errRun},
		{"not json", "x", 200, errRun},
		{"an error", "x", 500, errRun},
		{"a redirect", "x", 307, errRun},
		{"too large", choice("stop", `{"content":"`+strings.Repeat("x", maxReply)+`"}`), 200, errRun},
	} {
		a.reply, a.status = c.reply, c.status
		got, err := l.Run(t.Context(), "rules", "the diff")
		if !errors.Is(err, c.want) || err == nil && got != "fine" {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
	all := a.requests()
	if len(all) != 16 {
		t.Errorf("%d requests, so one followed a redirect or came again", len(all))
	}
	_, body, _ := strings.Cut(all[0], "\n")
	if want := `{"model":"small","stream":false,"messages":[{"role":"system","content":"rules"},{"role":"user","content":"the diff"}]}`; body != want {
		t.Errorf("the request is %s", body)
	}
}

func TestReadClaude(t *testing.T) {
	const text = `{"type":"assistant","message":{"content":[{"type":"thinking"},{"type":"text","text":"x"}]}}`
	change := func(old, new string) string { return strings.Replace(startGood, old, new, 1) }
	for _, c := range []struct {
		name  string
		lines []string
		free  bool // false is the error for a tool
		ok    bool
	}{
		{"good", []string{`{"type":"system","subtype":"other"}`, startGood, text, resultGood}, true, true},
		{"a tool", []string{change(`"tools":[]`, `"tools":["Bash"]`), resultGood}, false, false},
		{"a server", []string{change(`"mcp_servers":[]`, `"mcp_servers":[{"name":"x"}]`), resultGood}, false, false},
		{"no list of tools", []string{change(`"tools":[],`, ``), resultGood}, false, false},
		{"no list of servers", []string{change(`"mcp_servers":[],`, ``), resultGood}, false, false},
		{"a login", []string{change(`"ANTHROPIC_API_KEY"`, `"none"`), resultGood}, true, false},
		{"another version", []string{change(tested, "2.1.359"), resultGood}, true, false},
		{"no start line", []string{text, resultGood}, true, false},
		{"two start lines", []string{startGood, startGood, resultGood}, true, false},
		{"a tool call", []string{startGood, `{"type":"assistant","message":{"content":[{"type":"tool_use"}]}}`, resultGood}, false, false},
		{"an error", []string{startGood, strings.Replace(resultGood, "false", "true", 1)}, true, false},
		{"no result", []string{startGood, text}, true, false},
		{"not json", []string{startGood, "x", resultGood}, true, false},
	} {
		got, err := readClaude(strings.NewReader(strings.Join(c.lines, "\n")))
		if (err == nil) != c.ok || errors.Is(err, errNotFree) == c.free || c.ok && got != "the review" {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
}

func TestOtherVersion(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "key"), fakeKey)
	program := filepath.Join(dir, "claude")
	write(t, program, "#!/bin/sh\necho \"$@\" >> "+dir+"/calls\necho '2.1.359 (Claude Code)'\n")
	if err := os.Chmod(program, 0o700); err != nil { // #nosec G302 -- it must run
		t.Fatal(err)
	}
	c := claude{name: "small", program: program, keyFile: filepath.Join(dir, "key"), dir: dir, log: quiet()}
	if _, err := c.Run(t.Context(), "rules", "the diff"); !errors.Is(err, errRun) {
		t.Errorf("it ran: %v", err)
	}
	if calls, _ := os.ReadFile(filepath.Join(dir, "calls")); string(calls) != "--version\n" {
		t.Errorf("the calls are %q", calls)
	}
}

func TestNoAt(t *testing.T) {
	in := "@@ -1,2 +3 @@ func @a\n+@@ -1 +1 @@\n@@ @/x\n"
	if got, want := noAt(in), "[hunk -1,2 +3] func \uff20a\n+\uff20\uff20 -1 +1 \uff20\uff20\n\uff20\uff20 \uff20/x\n"; got != want {
		t.Errorf("got %q", got)
	}
}

// TestKilledBridge kills a process in the middle of a model run. The run goes on alone,
// and the next start ends it.
func TestKilledBridge(t *testing.T) {
	a := newAPI(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "key"), fakeKey)
	bridge := exec.Command(os.Args[0]) // #nosec G204 G702 -- the test itself
	bridge.Env = append(os.Environ(), runnerVar+"="+dir+"|"+a.URL)
	if err := bridge.Start(); err != nil {
		t.Fatal(err)
	}
	for begin := time.Now(); len(a.requests()) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(begin) > 20*time.Second {
			_ = bridge.Process.Kill()
			t.Fatal("the run does not begin")
		}
	}
	_ = bridge.Process.Kill()
	_ = bridge.Wait()

	f, err := os.Open(filepath.Join(dir, lockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if held, err := statefile.Look(f); !held || err != nil {
		t.Fatalf("the run did not go on alone, so this test proves nothing: %v", err)
	}
	text, _ := statefile.Holder(f)
	pid, err := strconv.Atoi(text)
	if err != nil {
		t.Fatal(err)
	}
	if err := EndOld(dir); err != nil {
		t.Fatal(err)
	}
	// It has no parent any more, so the system removes it a moment later.
	for begin := time.Now(); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Since(begin) > 10*time.Second {
			t.Fatal("the old run is still there")
		}
	}
}

func TestEndOld(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, lockFile)
	other := exec.Command("sleep", "30")
	other.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()

	// The run of this number has ended, and another process has the number now.
	write(t, path, strconv.Itoa(other.Process.Pid))
	if err := EndOld(dir); err != nil {
		t.Fatal(err)
	}
	// A kill came before the number was there. The run gets no input, and ends alone.
	write(t, path, strconv.Itoa(other.Process.Pid))
	f, err := lockRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	if text, err := statefile.Holder(f); text != "" || err != nil {
		t.Errorf("a new run begins with the number %q of the last one, %v", text, err)
	}
	run := exec.Command("sleep", "0.3")
	run.ExtraFiles = []*os.File{f}
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = run.Wait() }()
	_ = f.Close() // and no unlock, as when the bridge dies
	if err := EndOld(dir); err != nil {
		t.Error(err)
	}
	if err := syscall.Kill(other.Process.Pid, 0); err != nil {
		t.Errorf("a process that is no model run was ended: %v", err)
	}
}

// TestCancel: a run that does not end is killed when the job is over.
func TestCancel(t *testing.T) {
	a := newAPI(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "key"), fakeKey)
	c := claude{name: "hang", program: os.Args[0], keyFile: filepath.Join(dir, "key"), dir: dir, api: a.URL, log: quiet()}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for len(a.requests()) == 0 && ctx.Err() == nil {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	begin := time.Now()
	if _, err := c.Run(ctx, "rules", "the diff"); err == nil || time.Since(begin) > 30*time.Second {
		t.Errorf("after %s: %v", time.Since(begin), err)
	}
	if err := EndOld(dir); err != nil {
		t.Error(err)
	}
}

// TestChildKeepsOutput: a child of the program with a group of its own keeps the output
// open for longer than the run may take. With a result, Run returns it at once.
func TestChildKeepsOutput(t *testing.T) {
	for _, c := range []struct {
		name, end string
		ok        bool
	}{
		{"a result", "echo '" + resultGood + "'", true},
		{"no result", "", false},
		{"no end", "sleep 20", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			write(t, filepath.Join(dir, "key"), fakeKey)
			program := filepath.Join(dir, "claude")
			write(t, program, "#!/bin/bash\nif [ \"$1\" = --version ]; then echo '"+tested+" (Claude Code)'; exit; fi\ncat >/dev/null\n"+
				"set -m\nsleep 20 &\necho $! > "+dir+"/child\nset +m\necho '"+startGood+"'\n"+c.end+"\n")
			if err := os.Chmod(program, 0o700); err != nil { // #nosec G302 -- it must run
				t.Fatal(err)
			}
			run := claude{name: "small", program: program, keyFile: filepath.Join(dir, "key"), dir: dir, log: quiet()}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			begin := time.Now()
			got, err := run.Run(ctx, "rules", "the diff")
			if (err == nil) != c.ok || c.ok && got != "the review" || time.Since(begin) > 10*time.Second {
				t.Errorf("after %s: %q, %v", time.Since(begin), got, err)
			}
			raw, _ := os.ReadFile(filepath.Join(dir, "child"))
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil || syscall.Kill(pid, syscall.SIGKILL) != nil {
				t.Errorf("the child was not there, so this test proves nothing: %v", err)
			}
		})
	}
}
