package model

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
)

// tested is the only version of Claude Code that may run. What its requests hold and
// how it reads "@path" can change with each version: run TestRealClaude with a new
// one before it goes in here.
const tested = "2.1.358"

// claude runs Claude Code with --bare and an API key.
type claude struct {
	name, program, keyFile string
	dir                    string // of the bridge, for the lock of a run
	log                    *slog.Logger
	api                    string // the address of the stand-in of a test
}

// readKey reads the API key. A token of a login begins with sk-ant-oat, and is
// refused like everything else that is no API key.
func readKey(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("the api key must be in a file that only you can read: run chmod 600 on it")
	}
	raw, err := strict.ReadFile(path, "the file of the api key", 4096)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(raw))
	if !keyForm.MatchString(key) {
		return "", errors.New("the file of the api key must have one api key of anthropic and nothing else. a login is refused")
	}
	return key, nil
}

var keyForm = regexp.MustCompile(`^sk-ant-api[\w-]+$`)

// noAt takes the at signs out of a text. Claude Code can read "@path" in its input and
// put the file into the request, also with no tools and with a start line that lists
// none. A comment line of a diff such as " * @/some/file" is enough. This is the
// second wall. The first one is a variable, which a setting can switch off.
func noAt(text string) string {
	return strings.ReplaceAll(hunkHead.ReplaceAllString(text, "[hunk $1]"), "@", "\uff20")
}

var hunkHead = regexp.MustCompile(`(?m)^@@ (-[0-9,]+ \+[0-9,]+) @@`)

func (c claude) Run(ctx context.Context, system, input string) (string, error) {
	text, err := c.ask(ctx, system, input)
	if err == nil {
		return text, nil
	}
	c.log.Warn("the model run was refused", "why", err)
	if errors.Is(err, errNotFree) {
		return "", errTool
	}
	return "", errRun
}

func (c claude) ask(ctx context.Context, system, input string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	key, err := readKey(c.keyFile)
	if err != nil {
		return "", err
	}
	// Its home is a new folder: no login, no setting and no CLAUDE.md of the user. It
	// is not in the folder of the bridge, whose path can have the name of the user.
	home, err := os.MkdirTemp("", "orca-peer-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(home) }()
	if err := os.Mkdir(filepath.Join(home, "work"), 0o700); err != nil {
		return "", err
	}
	version, err := c.command(ctx, home, "--version").Output()
	if err != nil {
		return "", err
	}
	if have, _, _ := strings.Cut(string(version), " "); have != tested {
		return "", fmt.Errorf("claude code %.20q was not tested, only %s", have, tested)
	}

	lock, err := lockRun(c.dir)
	if err != nil {
		return "", err
	}
	defer statefile.Release(lock)
	cmd := c.command(ctx, home, "-p", "--bare", "--safe-mode", "--model", c.name, "--tools", "", "--strict-mcp-config",
		"--system-prompt", system, "--no-session-persistence", "--output-format", "stream-json", "--verbose")
	cmd.Env = append(cmd.Env, "ANTHROPIC_API_KEY="+key)
	cmd.ExtraFiles = []*os.File{lock}
	in, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	// When this program is killed before the next line, the run gets an empty input
	// and ends with no request.
	// A child that has a group of its own is not killed with it, and can keep the output
	// open. So the end of the time also closes the output here.
	defer context.AfterFunc(ctx, func() { _ = out.Close() })()
	err = statefile.Sign(lock, strconv.Itoa(cmd.Process.Pid))
	var text string
	if err == nil {
		go func() {
			_, _ = io.WriteString(in, noAt(input))
			_ = in.Close()
		}()
		text, err = readClaude(out)
	}
	if err != nil {
		cancel() // it ends the whole group of the process
	}
	go func() { _, _ = io.Copy(io.Discard, out) }() // until Wait closes it
	ended := cmd.Wait()
	if err == nil {
		err = ended
	}
	return text, err
}

func (c claude) command(ctx context.Context, home string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.program, args...) // #nosec G204 -- fixed switches, the owner names the program and the model
	cmd.Dir = filepath.Join(home, "work")
	// Nothing else of the environment goes in: it can have a login.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home,
		"CLAUDE_CODE_DISABLE_ATTACHMENTS=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
	if c.api != "" {
		cmd.Env = append(cmd.Env, "ANTHROPIC_BASE_URL="+c.api)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

const (
	lockFile = "run.lock"
	endTries = 50
	endPause = 100 * time.Millisecond
)

// EndOld ends the model run that an earlier process of the bridge left behind when it
// was killed. The caller must have the lock of the folder.
func EndOld(dir string) error {
	f, err := lockRun(dir)
	if err == nil {
		statefile.Release(f)
	}
	return err
}

// lockRun takes the lock of a run. The run has a copy of the open file, so the lock is
// there as long as the run is. Then the number in the file is the one of its group,
// and no number that something else got since.
func lockRun(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- own folder
	if err != nil {
		return nil, err
	}
	for range endTries {
		err = statefile.Lock(f, statefile.IsHeld)
		if err == nil {
			// The number of the last run must not be there when the next one starts.
			if err = statefile.Sign(f, ""); err == nil {
				return f, nil
			}
		}
		if !statefile.IsHeld(err) {
			break
		}
		// With no number yet, the run has no input, and ends alone.
		text, _ := statefile.Holder(f)
		if pid, wrong := strconv.Atoi(text); wrong == nil && pid > 1 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
		time.Sleep(endPause)
	}
	_ = f.Close()
	return nil, fmt.Errorf("an old model run does not end: %w", err)
}

// startLine is the part of the start line that counts. A missing list is not an empty
// one.
type startLine struct {
	Tools   *[]string          `json:"tools"`
	Servers *[]json.RawMessage `json:"mcp_servers"`
	Key     string             `json:"apiKeySource"`
	Version string             `json:"claude_code_version"`
}

func (s startLine) check() error {
	switch {
	case s.Tools == nil || s.Servers == nil || len(*s.Tools)+len(*s.Servers) > 0:
		return errNotFree
	case s.Key != "ANTHROPIC_API_KEY":
		return errors.New("claude code does not use the api key")
	case s.Version != tested:
		return errors.New("another version of claude code started")
	}
	return nil
}

// readClaude reads the lines of a run, and stops at the first sign of a tool.
func readClaude(r io.Reader) (string, error) {
	lines := bufio.NewScanner(io.LimitReader(r, 16<<20))
	lines.Buffer(nil, 4<<20)
	started := false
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
			return "", errors.New("a line that is not json")
		}
		if l.Type == "system" && l.Subtype == "init" {
			if started {
				return "", errors.New("two start lines")
			}
			started = true
			if err := l.check(); err != nil {
				return "", err
			}
			continue
		}
		if l.Type != "system" && !started {
			return "", errors.New("no start line")
		}
		for _, c := range l.Message.Content {
			if c.Type != "text" && c.Type != "thinking" && c.Type != "redacted_thinking" {
				return "", errNotFree
			}
		}
		if l.Type == "result" {
			if l.IsError || l.Subtype != "success" || strings.TrimSpace(l.Result) == "" {
				return "", errors.New("the run failed")
			}
			return l.Result, nil
		}
	}
	return "", errors.New("no result")
}
