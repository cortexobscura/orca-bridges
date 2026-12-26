package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// state is state.json, the record of the bridge.
type state struct {
	Owner *Owner `json:"owner"` // nil before the first pairing
}

func (f *Folder) statePath() string { return filepath.Join(f.dir, "state.json") }

func (f *Folder) loadState() (state, error) {
	var s state
	b, err := readLimited(f.statePath(), 16<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err == nil {
		err = decodeStrict(b, &s)
	}
	if err == nil && s.Owner != nil && !s.Owner.complete() {
		err = errors.New("the pairing is not complete")
	}
	if err != nil {
		return state{}, fmt.Errorf("state.json: %w", err)
	}
	return s, nil
}

// saveState writes a new file and gives it the name of the old one, so that a
// crash leaves one of the two and never a part.
func (f *Folder) saveState(s state) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	// CreateTemp makes the file with mode 0600.
	file, err := os.CreateTemp(f.dir, ".state-*")
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(b)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err == nil {
		err = os.Rename(file.Name(), f.statePath())
	}
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	d, err := os.Open(f.dir)
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	if err = errors.Join(d.Sync(), d.Close()); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	return nil
}

var errRunning = errors.New("another kali-delta works in this folder now")

// lock keeps a second kali-delta out of the folder, until unlock. The kernel
// ends the lock of a process that dies.
func (f *Folder) lock() (unlock func(), err error) {
	file, err := os.OpenFile(filepath.Join(f.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { // #nosec G115 -- a small number
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = errRunning
		}
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}
