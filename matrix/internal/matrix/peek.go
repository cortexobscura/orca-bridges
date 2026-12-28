package matrix

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/id"
	"modernc.org/sqlite/vfs"
)

// The ways in which ReadKeys fails, next to ErrLostStore. Open, and a Client that works,
// also return ErrDamaged. It says that the content of the file is wrong. An error that
// can pass, such as a disk that is full or a file that is locked, is never one.
var (
	ErrDamaged  = errors.New("the key store is damaged")
	ErrChanging = errors.New("another process writes to the key store all the time")
)

// Keys is what a key store says about its login, with nothing secret in it.
type Keys struct {
	// removed has the devices of others that can never be trusted again.
	removed map[removedKey]bool
}

type removedKey struct {
	user id.UserID
	key  id.Ed25519
}

// ReadKeys checks that the key store is there, whole, and the one of the login.
// It reads the files into the memory and looks at them there. So it needs no
// lock, and changes nothing in the folder, also not the -wal and the -shm of a
// process that works there. A mode of sqlite that does both is not known: with
// mode=ro it writes to the -shm, and with immutable=1 it does not see the -wal.
func ReadKeys(ctx context.Context, dir string) (*Keys, error) {
	l, found, err := readLogin(dir)
	if err != nil {
		return nil, err
	}
	if !found || l.Token == "" {
		return nil, ErrNoLogin
	}
	files, err := copyStore(ctx, filepath.Join(dir, cryptoFile), 3*time.Second)
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(files[cryptoFile]) == 0 {
		return nil, ErrLostStore
	}
	if err != nil {
		return nil, err
	}
	name, system, err := vfs.New(files)
	if err != nil {
		return nil, err
	}
	defer func() { _ = system.Close() }()
	// with this lock, sqlite keeps the index of the -wal in the memory too.
	where := url.URL{Scheme: "file", Opaque: cryptoFile, RawQuery: "mode=ro&vfs=" + url.QueryEscape(name) + "&_pragma=locking_mode(exclusive)"}
	raw, err := sql.Open("sqlite", where.String())
	if err != nil {
		return nil, err
	}
	defer func() { _ = raw.Close() }()
	raw.SetMaxOpenConns(1)
	k, err := l.keys(ctx, raw)
	if err != nil && !errors.Is(err, ErrLostStore) && ctx.Err() == nil {
		err = fmt.Errorf("%w: %w", ErrDamaged, err)
	}
	return k, err
}

func (l Login) keys(ctx context.Context, raw *sql.DB) (*Keys, error) {
	var whole string
	if err := raw.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&whole); err != nil {
		return nil, err
	} else if whole != "ok" {
		return nil, errors.New("sqlite finds a fault in it")
	}
	if name, err := deviceIn(ctx, raw); err != nil {
		return nil, err
	} else if name != l.Device {
		return nil, ErrLostStore
	}
	db, err := dbutil.NewWithDB(raw, "sqlite")
	if err != nil {
		return nil, err
	}
	store := crypto.NewSQLCryptoStore(db, dbutil.NoopLogger, "", id.DeviceID(l.Device), l.Pickle)
	account, err := store.GetAccount(ctx)
	if err != nil {
		return nil, err
	}
	if account == nil {
		return nil, ErrLostStore
	}
	k := &Keys{removed: map[removedKey]bool{}}
	if l.MasterKey != "" {
		text, err := store.GetSecret(ctx, seedsName)
		if err != nil {
			return nil, err
		}
		keys, err := decodeSeeds(text)
		if err != nil {
			return nil, err
		}
		if keys.MasterKey.PublicKey().String() != l.MasterKey {
			return nil, errors.New("it has another master key than the login")
		}
	}
	rows, err := raw.QueryContext(ctx, "SELECT user_id, signing_key FROM orca_removed_key")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var r removedKey
		if err = rows.Scan(&r.user, &r.key); err != nil {
			return nil, err
		}
		k.removed[r] = true
	}
	return k, rows.Err()
}

func decodeSeeds(text string) (*crypto.CrossSigningKeysCache, error) {
	var seeds crypto.CrossSigningSeeds
	if json.Unmarshal([]byte(text), &seeds) != nil {
		return nil, errors.New("the cross-signing keys are damaged")
	}
	keys, err := seeds.Decode()
	return &keys, err
}

// copyStore reads the database and its -wal. A process that works there moves
// pages from the second file to the first one, so the two must be of one moment.
// They are when both files stay the same over two rounds: the -wal was then read
// while the database did not change. Half of a write at the end of the -wal, and
// half of such a move, is what sqlite also finds after a kill.
//
// It gives up when no two rounds were the same within that time. Two rounds are made
// in any case: a computer that is slow to read is not another process that writes.
func copyStore(ctx context.Context, path string, within time.Duration) (memory, error) {
	var last memory
	for round, end := 0, time.Now().Add(within); round < 2 || time.Now().Before(end); round++ {
		now := memory{}
		for _, name := range []string{path, path + "-wal"} {
			b, err := os.ReadFile(name) // #nosec G304 -- the folder of the bot is operator configuration
			// sqlite needs a -wal here, and an empty one is right.
			if err != nil && (name == path || !errors.Is(err, fs.ErrNotExist)) {
				return nil, err
			}
			now[filepath.Base(name)] = b
		}
		if last != nil && now.same(last) {
			return now, nil
		}
		last = now
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return nil, ErrChanging
}

// memory is a folder of files that are only in the memory.
type memory map[string][]byte

func (m memory) same(other memory) bool {
	for name, b := range m {
		if !bytes.Equal(b, other[name]) {
			return false
		}
	}
	return true
}

func (m memory) Open(name string) (fs.File, error) {
	b, found := m[name]
	if !found {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return memoryFile{bytes.NewReader(b), name}, nil
}

type memoryFile struct {
	*bytes.Reader
	name string
}

func (f memoryFile) Close() error               { return nil }
func (f memoryFile) Stat() (fs.FileInfo, error) { return memoryInfo{f}, nil }

type memoryInfo struct{ memoryFile }

func (i memoryInfo) Name() string     { return i.name }
func (memoryInfo) Mode() fs.FileMode  { return 0o400 }
func (memoryInfo) ModTime() time.Time { return time.Time{} }
func (memoryInfo) IsDir() bool        { return false }
func (memoryInfo) Sys() any           { return nil }
