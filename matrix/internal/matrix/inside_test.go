package matrix

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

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
