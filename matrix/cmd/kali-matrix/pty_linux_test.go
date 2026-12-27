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
	if err := control(ptmx, syscall.TIOCSPTLCK, unsafe.Pointer(&locked)); err != nil {
		return "", err
	}
	err := control(ptmx, syscall.TIOCGPTN, unsafe.Pointer(&number))
	return fmt.Sprintf("/dev/pts/%d", number), err
}
