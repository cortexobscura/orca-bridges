// Package statefile keeps the state of a bridge on disk, and keeps a second
// bridge away from it. What is in the state, and which version of it counts, is
// in the bridge.
package statefile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/core/strict"
)

const maxSize = 16 << 20

// Read returns the content of a state file. found is false when there is none.
// name is how the error calls a file that is too large.
func Read(path, name string) (b []byte, found bool, err error) {
	b, err = strict.ReadFile(path, name, maxSize)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return b, err == nil, err
}

// Writer saves a state.
type Writer struct {
	// Sync is (*os.File).Sync, or what a test has in its place.
	Sync func(*os.File) error
	// AllErrors also reports a failed close after another error, and one of the
	// folder. Without it, only the first error counts.
	AllErrors bool
}

// Save writes a new file and gives it the name of the old one, so that a crash
// leaves one of the two and never a part. It keeps the old one when the new one would be
// too large for Read.
func (w Writer) Save(path string, state any) error {
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if len(b) > maxSize {
		return errors.New("save state: it is too large")
	}
	if err = w.replace(path, b); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	return nil
}

func (w Writer) replace(path string, b []byte) error {
	dir := filepath.Dir(path)
	// CreateTemp makes the file with mode 0600.
	f, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(b)
	if err == nil {
		err = w.Sync(f)
	}
	if closed := f.Close(); err == nil || w.AllErrors {
		err = errors.Join(err, closed)
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return err
	}
	// #nosec G304 -- the folder of the state file is operator configuration.
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = w.Sync(d)
	if closed := d.Close(); w.AllErrors {
		err = errors.Join(err, closed)
	}
	return err
}

const (
	// A look holds the lock for a moment, and that must stop no bridge.
	lockTries = 4
	lockPause = 20 * time.Millisecond
)

// IsHeld reports whether the error of Lock says that another one has the lock.
func IsHeld(err error) bool { return errors.Is(err, syscall.EWOULDBLOCK) }

// Lock takes the lock of an open file, or returns the error of the last try.
// again says which errors get another try. The kernel ends the lock of a process
// that dies.
func Lock(f *os.File, again func(error) bool) error {
	for try := 1; ; try++ {
		err := flock(f, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil || try == lockTries || !again(err) {
			return err
		}
		time.Sleep(lockPause)
	}
}

// Sign writes who has the lock in its file.
func Sign(f *os.File, text string) error {
	err := f.Truncate(0)
	if err == nil {
		_, err = f.WriteAt([]byte(text), 0)
	}
	return err
}

// Look reports whether another one has the lock of an open file. When nobody
// has it, the caller has a shared lock, until Unlock.
func Look(f *os.File) (held bool, err error) {
	err = flock(f, syscall.LOCK_SH|syscall.LOCK_NB)
	if IsHeld(err) {
		return true, nil
	}
	return false, err
}

// Holder returns what the one with the lock wrote.
func Holder(f *os.File) (string, error) {
	b := make([]byte, 32)
	n, err := f.ReadAt(b, 0)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return string(b[:n]), err
}

// Unlock ends a lock and leaves the file open.
func Unlock(f *os.File) error { return flock(f, syscall.LOCK_UN) }

// Release ends a lock and closes the file. To close it is not enough: a child
// that starts at this moment has a copy of it until it runs its program.
func Release(f *os.File) {
	_ = Unlock(f)
	_ = f.Close()
}

func flock(f *os.File, how int) error {
	return syscall.Flock(int(f.Fd()), how) // #nosec G115 -- a small number
}
