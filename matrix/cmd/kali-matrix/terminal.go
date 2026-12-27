package main

import (
	"context"
	"fmt"
	"os"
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

// wait returns the result of a read, or the end of ctx. A read of a terminal
// cannot be interrupted, so its goroutine can stay until the program ends.
func wait(ctx context.Context, read func() (string, error)) (string, error) {
	type result struct {
		text string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		text, err := read()
		got <- result{text, err}
	}()
	select {
	case r := <-got:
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
func hidden(ctx context.Context, terminal *os.File, question string) (text string, err error) {
	var before syscall.Termios
	if err = settings(terminal, getSettings, &before); err != nil {
		return "", fmt.Errorf("the terminal cannot hide a password: %w", err)
	}
	quiet := before
	quiet.Lflag &^= syscall.ECHO | syscall.ECHONL
	quiet.Lflag |= syscall.ICANON | syscall.ISIG
	if err = settings(terminal, setSettings, &quiet); err != nil {
		return "", fmt.Errorf("the terminal cannot hide a password: %w", err)
	}
	defer func() {
		// this also drops a password that was only half typed at a ctrl-c.
		if e := settings(terminal, setSettings, &before); err == nil && e != nil {
			err = fmt.Errorf("the terminal still hides what you type, run stty echo: %w", e)
		}
		_, _ = fmt.Fprintln(terminal)
	}()
	if _, err = fmt.Fprint(terminal, question); err != nil {
		return "", err
	}
	return wait(ctx, func() (string, error) { return bridge.OnePassword(terminal) })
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
