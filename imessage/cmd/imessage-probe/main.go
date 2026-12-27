// Command imessage-probe tests if Messages on a Mac can carry a talk between one
// person and a bot. It has no Orca bot.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb"
	"github.com/cortexobscura/orca-bridges/imessage/internal/messages"
	"github.com/cortexobscura/orca-bridges/imessage/internal/probe"
)

// build is a number that make puts in, so that a second build is another program.
var build = "0"

const usage = `usage:
  imessage-probe check
      says which permission is missing, which accounts messages has, and which
      services the messages in the database have. it shows no text. macos can
      ask for the permission to control messages here
  imessage-probe pair -dir folder -owner address -bot address
      shows a code that the owner sends to the bot from the phone in 10 minutes,
      and asks at the computer if this is right
  imessage-probe echo -dir folder
      answers each message of the paired owner with a numbered, fixed text, until
      ctrl-c
  imessage-probe mark -dir folder state [number]
      notes the state of the computer from now on, and how many messages the
      owner will send in it. the states are:
      ` + "STATES" + `
  imessage-probe report -dir folder
      counts for each state what arrived, was sent, delivered, lost and late
  imessage-probe install -dir folder
      lets launchd run echo in the session of this user, also after a login
  imessage-probe uninstall
      stops that and removes it. the folder and the log stay

the folder has the addresses, times and numbers of the messages, and no text.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "imessage-probe:", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	syscall.Umask(0o077)
	commands := map[string]func(context.Context, []string, io.Reader, io.Writer) error{
		"check": check, "pair": pair, "echo": echo, "mark": mark, "report": report,
		"install": install, "uninstall": uninstall, "service": runService,
	}
	if len(args) == 0 || commands[args[0]] == nil {
		return errors.New("name a command\n" + strings.Replace(usage, "STATES", strings.Join(probe.States, ", "), 1))
	}
	return commands[args[0]](ctx, args[1:], in, out)
}

// Only a test has other programs and another database than these.
var (
	sqlite    = chatdb.Program
	osascript = messages.Program
	database  = func() (string, error) {
		home, err := os.UserHomeDir()
		return filepath.Join(home, "Library", "Messages", "chat.db"), err
	}
)

func reader() (chatdb.Reader, error) {
	path, err := database()
	return chatdb.Reader{Path: path, Sqlite: sqlite}, err
}

// The first call can wait for a person who must click.
func app() messages.App { return messages.App{Osascript: osascript, Patience: time.Minute} }

// folder reads the flag -dir and leaves other arguments to more.
func folder(name string, args []string, more func(*flag.FlagSet), rest int) (dir string, left []string, err error) {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&dir, "dir", "", "")
	if more != nil {
		more(f)
	}
	if err = f.Parse(args); err != nil {
		return "", nil, fmt.Errorf("%s: %w", name, err)
	}
	if dir == "" {
		return "", nil, fmt.Errorf("%s needs -dir with a folder", name)
	}
	if f.NArg() > rest {
		return "", nil, fmt.Errorf("%s does not know %q", name, f.Arg(rest))
	}
	dir, err = filepath.Abs(dir)
	return dir, f.Args(), err
}

func check(ctx context.Context, args []string, _ io.Reader, out io.Writer) error {
	if len(args) > 0 {
		return errors.New("check takes no arguments")
	}
	say := func(name, format string, a ...any) {
		_, _ = fmt.Fprintf(out, "%-10s %s\n", name+":", fmt.Sprintf(format, a...))
	}
	db, err := reader()
	if err != nil {
		return err
	}
	bad := false
	info, err := db.Check(ctx)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		say("database", "MISSING. open messages and sign in first")
	case err != nil:
		say("database", "NOT OK: %v", err)
	default:
		say("database", "can be read, and has the known columns. version %q, %d rows so far", info.Client, info.High)
		var list []string
		for _, s := range slices.Sorted(maps.Keys(info.Services)) {
			list = append(list, fmt.Sprintf("%s %d", strconv.QuoteToASCII(s), info.Services[s]))
		}
		say("services", "%s", strings.Join(append(list, "")[:max(1, len(list))], ", "))
	}
	bad = err != nil
	accounts, err := app().Accounts(ctx)
	if err != nil {
		say("control", "NOT OK: %v", err)
		bad = true
	} else {
		say("control", "messages can be controlled")
	}
	good := false
	for _, a := range accounts {
		state := "off"
		if a.On {
			state = "on"
		}
		if !a.Connected {
			state += ", not connected"
		}
		good = good || a.Service == "iMessage" && a.On && a.Connected
		say("account", "%s, %s, %s", a.Service, state, strconv.QuoteToGraphic(a.Name))
	}
	if err == nil && !good {
		say("account", "NOT OK: there is no iMessage account that is on and connected")
		bad = true
	}
	_, _ = fmt.Fprintln(out, "\nmacos gives these permissions to the program that started this one, such as the terminal.\n"+
		"for the bot of launchd, look into its log")
	if bad {
		return errors.New("something is missing")
	}
	return nil
}

func pair(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	p := probe.Pairer{In: in, Out: out, Poll: time.Second, Now: time.Now}
	var err error
	p.Dir, _, err = folder("pair", args, func(f *flag.FlagSet) {
		f.StringVar(&p.Owner, "owner", "", "")
		f.StringVar(&p.Bot, "bot", "", "")
	}, 0)
	if err != nil {
		return err
	}
	if p.Owner == "" || p.Bot == "" {
		return errors.New("pair needs -owner and -bot, each with an address")
	}
	if p.DB, err = reader(); err != nil {
		return err
	}
	return p.Run(ctx)
}

func echo(ctx context.Context, args []string, _ io.Reader, out io.Writer) error {
	dir, _, err := folder("echo", args, nil, 0)
	if err != nil {
		return err
	}
	return listen(ctx, dir, out)
}

func listen(ctx context.Context, dir string, out io.Writer) error {
	db, err := reader()
	if err != nil {
		return err
	}
	b := probe.Bot{Dir: dir, DB: db, App: app(), Log: slog.New(slog.NewTextHandler(out, nil)),
		Poll: 2 * time.Second, Retry: 10 * time.Second, Now: time.Now, Step: func(string) {}}
	b.Log.Info("imessage-probe", "build", build)
	return b.Run(ctx)
}

func mark(_ context.Context, args []string, _ io.Reader, out io.Writer) error {
	dir, left, err := folder("mark", args, nil, 2)
	if err != nil {
		return err
	}
	if len(left) == 0 {
		return errors.New("mark needs a state: " + strings.Join(probe.States, ", "))
	}
	expect := 0
	if len(left) == 2 {
		if expect, err = strconv.Atoi(left[1]); err != nil {
			return errors.New("the number of messages is not a number")
		}
	}
	if err = probe.Mark(dir, left[0], expect, time.Now()); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "from now on: %s, %d messages\n", left[0], expect)
	return nil
}

func report(_ context.Context, args []string, _ io.Reader, out io.Writer) error {
	dir, _, err := folder("report", args, nil, 0)
	if err != nil {
		return err
	}
	return probe.Report(dir, out, time.Now())
}
