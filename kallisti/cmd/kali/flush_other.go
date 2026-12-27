//go:build !linux

package main

import (
	"os"
	"syscall"
	"unsafe"
)

// flushInput drops what was typed in a terminal and not read yet.
func flushInput(terminal *os.File) error {
	return control(terminal, func(fd uintptr) syscall.Errno {
		what := int32(1) // FREAD
		// #nosec G103 -- the kernel reads one number.
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCFLUSH, uintptr(unsafe.Pointer(&what)))
		return e
	})
}
