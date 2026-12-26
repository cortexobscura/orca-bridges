// Command kali-delta connects one person in Delta Chat with one Orca bot.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/cortexobscura/kali-delta/internal/bridge"
)

const usage = `usage:
  kali-delta setup  [-dir folder]   download core and make the account of the bot
  kali-delta pair   [-dir folder]   show an invite link and a code, and wait for the owner
  kali-delta run    [-dir folder]   connect the owner with the Orca bot, until ctrl-c
  kali-delta status [-dir folder]   say what is there; exit code 1 when something is missing
the folder must have a config.json, see README.md. the default is ~/.config/kali-delta`

var errNotReady = errors.New("not ready")

func main() {
	// A closed terminal ends a pairing too, and then the invite is withdrawn.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "kali-delta:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || !slices.Contains([]string{"setup", "pair", "run", "status"}, args[0]) {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	dir := flags.String("dir", "", "")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return errors.New(usage)
	}
	if *dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		*dir = filepath.Join(home, ".config", "kali-delta")
	}
	path, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	f, err := bridge.Open(path)
	if err != nil {
		return err
	}
	switch args[0] {
	case "setup":
		return f.Setup(ctx, out)
	case "pair":
		// Not stdout: that can be a file or a log.
		terminal, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
		if err != nil {
			return fmt.Errorf("pair shows secrets, so it needs a terminal: %w", err)
		}
		defer func() { _ = terminal.Close() }()
		return f.Pair(ctx, terminal, out)
	case "run":
		return f.Run(ctx, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	}
	ready, err := f.Status(ctx, out)
	if err == nil && !ready {
		err = errNotReady
	}
	return err
}
