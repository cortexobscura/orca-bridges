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
	"runtime/debug"
	"slices"
	"syscall"

	"github.com/cortexobscura/orca-bridges/core/logfile"
	"github.com/cortexobscura/orca-bridges/deltachat/internal/bridge"
	"github.com/cortexobscura/orca-bridges/deltachat/internal/service"
)

const usage = `usage:
  kali-delta setup     [-dir folder]   download core and make the account of the bot
  kali-delta pair      [-dir folder]   show an invite link and a code, and wait for the owner
  kali-delta run       [-dir folder]   connect the owner with the Orca bot, until ctrl-c
  kali-delta status    [-dir folder]   say what is there and what runs; exit code 1 when
                                       something is missing or no bridge runs
  kali-delta install   [-dir folder]   run it as a service, at each login and now
  kali-delta uninstall [-dir folder]   end that
  kali-delta stop      [-dir folder]   stop the bridge until the next login or start
  kali-delta start     [-dir folder]   start the service again after a stop
  kali-delta plist     [-dir folder]   print the file for launchd or systemd, and change nothing
the folder must have a config.json, see README.md. the default is ~/.config/kali-delta`

var (
	errNotReady = errors.New("not ready")
	commands    = []string{"setup", "pair", "run", "status", "install", "uninstall", "stop", "start", "plist", "service"}
)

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
	if len(args) == 0 || !slices.Contains(commands, args[0]) {
		return errors.New(usage)
	}
	name := args[0]
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	dir := flags.String("dir", "", "")
	logPath := new(string)
	if name == "service" {
		logPath = flags.String("log", "", "")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() > 0 || name == "service" && *logPath == "" {
		return errors.New(usage)
	}
	if *dir == "" {
		usual, err := service.DefaultDir()
		if err != nil {
			return err
		}
		*dir = usual
	}
	path, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	s, err := service.New(path, out)
	if err != nil {
		return err
	}
	// These work with a config.json that has an error, so that a wrong edit cannot
	// keep a bridge running.
	switch name {
	case "install":
		return s.Install()
	case "uninstall":
		return s.Uninstall()
	case "start":
		return s.Start()
	case "stop":
		return s.Stop()
	case "status":
		return status(ctx, path, s, out)
	case "plist":
		b, err := s.Render()
		if err == nil {
			_, err = out.Write(b)
		}
		return err
	case "service":
		return serve(ctx, path, *logPath)
	}
	f, err := bridge.Open(path)
	if err != nil {
		return err
	}
	switch name {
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
	}
	return f.Run(ctx, slog.New(slog.NewTextHandler(os.Stderr, nil)))
}

// status prints all that can be known. An error in the folder comes at the end.
func status(ctx context.Context, dir string, s *service.Service, out io.Writer) error {
	ready := false
	f, folderErr := bridge.Open(dir)
	if folderErr == nil {
		ready, folderErr = f.Status(ctx, out)
	}
	running, err := s.Status()
	if err = errors.Join(folderErr, err); err == nil && !(ready && running) {
		err = errNotReady
	}
	return err
}

// serve is run for launchd and systemd, with a log file. No error means a clean
// end, after which they do not start it again.
func serve(ctx context.Context, dir, logPath string) error {
	file, err := logfile.Open(logPath)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	log := slog.New(slog.NewTextHandler(file, nil))
	if crash, err := logfile.OpenCrash(logPath + ".crash"); err != nil {
		log.Warn("no file for a crash report", "error", err)
	} else {
		if err = debug.SetCrashOutput(crash, debug.CrashOptions{}); err != nil {
			log.Warn("no crash report", "error", err)
		}
		_ = crash.Close() // SetCrashOutput keeps its own copy.
	}
	f, err := bridge.Open(dir)
	if err == nil {
		err = f.Run(ctx, log)
	}
	switch {
	case err == nil:
		log.Info("bridge stopped")
	case errors.As(err, new(bridge.Stop)):
		log.Error("bridge stopped until you repair this and run kali-delta start", "error", err)
		return nil
	default:
		log.Error("bridge ended. the service starts it again", "error", err)
	}
	return err
}
