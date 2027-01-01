package matrix

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"maunium.net/go/mautrix/id"
)

func openTest(t *testing.T, homeserver string) *Client {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bot")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SaveLogin(t.Context(), dir, Login{Homeserver: homeserver, User: "@bot:example.org", Device: "ONE", Token: "token"}); err != nil {
		t.Fatal(err)
	}
	c, err := Open(t.Context(), dir, Options{Owner: "@owner:example.org"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// TestGuard makes a request while the transaction of the keys is open. Nothing
// in the bridge does that, so no proof can reach the guard from outside.
func TestGuard(t *testing.T) {
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()
	c := openTest(t, server.URL)
	if _, err := c.query(t.Context(), c.owner); err != nil || asked != 1 {
		t.Fatal("a request outside of the transaction:", asked, err)
	}
	c.saving.Store(true)
	if _, err := c.query(t.Context(), c.owner); err == nil || asked != 1 {
		t.Fatal("a request inside of the transaction:", asked, err)
	}
	if err := c.check(); !errors.Is(err, ErrStore) {
		t.Fatal("the batch goes on:", err)
	}
}

// TestEachQueryCounts breaks the database for each way that the two stores of
// the library use it.
func TestEachQueryCounts(t *testing.T) {
	const room id.RoomID = "!one:example.org"
	for what, test := range map[string]struct {
		damage string
		use    func(context.Context, *Client) error
	}{
		"nothing": {"SELECT 1", func(ctx context.Context, c *Client) error {
			// no row is no fault.
			_, err := c.store.FindDeviceByKey(ctx, c.owner, "none")
			_, err2 := c.state.GetEncryptionEvent(ctx, room)
			return errors.Join(err, err2)
		}},
		"one row of the keys": {"DROP TABLE crypto_device", func(ctx context.Context, c *Client) error {
			_, err := c.store.FindDeviceByKey(ctx, c.owner, "none")
			return err
		}},
		"one row of the state": {"DROP TABLE mx_room_state", func(ctx context.Context, c *Client) error {
			_, err := c.state.GetEncryptionEvent(ctx, room)
			return err
		}},
		"many rows": {"DROP TABLE crypto_device", func(ctx context.Context, c *Client) error {
			_, err := c.store.GetDevices(ctx, c.owner)
			return err
		}},
		"a write": {"DROP TABLE crypto_olm_message_hash", func(ctx context.Context, c *Client) error {
			return c.store.SQLCryptoStore.DeleteOldOlmHashes(ctx, c.asked)
		}},
		"a value of another kind": {
			"INSERT INTO crypto_device VALUES ('@owner:example.org', 'ONE', 'key', 'key', 'no number', false, '')",
			func(ctx context.Context, c *Client) error {
				_, err := c.store.FindDeviceByKey(ctx, c.owner, "key")
				return err
			},
		},
	} {
		t.Run(what, func(t *testing.T) {
			c := openTest(t, "http://127.0.0.1:1")
			if err := c.store.SQLCryptoStore.PutDevices(t.Context(), c.owner, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := c.db.Exec(t.Context(), test.damage); err != nil {
				t.Fatal(err)
			}
			err := test.use(t.Context(), c)
			if bad := what != "nothing"; (err != nil) != bad || errors.Is(c.check(), ErrStore) != bad {
				t.Fatalf("the caller got %v, and the client says %v", err, c.check())
			}
		})
	}
}

// TestWatch has no logger of the library, which sees some of these too.
func TestWatch(t *testing.T) {
	const tooLarge = "SELECT abs(x) FROM (SELECT 1 AS x UNION ALL SELECT -9223372036854775808)"
	for what, use := range map[string]func(context.Context, *sql.DB) error{
		"a write": func(ctx context.Context, db *sql.DB) error {
			_, err := db.ExecContext(ctx, "INSERT INTO nothing VALUES (1)")
			return err
		},
		"the second row": func(ctx context.Context, db *sql.DB) error {
			rows, err := db.QueryContext(ctx, tooLarge)
			if err != nil {
				return errors.New("the query failed before its rows")
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
			}
			return rows.Err()
		},
		"a prepared query": func(ctx context.Context, db *sql.DB) error {
			if _, err := db.ExecContext(ctx, "CREATE TABLE one (x UNIQUE); INSERT INTO one VALUES (1)"); err != nil {
				return errors.New("the first write failed")
			}
			s, err := db.PrepareContext(ctx, "INSERT INTO one VALUES (1)")
			if err != nil {
				return errors.New("no prepared query")
			}
			defer func() { _ = s.Close() }()
			_, err = s.ExecContext(ctx)
			return err
		},
		"a prepared query for rows": func(ctx context.Context, db *sql.DB) error {
			s, err := db.PrepareContext(ctx, "SELECT abs(-9223372036854775808)")
			if err != nil {
				return errors.New("no prepared query")
			}
			defer func() { _ = s.Close() }()
			return s.QueryRowContext(ctx).Scan(new(int))
		},
		"a begin": func(ctx context.Context, db *sql.DB) error {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return errors.New("no transaction")
			}
			defer func() { _ = tx.Rollback() }()
			_, err = db.BeginTx(ctx, nil) // the first one has the lock
			return err
		},
		"a rollback": func(ctx context.Context, db *sql.DB) error {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return errors.New("no transaction")
			}
			if _, err = tx.ExecContext(ctx, "ROLLBACK"); err != nil {
				return errors.New("the first rollback failed")
			}
			return tx.Rollback()
		},
		"a commit": func(ctx context.Context, db *sql.DB) error {
			_, err := db.ExecContext(ctx, `CREATE TABLE a (x PRIMARY KEY);
				CREATE TABLE b (y REFERENCES a(x) DEFERRABLE INITIALLY DEFERRED)`)
			tx, err2 := db.BeginTx(ctx, nil)
			if err != nil || err2 != nil {
				return errors.New("no transaction")
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO b VALUES (1)"); err != nil {
				return errors.New("the write failed before the commit")
			}
			return tx.Commit()
		},
	} {
		t.Run(what, func(t *testing.T) {
			var noted error
			c, err := watch("file:"+filepath.Join(t.TempDir(), "one.db")+"?_pragma=foreign_keys(1)&_txlock=immediate", func(err error) { noted = err })
			if err != nil {
				t.Fatal(err)
			}
			db := sql.OpenDB(c)
			defer func() { _ = db.Close() }()
			if err = use(t.Context(), db); err == nil || noted == nil || err.Error() != noted.Error() {
				t.Fatalf("the caller got %v, and noted is %v", err, noted)
			}
		})
	}
}

// failing is a list of rows whose every step fails. The real driver never fails
// at the end of a list that it has read.
type failing struct {
	driver.RowsColumnScanner
	err error
}

func (f failing) Close() error   { return f.err }
func (f failing) NextRow() error { return f.err }

func TestWatchNotesTheRest(t *testing.T) {
	bad := errors.New("forced")
	for what, use := range map[string]func(func(error)) error{
		"the next row": func(note func(error)) error {
			return watchedRows{failing{err: bad}, watched{note: note}}.NextRow()
		},
		"the end of the rows": func(note func(error)) error {
			return watchedRows{failing{err: bad}, watched{note: note}}.Close()
		},
		"a connect": func(note func(error)) error {
			c, err := watch("file:"+filepath.Join(t.TempDir(), "no folder", "one.db"), note)
			if err != nil {
				return errors.New("no connector")
			}
			_, err = c.Connect(t.Context())
			return err
		},
	} {
		t.Run(what, func(t *testing.T) {
			var noted error
			if err := use(func(err error) { noted = err }); err == nil || !errors.Is(noted, err) {
				t.Fatalf("the caller got %v, and noted is %v", err, noted)
			}
		})
	}
}

// TestRemovedKeys brings the signature of a removed device back by hand.
func TestRemovedKeys(t *testing.T) {
	ctx, steps := t.Context(), 0
	c := openTest(t, "http://127.0.0.1:1")
	c.store.step = func(string) { steps++ }
	device := func(name string, trust id.TrustState) *id.Device {
		return &id.Device{UserID: c.owner, DeviceID: id.DeviceID(name), SigningKey: id.Ed25519(name), IdentityKey: id.Curve25519(name), Trust: trust}
	}
	put := func(devices ...*id.Device) error {
		all := map[id.DeviceID]*id.Device{}
		for _, d := range devices {
			all[d.DeviceID] = d
		}
		return c.store.PutDevices(ctx, c.owner, all)
	}
	signed := func(want ...string) {
		t.Helper()
		for _, key := range []id.Ed25519{"one", "two", "three"} {
			if err := c.store.PutSignature(ctx, c.owner, key, c.owner, "owner", "signature"); err != nil {
				t.Fatal(err)
			}
			if is, err := c.store.IsKeySignedBy(ctx, c.owner, key, c.owner, "owner"); err != nil || is != slices.Contains(want, string(key)) {
				t.Errorf("the signature of %s counts: %v %v", key, is, err)
			}
		}
	}
	one, two, three := device("one", 0), device("two", 0), device("three", 0)
	if err := put(one, two, three); err != nil {
		t.Fatal(err)
	}
	signed("one", "two", "three")
	if err := put(); err == nil || c.check() != nil {
		t.Fatal("an answer with no device:", err, c.check())
	}
	signed("one", "two", "three")
	if err := put(one, device("two", id.TrustStateDeviceKeyMismatch)); err != nil {
		t.Fatal(err)
	}
	if err := put(one, two, three); err != nil {
		t.Fatal(err)
	}
	signed("one")
	if gone, err := c.store.removed(ctx, "@other:example.org", "two"); err != nil || gone {
		t.Error("the key of another user is gone too:", err)
	}
	if steps != 3 {
		t.Errorf("%d saves of devices, not 3", steps)
	}

	// what cannot be remembered is not removed.
	if _, err := c.db.Exec(ctx, "CREATE TRIGGER no BEFORE INSERT ON orca_removed_key BEGIN SELECT RAISE(ABORT, 'no'); END"); err != nil {
		t.Fatal(err)
	}
	err := put(two)
	devices, err2 := c.store.GetDevices(ctx, c.owner)
	if err == nil || err2 != nil || len(devices) != 3 || !errors.Is(c.check(), ErrStore) {
		t.Fatal("the memory failed:", err, err2, len(devices), c.check())
	}
}

// TestReadKeysBesideAWriter reads the key store while a Client writes to it all
// the time, and lets sqlite move the -wal into the database. No moment of that
// may look like damage, and a look changes no file.
func TestReadKeysBesideAWriter(t *testing.T) {
	ctx := t.Context()
	c := openTest(t, "http://127.0.0.1:1")
	look := func() error { _, err := ReadKeys(ctx, c.dir); return err }
	files := func() map[string]string {
		got := map[string]string{}
		for _, name := range []string{"", loginFile, lockFile, cryptoFile, cryptoFile + "-wal", cryptoFile + "-shm"} {
			path := filepath.Join(c.dir, name)
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			var b []byte
			if name != "" {
				if b, err = os.ReadFile(path); err != nil { // #nosec G304 -- a file of this test
					t.Fatal(err)
				}
			}
			got[name] = info.ModTime().String() + string(b)
		}
		return got
	}
	write := func(n int) error {
		if err := c.store.setProved(ctx, c.owner, strings.Repeat("x", 5000+n)); err != nil {
			return err
		}
		if n%3 == 0 {
			_, err := c.db.Exec(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
			return err
		}
		return nil
	}
	if err := write(1); err != nil {
		t.Fatal(err)
	}
	before := files()
	if err := look(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(before, files()) {
		t.Error("a look has changed the folder")
	}

	stop, ended := make(chan bool), make(chan error, 1)
	go func() {
		for n := 0; ; n++ {
			select {
			case <-stop:
				ended <- nil
				return
			case <-time.After(time.Duration(n%4) * 3 * time.Millisecond):
			}
			if err := write(n); err != nil {
				ended <- err
				return
			}
		}
	}()
	good := 0
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		if err := look(); err == nil {
			good++
		} else if !errors.Is(err, ErrChanging) {
			t.Fatal(err)
		}
	}
	close(stop)
	if err := <-ended; err != nil || good == 0 {
		t.Fatalf("%d good looks, and the writer says %v", good, err)
	}
}

// TestReadKeysFromTheWal is a store after a kill, whose last saves are only in
// the -wal.
func TestReadKeysFromTheWal(t *testing.T) {
	c := openTest(t, "http://127.0.0.1:1")
	if _, err := c.db.Exec(t.Context(), "INSERT INTO orca_removed_key VALUES ($1, 'one')", c.owner); err != nil {
		t.Fatal(err)
	}
	k, err := ReadKeys(t.Context(), c.dir)
	if err != nil || !k.removed[removedKey{c.owner, "one"}] {
		t.Fatal("the last save is not there:", err)
	}
}

// TestProvedIsForOneOwner changes the owner in the settings. The key that one
// person proved must never be offered for another one.
func TestProvedIsForOneOwner(t *testing.T) {
	c := openTest(t, "http://127.0.0.1:1")
	if err := c.store.setProved(t.Context(), c.owner, "one"); err != nil {
		t.Fatal(err)
	}
	if key, err := c.Proved(t.Context()); err != nil || key != "one" {
		t.Fatalf("the key of the owner: %q %v", key, err)
	}
	c.owner = "@other:example.org"
	if key, err := c.Proved(t.Context()); err != nil || key != "" {
		t.Fatalf("another owner has the key: %q %v", key, err)
	}
	if err := c.store.setProved(t.Context(), c.owner, "two"); err != nil {
		t.Fatal(err)
	}
	c.owner = "@owner:example.org"
	if key, err := c.Proved(t.Context()); err != nil || key != "one" {
		t.Fatalf("the key of the first owner is not the same any more: %q %v", key, err)
	}
}

// TestOldStoreIsRemoved plans a login over a lost store. The -wal of the old
// store must not stay beside a new one.
func TestOldStoreIsRemoved(t *testing.T) {
	for _, keep := range []bool{true, false} {
		dir := t.TempDir()
		names := []string{cryptoFile, cryptoFile + "-wal", cryptoFile + "-shm"}
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := (&Login{Homeserver: "h", User: "u", Device: "d"}).plan(dir, keep); err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != keep {
				t.Errorf("the store is right %v, and %s is there: %v", keep, name, err == nil)
			}
		}
	}
}

// TestReadKeysSeesEachPage damages a page that no other question looks at.
func TestReadKeysSeesEachPage(t *testing.T) {
	c := openTest(t, "http://127.0.0.1:1")
	var page, size int64
	if err := c.db.QueryRow(t.Context(), "SELECT rootpage FROM sqlite_master WHERE name='crypto_olm_message_hash'").Scan(&page); err != nil {
		t.Fatal(err)
	}
	if err := c.db.QueryRow(t.Context(), "PRAGMA page_size").Scan(&size); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if _, err := ReadKeys(t.Context(), c.dir); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(c.dir, cryptoFile), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err = file.WriteAt([]byte(strings.Repeat("x", int(size))), (page-1)*size); err != nil {
		t.Fatal(err)
	}
	if _, err = ReadKeys(t.Context(), c.dir); !errors.Is(err, ErrDamaged) {
		t.Fatal("a damaged page:", err)
	}
}

// TestCopyStoreIsOfOneMoment has a writer whose saves go to the -wal first and to
// the database later. A copy with a database that is older than its -wal has lost
// pages, and never was on the disk.
//
// Between its saves the writer rests, and a copy needs a rest that is longer than two
// rounds of copyStore. How long they take is up to the computer. So the rest gets
// longer after each copy that failed.
func TestCopyStoreIsOfOneMoment(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, cryptoFile)
	var files []*os.File
	for name, size := range map[string]int{path: 1 << 20, path + "-wal": 8} {
		if err := os.WriteFile(name, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{path, path + "-wal"} {
		file, err := os.OpenFile(name, os.O_RDWR, 0) // #nosec G304 -- a file of this test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = file.Close() }()
		files = append(files, file)
	}
	var rest atomic.Int64
	rest.Store(int64(20 * time.Millisecond))
	stop, ended := make(chan bool), make(chan error, 1)
	go func() {
		for n := uint64(1); ; n++ {
			select {
			case <-stop:
				ended <- nil
				return
			default:
			}
			for _, file := range files { // the database of this round, and then the -wal
				if _, err := file.WriteAt(binary.BigEndian.AppendUint64(nil, n), 0); err != nil {
					ended <- err
					return
				}
			}
			if n%200 == 0 {
				time.Sleep(time.Duration(rest.Load()))
			}
		}
	}()
	good := 0
	for end := time.Now().Add(time.Second); time.Now().Before(end) || good == 0; {
		got, err := copyStore(t.Context(), path, time.Second)
		if errors.Is(err, ErrChanging) && rest.Load() < int64(time.Second) {
			rest.Store(2 * rest.Load())
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if db, wal := binary.BigEndian.Uint64(got[cryptoFile]), binary.BigEndian.Uint64(got[cryptoFile+"-wal"]); db < wal {
			t.Fatalf("the database is of moment %d, and the -wal of moment %d", db, wal)
		}
		good++
	}
	close(stop)
	if err := <-ended; err != nil {
		t.Fatal("the writer:", err)
	}
}

// TestCopyStoreOnASlowComputer has no time at all. A store that nobody writes to is
// copied also then, and nobody is said to write to it.
func TestCopyStoreOnASlowComputer(t *testing.T) {
	path := filepath.Join(t.TempDir(), cryptoFile)
	if err := os.WriteFile(path, []byte("a store"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := copyStore(t.Context(), path, 0); err != nil || string(got[cryptoFile]) != "a store" {
		t.Errorf("%q, %v", got[cryptoFile], err)
	}
}

// TestCloseWaits closes while the connection is still in use, as it is for a moment
// after a stop in the middle of a transaction. Nothing may write after the lock.
func TestCloseWaits(t *testing.T) {
	c := openTest(t, "http://127.0.0.1:1")
	wal := filepath.Join(c.dir, cryptoFile+"-wal")
	if _, err := os.Stat(wal); err != nil {
		t.Fatal("the store has no -wal, so this shows nothing:", err)
	}
	used, err := c.db.RawDB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	time.AfterFunc(200*time.Millisecond, func() { ended <- used.Close() })
	c.Close()
	if _, err = os.Stat(wal); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the lock has ended before the use of the store:", err)
	}
	if err = <-ended; err != nil {
		t.Error(err)
	}
}
