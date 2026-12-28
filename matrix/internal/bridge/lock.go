package bridge

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cortexobscura/orca-bridges/core/statefile"
)

var errTwin = errors.New("another folder works with this bot account on this computer now. two copies must never run at the same time: stop the other one, and delete the one that is old")

// Holder is the kali-matrix that works in a folder.
type Holder struct {
	// Held is false when there is none.
	Held bool
	// Command is what it does, such as pair.
	Command string
	PID     int
}

// Runs says that it is the bridge itself, and not a setup or a pairing.
func (h Holder) Runs() bool { return h.Held && h.Command == lockOfRun }

func (h Holder) String() string {
	return fmt.Sprintf("kali-matrix %s works in this folder now, as process %d", h.Command, h.PID)
}

const lockOfRun = "run"

func lockPath(dir string) string { return filepath.Join(dir, "lock") }

// accountPath is the lock of the bot account. All folders of this user share it,
// because a copy of a folder has a lock of its own.
func (f *Folder) accountPath() string {
	sum := sha256.Sum256([]byte(f.config.Bot))
	return filepath.Join(f.shared, "account-"+hex.EncodeToString(sum[:8])+".lock")
}

// lock keeps every other kali-matrix out of the folder and away from the account,
// until unlock.
func (f *Folder) lock(command string) (unlock func(), err error) {
	folder, other, err := take(lockPath(f.dir), command)
	if err != nil {
		return nil, err
	}
	if other.Held {
		return nil, errors.New(other.String())
	}
	if err = os.MkdirAll(f.shared, 0o700); err != nil {
		folder()
		return nil, err
	}
	account, other, err := take(f.accountPath(), command)
	if err == nil && other.Held {
		err = errTwin
	}
	if err != nil {
		folder()
		return nil, err
	}
	return func() { account(); folder() }, nil
}

// take locks a file until unlock. The kernel ends the lock of a process that
// dies. When another one has it, take returns that one and no error.
func take(path, command string) (unlock func(), other Holder, err error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- a name that this program made
	if err != nil {
		return nil, other, err
	}
	err = statefile.Lock(file, statefile.IsHeld)
	if statefile.IsHeld(err) {
		other, err = readHolder(file)
	} else if err == nil {
		err = statefile.Sign(file, fmt.Sprintf("%s %d", command, os.Getpid()))
	}
	if err != nil || other.Held {
		_ = file.Close()
		return nil, other, err
	}
	return func() { statefile.Release(file) }, other, nil
}

func readHolder(file *os.File) (Holder, error) {
	text, err := statefile.Holder(file)
	command, pid, _ := strings.Cut(text, " ")
	h := Holder{Held: true, Command: command}
	h.PID, _ = strconv.Atoi(pid)
	return h, err
}

// Running says which kali-matrix works in the folder.
func Running(dir string) (Holder, error) { return holderOf(lockPath(dir)) }

// checkTwin says if a copy of the folder works now.
func (f *Folder) checkTwin() error {
	other, err := holderOf(f.accountPath())
	if err != nil || !other.Held {
		return err
	}
	if own, err := Running(f.dir); err != nil || own.PID == other.PID {
		return err
	}
	return errTwin
}

func holderOf(path string) (Holder, error) {
	file, err := os.Open(path) // #nosec G304 -- a name that this program made
	if errors.Is(err, fs.ErrNotExist) {
		return Holder{}, nil
	}
	if err != nil {
		return Holder{}, err
	}
	defer statefile.Release(file)
	held, err := statefile.Look(file)
	if held {
		return readHolder(file)
	}
	return Holder{}, err
}
