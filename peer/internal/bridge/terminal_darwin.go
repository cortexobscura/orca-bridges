package bridge

import (
	"syscall"
	"unsafe"
)

func flush(fd uintptr) syscall.Errno {
	input := int32(1)                                                                                       // FREAD
	_, _, err := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCFLUSH, uintptr(unsafe.Pointer(&input))) // #nosec G103 -- an ioctl needs it
	return err
}
