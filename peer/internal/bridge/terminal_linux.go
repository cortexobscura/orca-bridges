package bridge

import "syscall"

func flush(fd uintptr) syscall.Errno {
	const request, input = 0x540B, 0 // TCFLSH and TCIFLUSH, on amd64 and arm64
	_, _, err := syscall.Syscall(syscall.SYS_IOCTL, fd, request, input)
	return err
}
