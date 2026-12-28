// Command orca-peer lets the bots of two people do small jobs for each other.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/cortexobscura/orca-bridges/peer/internal/bridge"
	"github.com/cortexobscura/orca-bridges/peer/internal/job"
)

const usage = `usage:
  orca-peer setup -relay host -name name   make the account of the bot, and tell it who you are
  orca-peer pair                           make a group, and show a link for the other owner
  orca-peer pair -join                     join the group of the other owner with that link
  orca-peer run                            work, until ctrl-c
  orca-peer status                         say what is there. exit code 1 when it does not work
  orca-peer ask release-notes owner/name   order a job from the peer
  orca-peer ask check-pr link
  orca-peer block                          stop everything from and to the peer now
  orca-peer allow stop                     the yes for one stop. status shows its id
pair goes on with a pairing that has begun, and is the way back after a block. pair -new
forgets the pairing, and begins again.
each command takes -dir folder before its other words. the default is ~/.config/orca-peer`

var errNotReady = errors.New("not ready")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "orca-peer:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, errOut io.Writer) (err error) {
	if len(args) == 0 {
		return errors.New(usage)
	}
	name := args[0]
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("dir", "", "")
	var relay, bot string
	var how bridge.How
	words := 0
	switch name {
	case "setup":
		flags.StringVar(&relay, "relay", "", "")
		flags.StringVar(&bot, "name", "", "")
	case "pair":
		flags.BoolVar(&how.Join, "join", false, "")
		flags.BoolVar(&how.Fresh, "new", false, "")
	case "ask":
		words = 2
	case "allow":
		words = 1
	case "run", "status", "block":
	default:
		return errors.New(usage)
	}
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != words {
		return errors.New(usage)
	}
	if *dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		*dir = filepath.Join(home, ".config", "orca-peer")
	}
	path, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	syscall.Umask(0o077)
	if name == "setup" {
		if err := os.MkdirAll(path, 0o700); err != nil { // #nosec G703 -- the owner names the folder
			return err
		}
	}
	// The check of the folder comes before the log makes something in it.
	if _, err := bridge.Open(path, out, nil); err != nil {
		return err
	}
	also := io.Discard
	if name == "run" {
		also = errOut
	}
	log, closeLog, err := bridge.NewLog(path, also)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeLog()) }()
	f, err := bridge.Open(path, out, log)
	if err != nil {
		return err
	}
	switch name {
	case "setup", "pair":
		t, err := openTerminal()
		if err != nil {
			return err
		}
		if name == "setup" {
			return f.Setup(ctx, t, relay, bot)
		}
		return f.Pair(ctx, t, how)
	case "run":
		return f.Run(ctx)
	case "block":
		return f.Block(ctx)
	case "allow":
		return f.Allow(flags.Arg(0))
	case "ask":
		input, err := askInput(flags.Arg(0), flags.Arg(1))
		if err != nil {
			return err
		}
		return f.Ask(flags.Arg(0), input)
	}
	ok, err := f.Status()
	if err == nil && !ok {
		err = errNotReady
	}
	return err
}

// askInput makes the input of a job from its one word.
func askInput(name, word string) ([]byte, error) {
	field := map[string]string{job.ReleaseNotes: "repo", job.CheckPR: "link"}[name]
	if field == "" {
		return nil, fmt.Errorf("there is no job %q", name)
	}
	return json.Marshal(map[string]string{field: word})
}

// terminal is the one of the owner, and not stdin and stdout: those can be a file or a
// log, and a link is a secret.
type terminal struct {
	*os.File
	lines chan string
}

func openTerminal() (*terminal, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("this shows secrets and asks you, so it needs a terminal: %w", err)
	}
	t := &terminal{f, make(chan string)}
	go func() {
		defer close(t.lines)
		for r := bufio.NewReader(f); ; {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			t.lines <- strings.TrimSpace(line)
		}
	}()
	return t, nil
}

func (t *terminal) Show(text string) error {
	_, err := t.WriteString(text)
	return err
}

func (t *terminal) Ask(ctx context.Context, question string) (string, error) {
	// What was written before the question is no answer to it.
	for early := true; early; {
		select {
		case _, early = <-t.lines:
		default:
			early = false
		}
	}
	if err := t.Show(question); err != nil {
		return "", err
	}
	select {
	case line, ok := <-t.lines:
		if !ok {
			return "", errors.New("the terminal was closed")
		}
		return line, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
