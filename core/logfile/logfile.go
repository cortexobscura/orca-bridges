// Package logfile writes the log of a bridge that runs as a service.
package logfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

const (
	logSize = 1 << 20
	logOld  = 3
)

// Log is a log file with a size limit. When it is full it becomes path.1, and
// the oldest of three such files goes away.
type Log struct {
	mu   sync.Mutex
	path string
	size int64
	max  int64
	f    *os.File
}

// Open opens a log file that only its owner can read, and its folder.
func Open(path string) (*Log, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	l := &Log{path: path, max: logSize}
	return l, l.open()
}

func (l *Log) open() error {
	// #nosec G304 -- the path is operator configuration.
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	// The file can be from another program. A wrong mode is no reason to have no
	// log.
	_ = f.Chmod(0o600)
	l.f, l.size = f, info.Size()
	return nil
}

func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil || l.size > 0 && l.size+int64(len(p)) > l.max {
		if err := l.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *Log) rotate() error {
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
		// When the old files cannot move, the log goes on in the same one: a file
		// that is too large is better than lost lines.
		_ = shift(l.path)
	}
	return l.open()
}

// Close closes the file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	return l.f.Close()
}

// shift renames path to path.1, path.1 to path.2, and so on.
func shift(path string) error {
	for i := logOld; i > 0; i-- {
		from := path
		if i > 1 {
			from = fmt.Sprintf("%s.%d", path, i-1)
		}
		if err := os.Rename(from, fmt.Sprintf("%s.%d", path, i)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// OpenCrash returns the file for the report of a crash. The report of an
// earlier crash moves to the side first.
func OpenCrash(path string) (*os.File, error) {
	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		if err = shift(path); err != nil {
			return nil, err
		}
	}
	// #nosec G304 -- the path is operator configuration.
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
}
