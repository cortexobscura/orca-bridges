// Command kali-fedi passes direct posts of the fediverse to an Orca bot.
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
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/cortexobscura/orca-bridges/core/logfile"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/bridge"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/service"
)

const usage = `usage:
  kali-fedi -config <file> [-check-config] [-v]   run here, or only check the configuration
  kali-fedi install   [-config <file>]   start at login, and now
  kali-fedi uninstall                    end that
  kali-fedi start                        start it again after a stop
  kali-fedi stop      [-config <file>]   stop the bridge until the next login or start
  kali-fedi status    [-config <file>]   say what runs; exit code 1 when no bridge does
  kali-fedi resume    [-config <file>]   let the bridge start again after a wrong answer stopped it
  kali-fedi plist     [-config <file>]   print the launchd file and change nothing
install, uninstall, start and plist need launchd, so they work only on macos.
the default configuration of these commands is ~/.config/kali-fedi/config.json`

var errNotRunning = errors.New("no bridge is running")

func main() {
	err := run(os.Args[1:], os.Stdout)
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return
	}
	if !errors.Is(err, errNotRunning) {
		fmt.Fprintln(os.Stderr, "kali-fedi:", err)
	}
	os.Exit(1)
}

func run(args []string, out io.Writer) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return command(args[0], args[1:], out)
	}
	fs := flag.NewFlagSet("kali-fedi", flag.ContinueOnError)
	path := fs.String("config", "", "path of the configuration file")
	check := fs.Bool("check-config", false, "check the configuration offline, then stop")
	verbose := fs.Bool("v", false, "also log details, with no text of posts")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" || fs.NArg() != 0 {
		return errors.New(usage)
	}
	if *check {
		c, err := bridge.LoadConfig(*path)
		if err != nil {
			return err
		}
		if _, err = bridge.CheckOffline(c); err == nil {
			_, err = fmt.Fprintln(out, "configuration ok")
		}
		return err
	}
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	return serve(*path, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
}

// serve runs the bridge until a signal or an error.
func serve(path string, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c, err := bridge.LoadConfig(path)
	if err != nil {
		return err
	}
	secrets, err := bridge.CheckOffline(c)
	if err != nil {
		return err
	}
	return bridge.New(c, secrets, log).Run(ctx)
}

func command(name string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("kali-fedi "+name, flag.ContinueOnError)
	config := fs.String("config", "", "path of the configuration file")
	logPath := fs.String("log", "", "path of the log file, only for kali-fedi service")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || (name == "service") != (*logPath != "") {
		return errors.New(usage)
	}
	a, err := service.New(*config, out)
	if err != nil {
		return err
	}
	switch name {
	case "service":
		return serveForLaunchd(a.Config, *logPath)
	case "install":
		return a.Install()
	case "uninstall":
		return a.Uninstall()
	case "start":
		return a.Start()
	case "stop":
		return a.Stop()
	case "status":
		running, err := a.Status()
		if err == nil && !running {
			err = errNotRunning
		}
		return err
	case "resume":
		return a.Resume()
	case "plist":
		b, err := a.Render()
		if err == nil {
			_, err = out.Write(b)
		}
		return err
	}
	return errors.New(usage)
}

// serveForLaunchd runs the bridge as launchd starts it. No error means a clean end,
// after which launchd does not start it again.
func serveForLaunchd(config, logPath string) error {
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
	err = serve(config, log)
	switch {
	case err == nil:
		log.Info("bridge stopped")
	case errors.As(err, new(bridge.Stop)):
		log.Error("bridge stopped until its owner repairs this and starts it", "error", err)
		return nil
	default:
		log.Error("bridge ended; launchd starts it again", "error", err)
	}
	return err
}
