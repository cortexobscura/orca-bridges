// Command fedi-probe finds out what a real server does for a bot that answers direct
// posts on the fediverse. It has no Orca bot and no service.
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
  fedi-probe live -config file [-only text]
      checks the proofs of docs/facts.md with the throwaway accounts of two
      servers. it starts no server, and refuses a network that has a way out:
      use lab/live.sh. -only runs the proofs whose name starts with this text.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "fedi-probe:", err)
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
	config := flags.String("config", "", "")
	only := flags.String("only", "", "")
	if err := flags.Parse(args[1:]); err != nil {
		return fmt.Errorf("%w\n%s", err, usage)
	}
	if flags.NArg() > 0 || *config == "" {
		return errors.New("live needs -config and no other argument\n" + usage)
	}
	return live(ctx, out, *config, *only)
}
