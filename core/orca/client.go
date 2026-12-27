// Package orca asks an Orca bot questions through the Orca CLI.
package orca

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// macBin is where the macOS app keeps its CLI.
const macBin = "/Applications/Orca.app/Contents/Resources/bin/orca"

// DefaultBin returns the CLI to use when the configuration names none, or ""
// when there is none.
func DefaultBin() string { return defaultBin(runtime.GOOS) }

func defaultBin(goos string) string {
	if goos == "darwin" {
		return macBin
	}
	// On Linux the app installs its CLI as orca-ide, because orca is also the
	// name of the GNOME screen reader.
	for _, name := range []string{"orca-ide", "orca"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}

// maxOutput bounds what is read from one CLI call.
const maxOutput = 4 << 20

var errTooLarge = errors.New("orca output exceeds limit")

// Env is the whole environment the CLI gets. It is an allowlist: every ORCA_*
// variable of the calling session is absent, so the caller cannot borrow that
// session's identity.
func Env(getenv func(string) string) []string {
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	for _, name := range []string{"HOME", "USER", "TMPDIR"} {
		if v := getenv(name); v != "" {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// Client runs the Orca CLI with argument arrays, never through a shell.
type Client struct {
	Bin string
	Env []string
	// AllLimit bounds each program call of All. Zero means 30 seconds.
	AllLimit time.Duration
	// Dump, when set, gets each raw result. Results hold message text.
	Dump func(name string, raw []byte)
}

// New returns a client with the environment a service needs.
func New(bin string) *Client { return &Client{Bin: bin, Env: Env(os.Getenv)} }

// limitedBuffer keeps at most maxOutput bytes. The buffer is not embedded: its
// ReadFrom would be promoted, and io.Copy would use that and never call Write.
type limitedBuffer struct {
	buf      bytes.Buffer
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > maxOutput {
		b.overflow = true
		return 0, errTooLarge
	}
	return b.buf.Write(p)
}

func (c *Client) run(ctx context.Context, name, stdin string, args ...string) ([]byte, error) {
	// #nosec G204 -- the binary is operator configuration and arguments are an array.
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	cmd.Env = c.Env
	cmd.Dir = "/"
	cmd.WaitDelay = 5 * time.Second
	// Ctrl-C in the operator's terminal must not reach a send in the middle.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// The program can have children, which would live on and hold its output.
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out limitedBuffer
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	err := cmd.Run()
	if out.overflow {
		return nil, errTooLarge
	}
	if out.buf.Len() > 0 {
		// The CLI reports failures as JSON on stdout too; the parser decides.
		if c.Dump != nil {
			c.Dump(name, out.buf.Bytes())
		}
		return out.buf.Bytes(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("orca %s: %w", name, err)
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

func waitArgs(terminal string, wait time.Duration) []string {
	return []string{
		"orchestration", "check",
		"--terminal", terminal,
		"--wait", "--timeout-ms", strconv.FormatInt(wait.Milliseconds(), 10),
		"--json", "--full",
	}
}

// Chats lists all chats of a bot, closed ones too.
func (c *Client) Chats(ctx context.Context, bot string) ([]Chat, error) {
	raw, err := c.run(ctx, "chats", "", "bot", "chats", "--bot", bot, "--all", "--json")
	if err != nil {
		return nil, err
	}
	return parseChats(raw)
}

// Send asks the bot a question in the given chat, or in a new one.
func (c *Client) Send(ctx context.Context, terminal, bot, chat, subject, body string) (Sent, error) {
	raw, err := c.run(ctx, "send", body, sendArgs(terminal, bot, chat, subject)...)
	if err != nil {
		return Sent{}, err
	}
	return parseSent(raw, chat)
}

// Wait returns new mail, and marks it as read. No mail in time is no error.
func (c *Client) Wait(ctx context.Context, terminal string, wait time.Duration) ([]Message, error) {
	ctx, cancel := context.WithTimeout(ctx, wait+15*time.Second)
	defer cancel()
	raw, err := c.run(ctx, "wait", "", waitArgs(terminal, wait)...)
	if err != nil {
		return nil, err
	}
	return parseMessages(raw)
}

// All returns recent mail, also mail that Wait returned before.
//
// Orca gives the newest 100 mails, and one mail can have almost 1 MiB. Some
// large ones would make each later call fail, so then this asks for fewer. The
// inbox command has the same rows, newest first, and marks nothing as read.
// Each call has its own limit: a program that hangs must not hold the caller.
func (c *Client) All(ctx context.Context, terminal string) ([]Message, error) {
	run := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, cmp.Or(c.AllLimit, 30*time.Second))
		defer cancel()
		return c.run(ctx, "all", "", args...)
	}
	raw, err := run("orchestration", "check", "--terminal", terminal, "--all", "--json", "--full")
	for rows := 50; rows > 0 && errors.Is(err, errTooLarge); rows /= 2 {
		raw, err = run("orchestration", "inbox", "--terminal", terminal, "--limit", strconv.Itoa(rows), "--json", "--full")
	}
	if err != nil {
		return nil, err
	}
	return parseMessages(raw)
}

// Transcript returns the newest entries of a chat.
func (c *Client) Transcript(ctx context.Context, chat string) ([]Entry, error) {
	raw, err := c.run(ctx, "transcript", "", "agent", "read", "orca_session_id:"+chat, "--limit", "100", "--json")
	if err != nil {
		return nil, err
	}
	return parseTranscript(raw)
}

// Turn returns what the chat says about a question. It needs no mail, so it also
// works when the mailbox is gone.
func (c *Client) Turn(ctx context.Context, chat, question string) (Turn, error) {
	turns, err := c.Turns(ctx, chat, question)
	return turns[question], err
}

// Turns is Turn for more questions of one chat, by their ids. It reads the chat
// one time.
func (c *Client) Turns(ctx context.Context, chat string, questions ...string) (map[string]Turn, error) {
	raw, err := c.run(ctx, "transcript", "", "agent", "read", "orca_session_id:"+chat, "--limit", "100", "--json")
	if err != nil {
		return nil, err
	}
	turns := map[string]Turn{}
	for _, q := range questions {
		if turns[q], err = parseTurn(raw, q); err != nil {
			return nil, err
		}
	}
	return turns, nil
}

// CreateTerminal opens a plain terminal in a workspace folder and returns its
// handle.
func (c *Client) CreateTerminal(ctx context.Context, workspace, title string) (string, error) {
	raw, err := c.run(ctx, "create", "", "terminal", "create", "--worktree", "path:"+workspace, "--title", title, "--keep-open", "--json")
	if err != nil {
		return "", err
	}
	return parseCreated(raw)
}

// CheckTerminal reports whether the mailbox terminal is open.
func (c *Client) CheckTerminal(ctx context.Context, terminal string) error {
	raw, err := c.run(ctx, "terminal", "", "terminal", "show", "--terminal", terminal, "--json")
	if err != nil {
		return err
	}
	return parseTerminal(raw)
}
