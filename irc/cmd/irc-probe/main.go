// Command irc-probe finds out what a real ergo does for a bot that takes orders
// over IRC. It has no Orca bot and no service.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

const usage = `usage:
  irc-probe live -ergo path [-only text]
      starts this ergo on free ports of 127.0.0.1, in a new temporary folder,
      with a certificate that it makes and pins. it checks the proofs of
      docs/facts.md there with throwaway accounts, and removes all.
      -only runs the proofs whose name starts with this text.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "irc-probe:", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	syscall.Umask(0o077)
	if len(args) == 0 || args[0] != "live" {
		return errors.New("name a command\n" + usage)
	}
	flags := flag.NewFlagSet("live", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	ergo := flags.String("ergo", "", "")
	only := flags.String("only", "", "")
	if err := flags.Parse(args[1:]); err != nil {
		return fmt.Errorf("%w\n%s", err, usage)
	}
	if flags.NArg() > 0 || *ergo == "" {
		return errors.New("live needs -ergo and no other argument\n" + usage)
	}
	return live(ctx, out, *ergo, *only)
}
