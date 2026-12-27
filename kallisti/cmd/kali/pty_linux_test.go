package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// ttyOf prepares the other side of a pseudo-terminal and returns its path.
func ttyOf(ptmx *os.File) (string, error) {
	var number, locked int32
	err := control(ptmx, func(fd uintptr) syscall.Errno {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&locked))); e != 0 {
			return e
		}
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGPTN, uintptr(unsafe.Pointer(&number)))
		return e
	})
	return fmt.Sprintf("/dev/pts/%d", number), err
}
