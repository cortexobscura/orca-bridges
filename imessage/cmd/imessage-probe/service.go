package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"unicode"

	"github.com/cortexobscura/orca-bridges/core/logfile"
	"github.com/cortexobscura/orca-bridges/core/service"
	"github.com/cortexobscura/orca-bridges/imessage/internal/probe"
)

const name = "imessage-probe"

// newService returns the one service of this user. It is only for the test, so it
// has one name for all folders, and uninstall needs none.
var newService = func(out io.Writer) (*service.Service, error) {
	return service.New(service.Program{
		Name:      name,
		Option:    "-dir",
		NoControl: "this command needs launchd, which only macos has",
		StillOn:   "timeout: the service is still on",
	}, name, out)
}

func install(_ context.Context, args []string, _ io.Reader, out io.Writer) error {
	dir, _, err := folder("install", args, nil, 0)
	if err != nil {
		return err
	}
	s, err := newService(out)
	if err != nil {
		return err
	}
	if err = s.NeedControl(); err != nil {
		return err
	}
	if strings.Contains(s.Bin, "go-build") {
		return errors.New("build the program first. go run makes only a temporary one")
	}
	for _, path := range []string{s.Bin, dir, s.Log} {
		if strings.ContainsFunc(path, unicode.IsControl) {
			return fmt.Errorf("the path %q has a character that the file for launchd cannot have", path)
		}
	}
	if err = probe.Ready(dir); err != nil {
		return err
	}
	b, err := s.Render(dir)
	if err != nil {
		return err
	}
	if err = s.Replace(b); err != nil {
		return err
	}
	err = s.Until(s.StartWait, "launchd did not start the program. see "+s.Log, func() (bool, error) {
		_, pid := s.Look()
		return pid != 0, nil
	})
	if err != nil {
		return err
	}
	s.Say("installed and started: %s\nlog: %s\nto remove it: imessage-probe uninstall", s.File, s.Log)
	return nil
}

func uninstall(_ context.Context, args []string, _ io.Reader, out io.Writer) error {
	if len(args) > 0 {
		return errors.New("uninstall takes no arguments")
	}
	s, err := newService(out)
	if err != nil {
		return err
	}
	if err = s.NeedControl(); err != nil {
		return err
	}
	if err = s.Unload(); err != nil {
		return err
	}
	if err = s.Remove(); err != nil {
		return err
	}
	s.Say("uninstalled. the folder and the log are still there: %s", s.Log)
	return nil
}

// runService is what launchd starts. It has no terminal, so all goes to the log.
func runService(ctx context.Context, args []string, _ io.Reader, _ io.Writer) error {
	path := ""
	dir, _, err := folder("service", args, func(f *flag.FlagSet) { f.StringVar(&path, "log", "", "") }, 0)
	if err != nil {
		return err
	}
	if path == "" {
		return errors.New("service needs -log")
	}
	l, err := logfile.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	if err = listen(ctx, dir, l); err != nil {
		slog.New(slog.NewTextHandler(l, nil)).Error("the bot ended", "reason", err)
		if probe.Final(err) {
			// A clean end, so that launchd does not start it again and again.
			return nil
		}
	}
	return err
}
