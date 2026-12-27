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
	for _, what := range []uintptr{syscall.TIOCPTYGRANT, syscall.TIOCPTYUNLK, syscall.TIOCPTYGNAME} {
		if err := control(ptmx, what, unsafe.Pointer(&name)); err != nil {
			return "", err
		}
	}
	path, _, _ := bytes.Cut(name[:], []byte{0})
	return string(path), nil
}
