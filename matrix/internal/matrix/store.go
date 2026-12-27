package matrix

import (
	"context"
	"database/sql"
	"errors"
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

func refuseKeyShare(context.Context, *id.Device, event.RequestedKeyInfo) *crypto.KeyShareRejection {
	return &crypto.KeyShareRejectNoResponse
}
