// Command delta-probe proves the way from Delta Chat to a bot and back, with
// test accounts only. It has no Orca bot, no service and no state file.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const usage = `usage:
  delta-probe echo [-core file] [-dir folder] [-relay host]
      starts a test bot, prints an invite link and a code that are good for 10
      minutes, and then answers the person who sent the code, until ctrl-c
  delta-probe live [-core file] [-dir folder] [-relay host]
      checks milestone 1 of docs/plan.md between three test accounts
  delta-probe control [-core file] [-dir folder] [-relay host]
      sends one message between two of these accounts, to see if the relay works
  delta-probe fetch [-dir folder]
      downloads the pinned core, if it is not there, and prints its path
  delta-probe peer
      prints the commands of the probe for a bridge between two bots

-core is the pinned deltachat-rpc-server. without it, the probe downloads it.
-dir is the folder for the test accounts. without it, the probe makes a new one,
and new accounts. the folder has private keys: delete it when you are done.
-relay is the host name of the relay for new test accounts. without it, it is the
variable TEST_RELAY, or cm.dctui.me.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "delta-probe:", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "peer" {
		return peer(ctx, args[1:])
	}
	commands := map[string]func(context.Context, settings) error{
		"echo": echo, "live": live, "control": control, "fetch": fetch,
	}
	if len(args) == 0 || commands[args[0]] == nil {
		return errors.New("name a command\n" + usage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	binary := flags.String("core", "", "")
	dir := flags.String("dir", "", "")
	relay := flags.String("relay", cmp.Or(os.Getenv("TEST_RELAY"), "cm.dctui.me"), "")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return errors.New("too many arguments\n" + usage)
	}

	syscall.Umask(0o077)
	var err error
	if *dir == "" {
		*dir, err = os.MkdirTemp("", "delta-probe-")
	} else if *dir, err = filepath.Abs(*dir); err == nil {
		err = os.MkdirAll(*dir, 0o700) // #nosec G703 -- the operator names the folder
	}
	if err != nil {
		return err
	}
	if args[0] != "fetch" {
		fmt.Println("folder of the test accounts:", *dir)
	}
	if *binary == "" && args[0] != "fetch" {
		fmt.Println("downloading the pinned core")
		if *binary, err = deltachat.Fetch(ctx, *dir); err != nil {
			return err
		}
	}
	return commands[args[0]](ctx, settings{*binary, *dir, *relay})
}

func fetch(ctx context.Context, s settings) error {
	path, err := deltachat.Fetch(ctx, s.dir)
	if err == nil {
		fmt.Println(path)
	}
	return err
}
