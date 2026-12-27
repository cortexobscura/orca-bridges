//go:build !darwin

package chatdb

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
)

// name is only for the tests on another system: Messages runs on macOS alone.
func name(info fs.FileInfo) (string, error) {
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("the file has no number")
	}
	return fmt.Sprint(s.Ino), nil
}
