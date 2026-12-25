package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// maxOutput bounds what the probe reads from one CLI call.
const maxOutput = 4 << 20

// serviceEnv is the whole environment the CLI gets. It is an allowlist: every
// ORCA_* variable of the calling session is absent, so the probe cannot borrow
// that session's identity.
func serviceEnv(getenv func(string) string) []string {
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	for _, name := range []string{"HOME", "USER", "TMPDIR"} {
		if v := getenv(name); v != "" {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// client runs the Orca CLI with argument arrays, never through a shell.
type client struct {
	bin string
	env []string
	dir string
}

type limitedBuffer struct {
	bytes.Buffer
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > maxOutput {
		b.overflow = true
		return 0, errors.New("orca output exceeds limit")
	}
	return b.Buffer.Write(p)
}

func (c client) run(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	// #nosec G204 -- the binary is operator configuration and arguments are an array.
	cmd := exec.CommandContext(ctx, c.bin, args...)
	cmd.Env = c.env
	cmd.Dir = c.dir
	cmd.WaitDelay = 5 * time.Second
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out limitedBuffer
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	err := cmd.Run()
	if out.overflow {
		return nil, errors.New("orca output exceeds limit")
	}
	if out.Len() > 0 {
		// The CLI reports failures as JSON on stdout too; the parser decides.
		return out.Bytes(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("orca %s: %w", args[0], err)
	}
	return nil, errors.New("orca printed nothing")
}

// sendArgs builds the send call. The body goes through stdin; only
// program-owned values are arguments.
func sendArgs(terminal, bot, chat, subject string) []string {
	return []string{
		"orchestration", "send",
		"--from", terminal,
		"--to", "bot:" + bot,
		"--chat", chat,
		"--type", "question",
		"--subject", subject,
		"--body-file", "-",
		"--json", "--full",
	}
}

func checkArgs(terminal string, wait time.Duration) []string {
	return []string{
		"orchestration", "check",
		"--terminal", terminal,
		"--wait", "--timeout-ms", strconv.FormatInt(wait.Milliseconds(), 10),
		"--json", "--full",
	}
}

func (c client) chats(ctx context.Context, bot string) ([]chat, []byte, error) {
	raw, err := c.run(ctx, "", "bot", "chats", "--bot", bot, "--all", "--json")
	if err != nil {
		return nil, nil, err
	}
	list, err := parseChats(raw)
	return list, raw, err
}

func (c client) send(ctx context.Context, terminal, bot, chat, subject, body string) (string, []byte, error) {
	raw, err := c.run(ctx, body, sendArgs(terminal, bot, chat, subject)...)
	if err != nil {
		return "", nil, err
	}
	id, err := parseSent(raw)
	return id, raw, err
}

func (c client) check(ctx context.Context, terminal string, wait time.Duration) ([]message, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, wait+15*time.Second)
	defer cancel()
	raw, err := c.run(ctx, "", checkArgs(terminal, wait)...)
	if err != nil {
		return nil, nil, err
	}
	messages, err := parseMessages(raw)
	return messages, raw, err
}

func (c client) transcript(ctx context.Context, chat string) ([]entry, []byte, error) {
	raw, err := c.run(ctx, "", "agent", "read", "orca_session_id:"+chat, "--limit", "100", "--json")
	if err != nil {
		return nil, nil, err
	}
	entries, err := parseTranscript(raw)
	return entries, raw, err
}
