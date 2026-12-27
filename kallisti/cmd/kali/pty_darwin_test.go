package main

import (
	"bytes"
	"os"
	"syscall"
	"unsafe"
)

// ttyOf prepares the other side of a pseudo-terminal and returns its path.
func ttyOf(ptmx *os.File) (string, error) {
	var name [128]byte
	err := control(ptmx, func(fd uintptr) syscall.Errno {
		for _, call := range []struct{ what, at uintptr }{
			{syscall.TIOCPTYGRANT, 0}, {syscall.TIOCPTYUNLK, 0}, {syscall.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name))},
		} {
			if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, call.what, call.at); e != 0 {
				return e
			}
		}
		return 0
	})
	path, _, _ := bytes.Cut(name[:], []byte{0})
	return string(path), err
}
