package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/service"
	firstrun "github.com/cortexobscura/orca-bridges/kallisti/internal/setup"
)

// makeConfig is kali setup.
func makeConfig(args []string) error {
	fs := flag.NewFlagSet("kali setup", flag.ContinueOnError)
	config := fs.String("config", "", "path of the configuration file to write")
	server := fs.String("server", "", "address of the server; without it, setup asks")
	tokenFile := fs.String("token-file", "", "path of the file with the access token, never the token; without it, setup asks")
	bin := fs.String("orca-bin", "", "absolute path of the orca cli, when setup does not find it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(usage)
	}
	program := orca.DefaultBin()
	if *bin != "" {
		if program = *bin; !filepath.IsAbs(program) {
			return errors.New("-orca-bin must be an absolute path")
		}
	}
	if program == "" {
		return errors.New("PATH has no orca-ide or orca; name the orca cli with -orca-bin")
	}
	// Not stdin: a person must answer, and not a program with a pipe.
	terminal, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("setup asks a person, so it needs a terminal: %w", err)
	}
	defer terminal.Close()
	a, err := service.New(*config, terminal)
	if err != nil {
		return err
	}
	s := firstrun.Setup{
		Config: a.Config, Server: *server, TokenFile: *tokenFile, OrcaBin: *bin,
		In: terminal, Out: terminal, Flush: func() error { return flushInput(terminal) }, Orca: orca.New(program),
		Dial: func(server, token string) (firstrun.Server, error) { return kallisti.New(server, token) },
	}
	if a.Control != "" {
		s.Install = a.Install
		_, err = os.Lstat(a.File)
		s.Installed = err == nil
	}
	// A closed terminal ends the setup too.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return s.Run(ctx)
}

// control runs one call with the number of an open file.
func control(f *os.File, call func(fd uintptr) syscall.Errno) error {
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var failed syscall.Errno
	if err = c.Control(func(fd uintptr) { failed = call(fd) }); err != nil {
		return err
	}
	if failed != 0 {
		return failed
	}
	return nil
}
