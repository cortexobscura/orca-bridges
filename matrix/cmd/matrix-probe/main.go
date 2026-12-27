// Command matrix-probe proves the way from Matrix to a bot and back. It has no
// Orca bot and no service.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix/matrixtest"
)

const usage = `usage:
  matrix-probe live [-runs n] [-only text] [-image name]
      starts tuwunel in a container that only this computer can reach, checks
      the proofs of docs/facts.md there with throwaway accounts, and removes it.
      -runs is how often each kill is repeated, 3 without it. -only runs the
      proofs whose name starts with this text. -image takes another image of
      tuwunel than the pinned one, such as
      ghcr.io/matrix-construct/tuwunel:latest
  matrix-probe pair -homeserver url -bot id -owner id -password-file file -dir folder
      logs the bot in, waits for a chat with the owner, and pairs the two with
      the master key that the owner pastes from a real client
  matrix-probe echo -dir folder
      answers each message of the paired owner, and prints why another one is
      refused, until ctrl-c

the password file has the password of the bot account, with mode 600.
the folder has private keys and the access token. only one program may use it.
to be done with a bot, log out its device in a client, then delete the folder.
`

func main() {
	matrixtest.Child()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "matrix-probe:", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	syscall.Umask(0o077)
	commands := map[string]func(context.Context, []string, io.Reader, io.Writer) error{"live": live, "pair": pair, "echo": echo}
	if len(args) == 0 || commands[args[0]] == nil {
		return errors.New("name a command\n" + usage)
	}
	return commands[args[0]](ctx, args[1:], in, out)
}
