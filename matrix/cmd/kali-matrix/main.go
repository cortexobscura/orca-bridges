// Command kali-matrix connects one person on Matrix with one Orca bot.
package main

import (
	"bufio"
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
	"github.com/cortexobscura/orca-bridges/matrix/internal/bridge"
	"github.com/cortexobscura/orca-bridges/matrix/internal/service"
)

const usage = `usage:
  kali-matrix setup     [-dir folder] [-password-file file]
                                       log the bot in and make its keys. it asks for the
                                       password of the bot account when it needs it, or
                                       reads it from a file with mode 600
  kali-matrix pair      [-dir folder]  wait for a chat with the owner, and pair the bot with
                                       the master key that the owner pastes, and a word that
                                       the owner writes into the room
  kali-matrix run       [-dir folder]  connect the owner with the Orca bot, until ctrl-c
  kali-matrix status    [-dir folder]  say what is there and what runs; exit code 1 when
                                       something is missing or wrong, or no bridge runs
  kali-matrix install   [-dir folder]  run it as a service, at each login and now
  kali-matrix uninstall [-dir folder]  end that
  kali-matrix stop      [-dir folder]  stop the bridge until the next login or start
  kali-matrix start     [-dir folder]  start the service again after a stop
  kali-matrix restart   [-dir folder]  stop the service and start it again
  kali-matrix plist     [-dir folder]  print the file for launchd or systemd, and change
                                       nothing
the folder must have a config.json, see README.md. the default is ~/.config/kali-matrix`

var (
	errNotReady = errors.New("not ready")
	commands    = []string{"setup", "pair", "run", "status", "install", "uninstall", "stop", "start", "restart", "plist", "service"}
)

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
	if len(args) == 0 || !slices.Contains(commands, args[0]) {
		return errors.New(usage)
	}
	name := args[0]
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("dir", "", "")
	passwordFile, logPath := new(string), new(string)
	switch name {
	case "setup":
		passwordFile = flags.String("password-file", "", "")
	case "service":
		logPath = flags.String("log", "", "")
	}
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() > 0 {
		return errors.New(usage) // the error could repeat a password that somebody wrote there
	}
	if name == "service" && *logPath == "" {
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
	case "restart":
		return s.Restart()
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
	return f.Run(ctx, slog.New(slog.NewTextHandler(os.Stderr, nil)))
}

// status prints all that can be known. An error in the folder comes at the end.
func status(ctx context.Context, dir string, s *service.Service, out io.Writer) error {
	ready := false
	f, folderErr := bridge.Open(dir, bridge.Options{})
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
	f, err := bridge.Open(dir, bridge.Options{})
	if err == nil {
		err = f.Run(ctx, log)
	}
	switch {
	case err == nil:
		log.Info("bridge stopped")
	case errors.As(err, new(bridge.Stop)):
		log.Error("bridge stopped until you repair this and run kali-matrix start", "error", bridge.Reason(err))
		return nil
	default:
		log.Error("bridge ended. the service starts it again", "error", bridge.Reason(err))
	}
	return err
}
