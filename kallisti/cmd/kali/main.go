// Command kali passes questions from a Kallisti channel to an Orca bot.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/cortexobscura/kali/internal/bridge"
)

func run(args []string) error {
	fs := flag.NewFlagSet("kali", flag.ContinueOnError)
	path := fs.String("config", "", "path of the configuration file")
	check := fs.Bool("check-config", false, "check the configuration offline, then stop")
	dry := fs.Bool("dry-run", false, "read the channel and orca, but post nothing and send nothing to the bot")
	verbose := fs.Bool("v", false, "also log dropped messages, by id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" || fs.NArg() != 0 {
		return errors.New("usage: kali -config <file> [-check-config | -dry-run] [-v]")
	}
	c, err := bridge.LoadConfig(*path)
	if err != nil {
		return err
	}
	if err = bridge.CheckOffline(c); err != nil {
		return err
	}
	if *check {
		fmt.Println("configuration ok")
		return nil
	}
	token, err := bridge.ReadToken(c.TokenFile)
	if err != nil {
		return err
	}
	level := slog.LevelInfo
	if *verbose || *dry {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	b, err := bridge.New(c, token, log, *dry)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return b.Run(ctx)
}

func main() {
	if err := run(os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "kali:", err)
		os.Exit(1)
	}
}
