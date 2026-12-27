package main

import (
	"os"
	"syscall"
)

const tcflsh = 0x540b // syscall has it for some processors only

// flushInput drops what was typed in a terminal and not read yet.
func flushInput(terminal *os.File) error {
	return control(terminal, func(fd uintptr) syscall.Errno {
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, tcflsh, syscall.TCIFLUSH)
		return e
	})
}
