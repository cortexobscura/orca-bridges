package chatdb

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
)

// name has no number of the device, because that one can change at a new start of
// the system.
func name(info fs.FileInfo) (string, error) {
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("the file has no number")
	}
	return fmt.Sprintf("%d-%d-%d", s.Ino, s.Birthtimespec.Sec, s.Birthtimespec.Nsec), nil
}
