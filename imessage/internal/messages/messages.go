// Package messages asks Apple's Messages to send a text, through osascript.
package messages

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// Program is the osascript of macOS.
const Program = "/usr/bin/osascript"

var (
	//go:embed send.applescript
	sendScript string
	//go:embed accounts.applescript
	accountsScript string
)

// ErrNotSent is the error of a send that surely did not begin. After each other
// error the text can be on its way.
var ErrNotSent = errors.New("nothing was sent")

// The errors that a person can do something about.
var (
	ErrNotRunning = errors.New("messages is not running")
	ErrNotAllowed = errors.New("macos does not let this program control messages: the automation permission is missing")
)

// known has the error numbers of the scripts and of macOS. The text of an error
// can have an address, so nobody sees it.
var known = map[string]error{
	"1000":  ErrNotRunning,
	"-600":  ErrNotRunning,
	"1001":  errors.New("messages does not have the paired chat"),
	"1002":  errors.New("the account of the chat is not iMessage"),
	"1003":  errors.New("the account of the chat is off"),
	"1004":  errors.New("the account of the chat is not connected"),
	"1005":  errors.New("the chat has not exactly one other person"),
	"1007":  errors.New("the script did not get its values"),
	"1006":  errors.New("the chat is with another address"),
	"-1743": ErrNotAllowed,
	"-1744": ErrNotAllowed,
	"-1712": errors.New("messages did not answer in time"),
}

// App is the Messages app of this user.
type App struct {
	// Osascript is Program, or what a test has in its place.
	Osascript string
	// Patience is how long one call can take.
	Patience time.Duration
}

// Send asks Messages to send a text to a chat. A nil error does not mean that
// the text was sent: osascript also says that when nothing happened. Only a row
// in the database proves it.
//
// The values go through stdin. As arguments, each user of this computer could see
// them in the list of processes while the script runs.
func (a App) Send(ctx context.Context, chat, owner, text string) error {
	if chat == "" || owner == "" || strings.TrimSpace(text) == "" ||
		strings.ContainsRune(chat+owner+text, 0) {
		return fmt.Errorf("%w: the chat, the owner or the text is not usable", ErrNotSent)
	}
	values, err := json.Marshal(map[string]string{"chat": chat, "owner": owner, "text": text})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	_, faults, err := a.run(ctx, sendScript, values)
	return sendError(faults, err)
}

func sendError(faults string, err error) error {
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !exit.Exited() || strings.Contains(faults, "started") {
		return fmt.Errorf("it is not known if the text was sent: %w", reason(faults, err))
	}
	return fmt.Errorf("%w: %w", ErrNotSent, reason(faults, err))
}

// Account is one account of Messages.
type Account struct {
	Service       string
	On, Connected bool
	// Name is the description of the account, which mostly has its address.
	Name string
}

// Accounts returns the accounts of Messages. The first call of a program makes
// macOS ask the person at the computer, and waits for the answer.
func (a App) Accounts(ctx context.Context) ([]Account, error) {
	out, faults, err := a.run(ctx, accountsScript, nil)
	if err != nil {
		return nil, reason(faults, err)
	}
	var all []Account
	for line := range strings.Lines(out) {
		f := strings.SplitN(strings.TrimSpace(line), "\t", 4)
		if len(f) == 4 {
			all = append(all, Account{Service: f[0], On: f[1] == "on", Connected: f[2] == "connected", Name: f[3]})
		}
	}
	return all, nil
}

var number = regexp.MustCompile(`\((-?\d+)\)\s*$`)

func reason(faults string, err error) error {
	if m := number.FindStringSubmatch(faults); m != nil {
		if e := known[m[1]]; e != nil {
			return e
		}
		return fmt.Errorf("osascript says error %s", m[1])
	}
	return fmt.Errorf("osascript: %w", err)
}

func (a App) run(ctx context.Context, script string, input []byte) (out, faults string, err error) {
	ctx, cancel := context.WithTimeout(ctx, a.Patience)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.Osascript, "-e", script) // #nosec G204 -- both are fixed
	cmd.Stdin = bytes.NewReader(input)
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return stdout.String(), stderr.String(), err
}
