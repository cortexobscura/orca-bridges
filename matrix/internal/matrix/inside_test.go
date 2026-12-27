package matrix

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"maunium.net/go/mautrix/id"
)

func openTest(t *testing.T, homeserver string) *Client {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bot")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SaveLogin(dir, Login{Homeserver: homeserver, User: "@bot:example.org", Device: "ONE", Token: "token"}); err != nil {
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
			if err := c.store.PutDevices(t.Context(), c.owner, map[id.DeviceID]*id.Device{}); err != nil {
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
			c, err := watch("file:"+filepath.Join(t.TempDir(), "one.db")+"?_pragma=foreign_keys(1)", func(err error) { noted = err })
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
