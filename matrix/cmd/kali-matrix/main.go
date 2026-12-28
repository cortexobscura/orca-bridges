// Command kali-matrix connects one person on Matrix with one Orca bot. It can
// set the bot up and pair it. The bridge itself is not there yet.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/cortexobscura/orca-bridges/matrix/internal/bridge"
)

const usage = `usage:
  kali-matrix setup  [-dir folder] [-password-file file]
                                    log the bot in and make its keys. it asks for the
                                    password of the bot account when it needs it, or
                                    reads it from a file with mode 600
  kali-matrix pair   [-dir folder]  wait for a chat with the owner, and pair the bot with
                                    the master key that the owner pastes, and a word that
                                    the owner writes into the room
  kali-matrix status [-dir folder]  say what is there; exit code 1 when something of the
                                    setup or the pairing is missing or wrong
the folder must have a config.json, see README.md. the default is ~/.config/kali-matrix
there is no bridge yet: these commands prepare it.`

var errNotReady = errors.New("not ready")

func main() {
	// A closed terminal and ctrl-\ end a pairing too, and then the bot leaves the
	// room, and the terminal shows again what is typed.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "kali-matrix:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	name := args[0]
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("dir", "", "")
	passwordFile := new(string)
	switch name {
	case "setup":
		passwordFile = flags.String("password-file", "", "")
	case "pair", "status":
	default:
		return errors.New(usage)
	}
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() > 0 {
		return errors.New(usage) // the error could repeat a password that somebody wrote there
	}
	if *dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		*dir = filepath.Join(home, ".config", "kali-matrix")
	}
	path, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	f, err := bridge.Open(path, bridge.Options{})
	if err != nil {
		return err
	}
	switch name {
	case "setup":
		return f.Setup(ctx, func(ctx context.Context) (string, error) {
			if *passwordFile != "" {
				return bridge.ReadPassword(*passwordFile)
			}
			return askPassword(ctx)
		}, out)
	case "pair":
		terminal, err := openTerminal()
		if err != nil {
			return err
		}
		defer func() { _ = terminal.Close() }()
		in := bufio.NewReader(terminal)
		return f.Pair(ctx, func(ctx context.Context) (string, error) {
			return wait(ctx, func() (string, error) { return in.ReadString('\n') })
		}, terminal)
	}
	ready, err := f.Status(ctx, out)
	if err == nil && !ready {
		err = errNotReady
	}
	return err
}
