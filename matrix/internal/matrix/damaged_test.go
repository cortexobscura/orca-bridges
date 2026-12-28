package matrix

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"modernc.org/sqlite"
)

// closed is a key store of a login that nobody has open, in one file.
func closed(t *testing.T) (dir, path string) {
	t.Helper()
	c := openTest(t, "http://127.0.0.1:1")
	c.Close()
	return c.dir, filepath.Join(c.dir, cryptoFile)
}

func TestOpenDamagedStore(t *testing.T) {
	for what, change := range map[string]func([]byte) []byte{
		"garbage":                      func([]byte) []byte { return []byte(strings.Repeat("no database ", 100)) },
		"zeros":                        func(b []byte) []byte { return make([]byte, len(b)) },
		"the first page alone":         func(b []byte) []byte { return b[:4096] },
		"garbage after the first page": func(b []byte) []byte { return append(b[:4096], strings.Repeat("x", len(b)-4096)...) },
	} {
		t.Run(what, func(t *testing.T) {
			dir, path := closed(t)
			b, err := os.ReadFile(path) // #nosec G304 -- a file of this test
			if err == nil {
				err = os.WriteFile(path, change(b), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if c, err := Open(t.Context(), dir, Options{}); !errors.Is(err, ErrDamaged) {
				if err == nil {
					c.Close()
				}
				t.Errorf("open says %v", err)
			}
		})
	}
}

// The database is whole, and a value in it is not.
func TestOpenDamagedValue(t *testing.T) {
	for what, query := range map[string]string{
		"the account":            "UPDATE crypto_account SET account=x'00'",
		"the cross-signing keys": "UPDATE crypto_secrets SET secret=x'00'",
	} {
		t.Run(what, func(t *testing.T) {
			c := openTest(t, "http://127.0.0.1:1")
			if err := c.store.PutSecret(t.Context(), seedsName, "{}"); err != nil {
				t.Fatal(err)
			}
			if _, err := c.db.Exec(t.Context(), query); err != nil {
				t.Fatal(err)
			}
			c.Close()
			if c, err := Open(t.Context(), c.dir, Options{}); !errors.Is(err, ErrDamaged) {
				if err == nil {
					c.Close()
				}
				t.Errorf("open says %v", err)
			}
		})
	}
}

// An error that can pass must not cost the owner the keys.
func TestPassingErrorIsNoDamage(t *testing.T) {
	dir, path := closed(t)
	is := func(what string, ctx context.Context) {
		t.Helper()
		c, err := Open(ctx, dir, Options{})
		if err == nil {
			c.Close()
		}
		if err == nil || errors.Is(err, ErrDamaged) || errors.Is(err, ErrLostStore) {
			t.Errorf("%s: %v", what, err)
		}
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	is("a stop", stopped)

	w, err := watch("file:"+path+"?_pragma=locking_mode(exclusive)&_txlock=exclusive", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	other, err := w.Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := other.(driver.ConnBeginTx).BeginTx(t.Context(), driver.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	is("another program has the file", t.Context())
	_ = tx.Rollback()
	_ = other.Close()

	// a folder in the place of the -wal is a disk that gives an error.
	for _, name := range []string{path + "-wal", path + "-shm"} {
		_ = os.Remove(name)
	}
	if err = os.Mkdir(path+"-wal", 0o700); err != nil {
		t.Fatal(err)
	}
	is("a file that cannot be opened", t.Context())
}

// The library says only that it has no value. Why is in the store.
func TestLoadedValue(t *testing.T) {
	bad, disk := errors.New("bad pickle"), errors.New("disk I/O error")
	stopped, stop := context.WithCancel(t.Context())
	stop()
	for what, c := range map[string]struct {
		ctx         context.Context
		failed, err error
		want        error
	}{
		"all is well":          {t.Context(), nil, nil, nil},
		"a wrong value":        {t.Context(), nil, bad, ErrDamaged},
		"the disk failed":      {t.Context(), disk, bad, disk},
		"a failure in the log": {t.Context(), disk, nil, disk},
		"a stop in the middle": {stopped, nil, bad, bad},
	} {
		s := &store{}
		s.note(c.failed)
		got := s.loaded(c.ctx, c.err)
		if !errors.Is(got, c.want) || c.want != ErrDamaged && errors.Is(got, ErrDamaged) {
			t.Errorf("%s: %v", what, got)
		}
	}
}

func TestDamageByCode(t *testing.T) {
	for code, want := range map[int]bool{
		11: true, 26: true, 11 | 1<<8: true, 11 | 3<<8: true, // corrupt, not a database, and their kinds
		5: false, 6: false, 7: false, 8: false, 10: false, 13: false, 14: false, // busy, locked, memory, read only, disk, full, cannot open
		10 | 2<<8: false, 10 | 33<<8: false, 5 | 1<<8: false,
	} {
		if got := damaging(code); got != want {
			t.Errorf("code %d is damage: %v", code, got)
		}
	}
	for _, err := range []error{nil, syscall.EMFILE, &fs.PathError{Op: "open", Path: "crypto.db", Err: syscall.EIO}, fmt.Errorf("x: %w", &sqlite.Error{})} {
		if errors.Is(damage(err), ErrDamaged) {
			t.Errorf("%v is damage", err)
		}
	}
}

// A page that is read for the first time while the bridge runs.
func TestDamageWhileItRuns(t *testing.T) {
	c := openTest(t, "http://127.0.0.1:1")
	if err := c.check(); err != nil {
		t.Fatal(err)
	}
	c.store.note(fmt.Errorf("query: %w", corrupt(t)))
	if err := c.check(); !errors.Is(err, ErrStore) || !errors.Is(err, ErrDamaged) || Why(err) != ErrDamaged.Error() {
		t.Errorf("the client says %v", err)
	}
}

// corrupt is a real error of the driver about a file that is no database.
func corrupt(t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x.db")
	if err := os.WriteFile(path, []byte(strings.Repeat("no database ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	var first error
	w, err := watch("file:"+path, func(err error) { first = err })
	if err != nil {
		t.Fatal(err)
	}
	c, err := w.Connect(t.Context())
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if _, err = c.(driver.ExecerContext).ExecContext(t.Context(), "CREATE TABLE x (y)", nil); err == nil || first == nil {
		t.Fatal("no error")
	}
	return err
}
