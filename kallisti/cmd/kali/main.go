// Command kali passes questions from a Kallisti channel to an Orca bot.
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
	"strings"
	"syscall"

	"github.com/cortexobscura/orca-bridges/core/logfile"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/bridge"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/service"
)

const usage = `usage:
  kali setup     [-config <file>] [-server <address>] [-token-file <file>] [-orca-bin <file>]
                                    find the channel, the bot and the owner, and write
                                    the configuration
  kali -config <file> [-check-config | -dry-run] [-v]   run here
  kali install   [-config <file>]   start at login, and now
  kali uninstall                    end that
  kali start                        start it again after a stop
  kali stop      [-config <file>]   stop the bridge until the next login or start
  kali status    [-config <file>]   say what runs; exit code 1 when no bridge does
  kali plist     [-config <file>]   print the launchd file and change nothing
  kali post      [-config <file>] [-file <text file>]
                                    post a text in the channel, through the running bridge;
                                    without -file it reads the text from stdin
install, uninstall, start and plist need launchd, so they work only on macos.
the default configuration of these commands is ~/.config/kali/config.json`

var errNotRunning = errors.New("no bridge is running")

func run(args []string) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return command(args[0], args[1:], os.Stdout)
	}
	fs := flag.NewFlagSet("kali", flag.ContinueOnError)
	path := fs.String("config", "", "path of the configuration file")
	check := fs.Bool("check-config", false, "check the configuration offline, then stop")
	dry := fs.Bool("dry-run", false, "read the channel and orca, but post nothing and send nothing to the bot")
	verbose := fs.Bool("v", false, "also log dropped messages, by id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" || fs.NArg() != 0 {
		return errors.New(usage)
	}
	if *check {
		c, err := bridge.LoadConfig(*path)
		if err == nil {
			err = bridge.CheckOffline(c)
		}
		if err == nil {
			fmt.Println("configuration ok")
		}
		return err
	}
	level := slog.LevelInfo
	if *verbose || *dry {
		level = slog.LevelDebug
	}
	return serve(*path, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})), *dry, false)
}

// serve runs the bridge until a signal or an error.
func serve(path string, log *slog.Logger, dry, asService bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c, err := bridge.LoadConfig(path)
	if err != nil {
		return err
	}
	if err = bridge.CheckOffline(c); err != nil {
		return err
	}
	token, err := bridge.ReadToken(c.TokenFile)
	if err != nil {
		return err
	}
	b, err := bridge.New(c, token, log, dry)
	if err != nil {
		return err
	}
	b.Service = asService
	if b.PostCommand, err = postCommand(path); err != nil {
		return err
	}
	return b.Run(ctx)
}

// postCommand is the line that runs kali post for this configuration, from any
// folder.
func postCommand(config string) (string, error) {
	bin, err := os.Executable()
	if err != nil {
		return "", err
	}
	if config, err = filepath.Abs(config); err != nil {
		return "", err
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	return quote(bin) + " post -config " + quote(config), nil
}

// post gives a text from a file, or from in, to the running bridge.
func post(config, file string, in io.Reader, out io.Writer) error {
	c, err := bridge.LoadConfig(config)
	if err != nil {
		return err
	}
	if file != "" {
		// #nosec G304 G703 -- the caller names the file, with the caller's own rights.
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	// The bridge refuses a text of this size, so a cut one is never posted.
	text, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil {
		return err
	}
	r, err := bridge.Post(c, string(text))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "posted, message ids %v\n", r.Messages)
	return err
}

func command(name string, args []string, out io.Writer) error {
	if name == "setup" {
		return makeConfig(args)
	}
	fs := flag.NewFlagSet("kali "+name, flag.ContinueOnError)
	config := fs.String("config", "", "path of the configuration file")
	logPath := fs.String("log", "", "path of the log file, only for kali service")
	file := new(string)
	if name == "post" {
		file = fs.String("file", "", "path of the text file; without it, the text comes from stdin")
	}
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
	case "post":
		return post(a.Config, *file, os.Stdin, out)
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
	case "plist":
		b, err := a.Render()
		if err == nil {
			_, err = out.Write(b)
		}
		return err
	}
	return errors.New(usage)
}

// serveForLaunchd runs the bridge as launchd starts it. No error means a clean
// end, after which launchd does not start it again.
func serveForLaunchd(config, logPath string) error {
	// Nothing should set these for launchd. They would carry the identity of
	// another Orca session.
	for _, v := range os.Environ() {
		if name, _, _ := strings.Cut(v, "="); strings.HasPrefix(name, "ORCA_") {
			if err := os.Unsetenv(name); err != nil {
				return err
			}
		}
	}
	file, err := logfile.Open(logPath)
	if err != nil {
		return err
	}
	defer file.Close()
	log := slog.New(slog.NewTextHandler(file, nil))
	if crash, err := logfile.OpenCrash(logPath + ".crash"); err != nil {
		log.Warn("no file for a crash report", "error", err)
	} else {
		if err = debug.SetCrashOutput(crash, debug.CrashOptions{}); err != nil {
			log.Warn("no crash report", "error", err)
		}
		_ = crash.Close() // SetCrashOutput keeps its own copy.
	}
	err = serve(config, log, false, true)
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

func main() {
	err := run(os.Args[1:])
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return
	}
	if !errors.Is(err, errNotRunning) {
		fmt.Fprintln(os.Stderr, "kali:", err)
	}
	os.Exit(1)
}
