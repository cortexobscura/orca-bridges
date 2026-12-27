package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"unsafe"

	"github.com/cortexobscura/orca-bridges/matrix/internal/bridge"
)

// openTerminal is not stdin: a person must answer, and not a program with a pipe.
func openTerminal() (*os.File, error) {
	terminal, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("a person must answer here, so it needs a terminal: %w", err)
	}
	return terminal, nil
}

type result struct {
	text string
	err  error
}

// start reads in a goroutine. A read of a terminal cannot be interrupted, so the
// goroutine can stay until the program ends.
func start(read func() (string, error)) <-chan result {
	got := make(chan result, 1)
	go func() {
		text, err := read()
		got <- result{text, err}
	}()
	return got
}

// wait returns the result of a read, or the end of ctx.
func wait(ctx context.Context, read func() (string, error)) (string, error) {
	select {
	case r := <-start(read):
		return r.text, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func askPassword(ctx context.Context) (string, error) {
	terminal, err := openTerminal()
	if err != nil {
		return "", err
	}
	defer func() { _ = terminal.Close() }()
	return hidden(ctx, terminal, "password of the bot account: ")
}

// hidden asks for one line that the terminal does not show. What was typed before
// the question does not count.
//
// After ctrl-z, the shell has the terminal and can change it. So the terminal
// shows all again before the stop, and hides again when the program goes on. The
// question is there again then, and what was typed before the stop is gone.
func hidden(ctx context.Context, terminal *os.File, question string) (text string, err error) {
	var before syscall.Termios
	if err = settings(terminal, getSettings, &before); err != nil {
		return "", fmt.Errorf("the terminal cannot hide a password: %w", err)
	}
	quiet := before
	quiet.Lflag &^= syscall.ECHO | syscall.ECHONL
	quiet.Lflag |= syscall.ICANON | syscall.ISIG
	ask := func() error {
		if err := settings(terminal, setSettings, &quiet); err != nil {
			return fmt.Errorf("the terminal cannot hide a password: %w", err)
		}
		_, err := fmt.Fprint(terminal, question)
		return err
	}
	show := func() error {
		// this also drops a password that was only half typed.
		err := settings(terminal, setSettings, &before)
		if err != nil {
			err = fmt.Errorf("the terminal still hides what you type, run stty echo: %w", err)
		}
		_, _ = fmt.Fprintln(terminal)
		return err
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTSTP, syscall.SIGCONT)
	defer signal.Stop(signals)
	defer func() {
		if e := show(); err == nil {
			err = e
		}
	}()
	if err = ask(); err != nil {
		return "", err
	}
	got := start(func() (string, error) { return bridge.OnePassword(terminal) })
	for {
		select {
		case r := <-got:
			return r.text, r.err
		case <-ctx.Done():
			return "", ctx.Err()
		case s := <-signals:
			if s == syscall.SIGTSTP {
				err = show()
				if err == nil {
					err = syscall.Kill(os.Getpid(), syscall.SIGSTOP)
				}
			} else {
				err = ask()
			}
			if err != nil {
				return "", err
			}
		}
	}
}

func settings(f *os.File, what uintptr, t *syscall.Termios) error {
	// #nosec G103 -- the kernel reads or writes one struct.
	return control(f, what, unsafe.Pointer(t))
}

// control runs one call for an open terminal.
func control(f *os.File, what uintptr, at unsafe.Pointer) error {
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var failed syscall.Errno
	if err = c.Control(func(fd uintptr) { _, _, failed = syscall.Syscall(syscall.SYS_IOCTL, fd, what, uintptr(at)) }); err != nil {
		return err
	}
	if failed != 0 {
		return failed
	}
	return nil
}
