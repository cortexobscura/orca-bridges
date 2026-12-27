package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	modelDeadline = 4 * time.Minute
	maxReply      = 1 << 20
)

// runner is one model run with no tools. The error text can go to the peer, so it
// has nothing of this computer in it.
type runner interface {
	run(ctx context.Context, system, input string) (string, error)
}

// modelConfig names the runner. There is no codex: it keeps tools when all its
// features are off, and its start line does not list them. See docs/peer.md.
type modelConfig struct {
	Kind    string `json:"kind"`              // claude or local
	Name    string `json:"name"`              // the name of the model
	Address string `json:"address,omitempty"` // of the chat completions of a local model
	// Folder gets the empty folder of each run. The model can read its path, so
	// it should not have the name of the user in it.
	Folder string `json:"folder,omitempty"`
}

func (m modelConfig) runner(note func(event string, more fields)) (runner, error) {
	switch m.Kind {
	case "claude":
		return claude{m, "claude", note}, nil
	case "local":
		return local{m, note}, nil
	}
	return nil, fmt.Errorf("no runner %q", m.Kind)
}

var errTool = failure{failed, "the model run was refused, because it was not free of tools"}
var errModel = failure{failed, "the model gave no answer"}

type claude struct {
	modelConfig
	binary string
	note   func(event string, more fields)
}

// noAt takes the at signs out of a text. Claude Code reads "@path" in its input
// and puts the file into the request, also with no tools and with a start line
// that lists none. A comment line of a diff such as " * @/some/file" is enough.
func noAt(text string) string {
	return strings.ReplaceAll(hunkHead.ReplaceAllString(text, "[hunk $1]"), "@", "\uff20")
}

var hunkHead = regexp.MustCompile(`(?m)^@@ (-[0-9,]+ \+[0-9,]+) @@`)

func (c claude) run(ctx context.Context, system, input string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, modelDeadline)
	defer cancel()
	private, err := c.account(ctx)
	if err != nil {
		c.note("model-refused", fields{"why": "the account is not known, so a reply cannot be checked"})
		return "", errModel
	}
	dir, err := os.MkdirTemp(c.Folder, "run-")
	if err != nil {
		return "", errModel
	}
	defer func() { _ = os.Remove(dir) }()

	cmd := c.command(ctx, "-p", "--model", c.Name, "--tools", "", "--strict-mcp-config", "--safe-mode",
		"--system-prompt", system, "--no-session-persistence", "--output-format", "stream-json", "--verbose")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(noAt(input))
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return "", errModel
	}
	text, start, err := readClaude(out)
	if err != nil {
		cancel() // it ends the whole group of the process
	}
	ended := cmd.Wait()
	c.note("model-start", fields{"line": start})
	if err != nil {
		c.note("model-refused", fields{"why": err.Error()})
		if errors.Is(err, errNotFree) {
			return "", errTool
		}
		return "", errModel
	}
	if ended != nil {
		return "", errModel
	}
	// Claude Code gives the address of the account to the model, and no switch
	// stops that for a login. This finds only the plain form of it.
	for _, word := range private {
		if strings.Contains(strings.ToLower(strings.ReplaceAll(text, "\uff20", "@")), strings.ToLower(word)) {
			c.note("model-refused", fields{"why": "the reply has the address of the account"})
			return "", failure{failed, "the review was refused, because it had private data in it"}
		}
	}
	return text, nil
}

func (c claude) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.binary, args...) // #nosec G204 -- fixed switches, the owner names the model
	cmd.Env = []string{"CLAUDE_CODE_DISABLE_ATTACHMENTS=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
	for _, name := range []string{"HOME", "USER", "PATH", "TMPDIR"} {
		cmd.Env = append(cmd.Env, name+"="+os.Getenv(name))
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// account returns the words that no reply may have.
func (c claude) account(ctx context.Context) ([]string, error) {
	out, err := c.command(ctx, "auth", "status").Output()
	if err != nil {
		return nil, err
	}
	var status struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(out, &status); err != nil {
		return nil, err
	}
	name, _, ok := strings.Cut(status.Email, "@")
	if !ok || len(name) < 3 {
		return nil, errors.New("no address")
	}
	return []string{status.Email, name}, nil
}

var errNotFree = errors.New("a tool or an mcp server is there")

// startLine is the part of the start line that counts. A missing list is not an
// empty one.
type startLine struct {
	Tools   *[]string          `json:"tools"`
	Servers *[]json.RawMessage `json:"mcp_servers"`
	Version string             `json:"claude_code_version"`
	Model   string             `json:"model"`
}

func (s startLine) free() bool {
	return s.Tools != nil && s.Servers != nil && len(*s.Tools)+len(*s.Servers) == 0
}

// readClaude reads the lines of a run, and stops at the first sign of a tool. The
// start line comes before the first request to the model.
func readClaude(r io.Reader) (string, *startLine, error) {
	lines := bufio.NewScanner(io.LimitReader(r, 16<<20))
	lines.Buffer(nil, 4<<20)
	var start *startLine
	for lines.Scan() {
		var l struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
			startLine
			Message struct {
				Content []struct {
					Type string `json:"type"`
				} `json:"content"`
			} `json:"message"`
			IsError bool   `json:"is_error"`
			Result  string `json:"result"`
		}
		if err := json.Unmarshal(lines.Bytes(), &l); err != nil {
			return "", start, errors.New("a line that is not json")
		}
		if l.Type == "system" && l.Subtype == "init" {
			if start != nil {
				return "", start, errors.New("two start lines")
			}
			start = &l.startLine
			if !start.free() {
				return "", start, errNotFree
			}
			continue
		}
		if l.Type != "system" && start == nil {
			return "", nil, errors.New("no start line")
		}
		for _, c := range l.Message.Content {
			if c.Type != "text" && c.Type != "thinking" && c.Type != "redacted_thinking" {
				return "", start, errNotFree
			}
		}
		if l.Type == "result" {
			if l.IsError || l.Subtype != "success" || strings.TrimSpace(l.Result) == "" {
				return "", start, errors.New("the run failed")
			}
			return l.Result, start, nil
		}
	}
	return "", start, errors.New("no result")
}

// local asks a model on a computer of the owner. The request has no tools field.
type local struct {
	modelConfig
	note func(event string, more fields)
}

func (l local) run(ctx context.Context, system, input string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, modelDeadline)
	defer cancel()
	type turn struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	body, err := json.Marshal(map[string]any{
		"model": l.Name, "stream": false,
		"messages": []turn{{"system", system}, {"user", input}},
	})
	if err != nil {
		return "", errModel
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, l.Address, bytes.NewReader(body))
	if err != nil {
		return "", errModel
	}
	r.Header.Set("Content-Type", "application/json")
	// The diff goes to this address only.
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(r) // #nosec G704 -- the owner names the address
	if err != nil {
		return "", errModel
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil || len(raw) > maxReply || resp.StatusCode != http.StatusOK {
		return "", errModel
	}
	text, err := readCompletion(raw)
	if errors.Is(err, errNotFree) {
		l.note("model-refused", fields{"why": "the reply has a tool call"})
		return "", errTool
	}
	if err != nil {
		return "", errModel
	}
	return text, nil
}

func readCompletion(raw []byte) (string, error) {
	var reply struct {
		Choices []struct {
			Finish  string `json:"finish_reason"`
			Message struct {
				Content  string          `json:"content"`
				Calls    json.RawMessage `json:"tool_calls"`
				Function json.RawMessage `json:"function_call"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return "", err
	}
	if len(reply.Choices) != 1 {
		return "", errors.New("not one choice")
	}
	c := reply.Choices[0]
	empty := func(v json.RawMessage) bool { return v == nil || string(v) == "null" || string(v) == "[]" }
	// A server that does not know the form of the model leaves a call in the text.
	if !empty(c.Message.Calls) || !empty(c.Message.Function) || c.Finish == "tool_calls" || c.Finish == "function_call" ||
		strings.Contains(c.Message.Content, "<tool_call>") {
		return "", errNotFree
	}
	if c.Finish != "stop" && c.Finish != "length" || strings.TrimSpace(c.Message.Content) == "" {
		return "", errors.New("no text")
	}
	return c.Message.Content, nil
}

// runFolder makes the folder for the runs, outside the home of the user.
func runFolder() (string, error) {
	dir, err := os.MkdirTemp("", "peer-runs-")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}
