package matrix

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// store is the key store of the library. The library writes a failed save in
// its log and goes on, so the store remembers the first error of the database,
// also one of the state store, which is in the same file. It gets them from the
// driver, see watch.go, and as the logger of the library, which also has those
// of a query that never got to the driver.
type store struct {
	*crypto.SQLCryptoStore
	step func(string)

	lock  sync.Mutex
	first error
}

var (
	_ crypto.Store          = (*store)(nil)
	_ dbutil.DatabaseLogger = (*store)(nil)
)

func (s *store) note(err error) {
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		return
	}
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.first == nil {
		s.first = err
	}
}

func (s *store) failure() error {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.first
}

// loaded says what an error of the library after a read means. When the database gave
// the value with no error, the value is wrong, and no new try can help.
func (s *store) loaded(ctx context.Context, err error) error {
	if failed := s.failure(); failed != nil || err == nil || ctx.Err() != nil {
		return cmp.Or(failed, err)
	}
	return fmt.Errorf("%w: %w", ErrDamaged, err)
}

// QueryTiming gets the result of each query.
func (s *store) QueryTiming(_ context.Context, _, _ string, _ []any, _ int, _ time.Duration, err error) {
	s.note(err)
}

// WarnUnsupportedVersion and the others are what a logger must have.
func (s *store) WarnUnsupportedVersion(int, int, int)       {}
func (s *store) PrepareUpgrade(int, int, int)               {}
func (s *store) DoUpgrade(int, int, string, dbutil.TxnMode) {}
func (s *store) Warn(string, ...any)                        {}

// The saves that a key message makes, in their order. They can also fail before
// the query, when the library packs the value.

func (s *store) saved(step string, err error) error {
	s.note(err)
	if err == nil {
		s.step(step)
	}
	return err
}

func (s *store) PutOlmHash(ctx context.Context, hash [32]byte, at time.Time) error {
	return s.saved("hash", s.SQLCryptoStore.PutOlmHash(ctx, hash, at))
}

func (s *store) AddSession(ctx context.Context, key id.SenderKey, o *crypto.OlmSession) error {
	return s.saved("session", s.SQLCryptoStore.AddSession(ctx, key, o))
}

func (s *store) UpdateSession(ctx context.Context, key id.SenderKey, o *crypto.OlmSession) error {
	return s.saved("session", s.SQLCryptoStore.UpdateSession(ctx, key, o))
}

func (s *store) PutAccount(ctx context.Context, a *crypto.OlmAccount) error {
	return s.saved("account", s.SQLCryptoStore.PutAccount(ctx, a))
}

func (s *store) PutGroupSession(ctx context.Context, g *crypto.InboundGroupSession) error {
	return s.saved("key", s.SQLCryptoStore.PutGroupSession(ctx, g))
}

func (s *store) UpdateOutboundGroupSession(ctx context.Context, g *crypto.OutboundGroupSession) error {
	return s.saved("ratchet", s.SQLCryptoStore.UpdateOutboundGroupSession(ctx, g))
}

// The library keeps the signature of a device that is gone, and takes it back
// from whoever uploads the keys of the device again. So the store remembers the
// signing key of each device that was removed, or that came with other keys. No
// signature of such a key counts again. Nothing takes a key out of this table.
const (
	removedTable = `CREATE TABLE IF NOT EXISTS orca_removed_key (
		user_id TEXT NOT NULL, signing_key TEXT NOT NULL, PRIMARY KEY (user_id, signing_key)) WITHOUT ROWID`
	rememberRemoved = `INSERT INTO orca_removed_key SELECT DISTINCT user_id, signing_key FROM crypto_device
		WHERE user_id=$1 AND (deleted=true OR trust=$2) ON CONFLICT DO NOTHING`
)

// PutDevices saves the devices of an answer. All ways of the library to ask for
// devices end here. In the same transaction it remembers the keys that are gone,
// and forgets the key of the answers, which these devices may have.
//
// An answer with no device would take the trust from all of them for good. It is
// taken for a fault, and changes nothing.
func (s *store) PutDevices(ctx context.Context, user id.UserID, devices map[id.DeviceID]*id.Device) error {
	if len(devices) == 0 {
		return errors.New("the homeserver named no device")
	}
	err := s.DB.DoTxn(ctx, nil, func(ctx context.Context) error {
		if err := s.SQLCryptoStore.PutDevices(ctx, user, devices); err != nil {
			return err
		}
		if _, err := s.DB.Exec(ctx, rememberRemoved, user, id.TrustStateDeviceKeyMismatch); err != nil {
			return err
		}
		_, err := s.DB.Exec(ctx, "DELETE FROM crypto_megolm_outbound_session")
		return err
	})
	return s.saved("devices", err)
}

// removed reports whether a signing key belongs to a device that was removed.
func (s *store) removed(ctx context.Context, user id.UserID, key id.Ed25519) (is bool, err error) {
	err = s.DB.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM orca_removed_key WHERE user_id=$1 AND signing_key=$2)",
		user, key).Scan(&is)
	return is, err
}

// IsKeySignedBy is what the library asks before it trusts a device, for the gate
// and for each device that would get a key.
func (s *store) IsKeySignedBy(ctx context.Context, user id.UserID, key id.Ed25519, by id.UserID, byKey id.Ed25519) (bool, error) {
	if gone, err := s.removed(ctx, user, key); err != nil || gone {
		return false, err
	}
	return s.SQLCryptoStore.IsKeySignedBy(ctx, user, key, by, byKey)
}

// The store remembers that the devices of the owner are not known, also over a new
// start, and Send refuses until an answer names one. This is so from the moment
// that the bot hears of a change until the answer to its question, and while the
// answers name no device: then nobody can say who comes back first.
const noDeviceTable = `CREATE TABLE IF NOT EXISTS orca_no_device (user_id TEXT NOT NULL PRIMARY KEY) WITHOUT ROWID`

func (s *store) setNoDevice(ctx context.Context, user id.UserID, none bool) error {
	query := "DELETE FROM orca_no_device WHERE user_id=$1"
	if none {
		query = "INSERT INTO orca_no_device VALUES ($1) ON CONFLICT DO NOTHING"
	}
	_, err := s.DB.Exec(ctx, query, user)
	return err
}

func (s *store) noDevice(ctx context.Context, user id.UserID) (is bool, err error) {
	err = s.DB.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM orca_no_device WHERE user_id=$1)", user).Scan(&is)
	return is, err
}

// The key that the owner proved last, for each owner. It lies next to the keys of
// the bot, so it is gone when these are, and it stays when state.json is lost. The
// signature of the bot is not enough for this: the homeserver keeps the one of an
// older key of the owner too, and could show that key again.
const provedTable = `CREATE TABLE IF NOT EXISTS orca_proved_key (
	user_id TEXT NOT NULL PRIMARY KEY, master_key TEXT NOT NULL) WITHOUT ROWID`

func (s *store) setProved(ctx context.Context, user id.UserID, key string) error {
	_, err := s.DB.Exec(ctx, `INSERT INTO orca_proved_key VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET master_key=excluded.master_key`, user, key)
	return err
}

func (s *store) proved(ctx context.Context, user id.UserID) (key string, err error) {
	err = s.DB.QueryRow(ctx, "SELECT master_key FROM orca_proved_key WHERE user_id=$1", user).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return key, err
}

func refuseKeyShare(context.Context, *id.Device, event.RequestedKeyInfo) *crypto.KeyShareRejection {
	return &crypto.KeyShareRejectNoResponse
}
