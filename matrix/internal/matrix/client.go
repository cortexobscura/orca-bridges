// Package matrix is the one package that knows mautrix-go. It logs a bot in,
// pairs it with one owner, reads what the owner writes and sends the answers.
//
// The library decrypts everything and gives keys to everyone by default. What
// may pass is decided here, in gate.go, and who can read an answer in send.go.
package matrix

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/id"
	"maunium.net/go/mautrix/sqlstatestore"

	"github.com/cortexobscura/orca-bridges/core/statefile"
)

const (
	loginFile  = "login.json"
	cryptoFile = "crypto.db"
	lockFile   = "matrix.lock"
	deviceName = "orca bridge"
)

// Options are the settings of a Client that are not in its folder.
type Options struct {
	// Owner is the Matrix ID that may pair, and later write.
	Owner string
	// Step is called after each save, with its name. A test ends the process there.
	Step func(name string)
}

func (o Options) step() func(string) {
	if o.Step == nil {
		return func(string) {}
	}
	return o.Step
}

// Client is the bot on its homeserver. One goroutine at a time may use it.
//
// Give its methods a context that ends only when the program ends. If it ends
// while the key store works, the Client is of no use after it, see ErrStore. A
// short timeout for one Send or Next would need a new Open each time.
type Client struct {
	login   Login
	dir     string
	owner   id.UserID
	step    func(string)
	http    *mautrix.Client
	mach    *crypto.OlmMachine
	store   *store
	state   *sqlstatestore.SQLStateStore
	db      *dbutil.Database
	lock    *os.File
	pairing *Pairing
	broken  error
	asked   time.Time                  // the last good answer that askGap counts from
	denied  map[id.SenderKey]time.Time // see askAgain
	saving  atomic.Bool                // the transaction of saveKeys is open
	synced  bool                       // Next has had a good end since Open
	// known has the changes of the room in the last batch that had some, see read.
	known []id.EventID
	// hold keeps the token out of the store, and held is the last one, see Hold.
	hold bool
	held string
	// gapSince is the first of the failures in a row to read a gap.
	gapSince time.Time

	wedgedLock sync.Mutex
	wedged     []wedged
}

// CheckAddress says what is wrong with the address of a homeserver.
func CheckAddress(homeserver string) error {
	_, err := newHTTP(homeserver)
	return err
}

func newHTTP(homeserver string) (*mautrix.Client, error) {
	u, err := url.Parse(homeserver)
	if err != nil || u.Host == "" || u.User != nil {
		return nil, errors.New("the homeserver must be an address such as https://matrix.example.org")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && (u.Scheme != "http" || ip == nil || !ip.IsLoopback()) {
		return nil, errors.New("the homeserver needs https. only 127.0.0.1 may have http")
	}
	c, err := mautrix.NewClient(homeserver, "", "")
	if err == nil {
		c.Client.Transport = mended{} // Open puts its own in its place
		c.Client.Timeout = 0          // it is for a whole answer. mended has another one
	}
	return c, err
}

// Open opens the folder of a bot. It makes no request. Only one Client can have
// the folder at a time.
func Open(ctx context.Context, dir string, o Options) (*Client, error) {
	lock, err := lockFolder(dir)
	if err != nil {
		return nil, err
	}
	l, found, err := readLogin(dir)
	if err == nil && (!found || l.Token == "") {
		err = ErrNoLogin
	}
	if err != nil {
		statefile.Release(lock)
		return nil, err
	}
	return open(ctx, dir, l, lock, o)
}

func lockFolder(dir string) (*os.File, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("others can open the folder %s: run chmod 700 on it", dir)
	}
	lock, err := openPrivate(filepath.Join(dir, lockFile))
	if err != nil {
		return nil, err
	}
	if err = statefile.Lock(lock, statefile.IsHeld); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("another program uses this folder: %w", err)
	}
	return lock, nil
}

// open takes over the lock.
func open(ctx context.Context, dir string, l Login, lock *os.File, o Options) (_ *Client, err error) {
	c := &Client{login: l, dir: dir, owner: id.UserID(o.Owner), step: o.step(), lock: lock, denied: map[id.SenderKey]time.Time{}}
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	if c.http, err = newHTTP(l.Homeserver); err != nil {
		return nil, err
	}
	c.http.Client.Transport = guard{c}
	c.http.UserID, c.http.DeviceID = id.UserID(l.User), id.DeviceID(l.Device)
	c.http.AccessToken = l.Token
	if err = c.openStore(ctx, filepath.Join(dir, cryptoFile)); err != nil {
		return nil, fmt.Errorf("open %s: %w", cryptoFile, damage(err))
	}
	return c, nil
}

// guard refuses each request while the transaction of a batch is open. The
// library should make none there. If one gets here after an update of the
// library, the batch fails, and no key is lost. It also reads each answer before
// the library does, see mend.go.
type guard struct{ c *Client }

func (g guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if g.c.saving.Load() {
		err := errors.New("a request inside of the transaction of the keys")
		g.c.store.note(err)
		return nil, err
	}
	m := mended{owner: g.c.owner.String(), bot: g.c.http.UserID.String()}
	if g.c.pairing != nil {
		m.room = g.c.pairing.Room
	}
	return m.RoundTrip(r)
}

func openPrivate(path string) (*os.File, error) {
	// #nosec G304 -- the folder of the bot is operator configuration.
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
}

func (c *Client) openStore(ctx context.Context, path string) error {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) && c.login.Token != "" {
		return ErrLostStore
	}
	// sqlite gives its other files the mode of this one.
	f, err := openPrivate(path)
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	where := url.URL{Scheme: "file", OmitHost: true, Path: path, RawQuery: "_txlock=immediate" +
		"&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)"}
	c.store = &store{step: c.step}
	connector, err := watch(where.String(), c.store.note)
	if err != nil {
		return err
	}
	raw := sql.OpenDB(connector)
	raw.SetMaxOpenConns(1)
	if c.db, err = dbutil.NewWithDB(raw, "sqlite"); err != nil {
		_ = raw.Close()
		return err
	}
	c.db.Log = c.store
	c.state = sqlstatestore.NewSQLStateStore(c.db, c.store, false)
	if err = c.state.Upgrade(ctx); err != nil {
		return err
	}
	c.store.SQLCryptoStore = crypto.NewSQLCryptoStore(c.db, c.store, "", c.http.DeviceID, c.login.Pickle)
	if err = c.store.DB.Upgrade(ctx); err != nil {
		return err
	}
	for _, table := range []string{removedTable, noDeviceTable, provedTable} {
		if _, err = c.db.Exec(ctx, table); err != nil {
			return err
		}
	}
	// the account is saved before the login, see LogIn. so a login with no
	// account, or with one of another device, has lost its store.
	if known, err := c.store.FindDeviceID(ctx); err != nil {
		return err
	} else if known != c.http.DeviceID && (known != "" || c.login.Token != "") {
		return ErrLostStore
	}
	c.http.StateStore = c.state

	c.mach = crypto.NewOlmMachine(c.http, nil, c.store, c.state)
	c.mach.SendKeysMinTrust = id.TrustStateCrossSignedVerified
	c.mach.AllowKeyShare = refuseKeyShare
	// each of these would start work of its own, with requests, while the
	// messages of a batch are in one transaction. sync.go does that work itself.
	c.mach.DisableDecryptKeyFetching = true
	c.mach.NeedsUnwedgeCallback = c.noteWedged
	ended, end := context.WithCancel(ctx)
	end()
	c.mach.SetBackgroundCtx(ended)
	if err = c.mach.Load(ctx); err == nil {
		err = c.loadCrossSigning(ctx)
	}
	return c.store.loaded(ctx, err)
}

// closeTime is how long Close waits for the store. Only a fault can take that long, and
// it must not keep the process from its end.
const closeTime = 10 * time.Second

// Close ends the use of the folder. After a stop in the middle of a transaction,
// database/sql takes it back in a goroutine of its own, and its Close does not wait for
// that. The last connection moves the -wal into the database and removes it, and this
// must come before the end of the lock.
func (c *Client) Close() {
	if c.db != nil {
		if c.db.RawDB.Stats().InUse > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), closeTime)
			// there is one connection at most, so this is the same one.
			if conn, err := c.db.RawDB.Conn(ctx); err == nil {
				_ = conn.Close()
			}
			cancel()
		}
		_ = c.db.Close()
	}
	if c.lock != nil {
		statefile.Release(c.lock)
	}
}

// ErrStore says that the key store could not read or save something. The Client is of no
// use after it, because the library may have in memory what is not on disk.
// Open the folder again, best in a new process. When it is also ErrDamaged, that is
// of no use.
var ErrStore = errors.New("the key store failed")

// check returns the first error of the store since Open, for ever.
func (c *Client) check() error {
	if c.broken == nil {
		if err := c.store.failure(); err != nil {
			c.broken = fmt.Errorf("%w: %w", ErrStore, damage(err))
		}
	}
	return c.broken
}

const seedsName id.Secret = "orca.cross_signing"

func (c *Client) loadCrossSigning(ctx context.Context) error {
	text, err := c.store.GetSecret(ctx, seedsName)
	if err != nil || text == "" {
		return err
	}
	var seeds crypto.CrossSigningSeeds
	if err = json.Unmarshal([]byte(text), &seeds); err != nil {
		return errors.New("the cross-signing keys are damaged")
	}
	return c.mach.ImportCrossSigningKeys(seeds)
}

// Setup makes the keys of the bot, gives the public ones to the homeserver, and
// signs the device of the bot with them. A second run changes nothing, and goes
// on after a stop halfway. It asks for the password only to replace the
// cross-signing keys of an older device. changed says that it did something.
func (c *Client) Setup(ctx context.Context, password Password) (changed bool, err error) {
	if err = c.check(); err != nil {
		return false, err
	}
	own, err := c.queryOwn(ctx)
	if err != nil {
		return false, err
	}
	account := c.mach.GetAccount()
	device, known := own.DeviceKeys[c.http.UserID][c.http.DeviceID]
	switch {
	case known && device.Keys.GetEd25519(c.http.DeviceID) != c.mach.OwnIdentity().SigningKey:
		return false, errors.New("the homeserver has other keys for this device")
	case known && !account.Shared:
		// the keys arrived, but the answer to that did not, or the process ended
		// before it was saved. the private parts were saved before the upload.
		account.Internal.MarkKeysAsPublished()
		account.Shared = true
		if err = c.store.PutAccount(ctx, account); err != nil {
			return true, errors.Join(c.check(), err)
		}
		changed = true
	case !known:
		// also when the device was logged out and has a new login: the homeserver
		// forgets the keys of a device with it. they are the same ones again.
		account.Shared = false
		if err = c.mach.ShareKeys(ctx, 0); err != nil {
			return true, fmt.Errorf("upload the keys of the device: %w", err)
		}
		changed = true
	}
	c.step("device keys")
	text, err := c.store.GetSecret(ctx, seedsName)
	if err != nil {
		return changed, err
	}
	if text == "" {
		// saved before the upload, so that a stop between the two loses nothing.
		keys, err := c.mach.GenerateCrossSigningKeys()
		if err != nil {
			return changed, err
		}
		b, err := json.Marshal(keys.Seeds())
		if err != nil {
			return changed, err
		}
		if err = c.store.PutSecret(ctx, seedsName, string(b)); err != nil {
			return changed, err
		}
	}
	c.step("seeds")
	if err = c.loadCrossSigning(ctx); err != nil {
		return changed, err
	}
	if !c.isPublished(own) {
		if err = c.publish(ctx, password); err != nil {
			return true, fmt.Errorf("upload the cross-signing keys: %w", err)
		}
		changed = true
	}
	c.step("identity")
	signer := c.mach.GetCrossSigningKeys().SelfSigningKey.PublicKey()
	if !signedBy(own, c.http.UserID, c.http.DeviceID, signer) {
		if err = c.mach.SignOwnDevice(ctx, c.mach.OwnIdentity()); err != nil {
			return true, fmt.Errorf("sign the device: %w", err)
		}
		changed = true
	}
	c.step("signed")
	if err = c.check(); err != nil {
		return changed, err
	}
	if c.login.MasterKey != c.MasterKey() {
		c.login.MasterKey = c.MasterKey()
		changed = true
		err = c.login.save(c.dir)
	}
	return changed, err
}

// isPublished reports whether the homeserver has the cross-signing keys of the
// bot, all three.
func (c *Client) isPublished(own *mautrix.RespQueryKeys) bool {
	keys, user := c.mach.GetCrossSigningKeys(), c.http.UserID
	master, self, users := own.MasterKeys[user], own.SelfSigningKeys[user], own.UserSigningKeys[user]
	return master.FirstKey() == keys.MasterKey.PublicKey() && self.FirstKey() == keys.SelfSigningKey.PublicKey() &&
		users.FirstKey() == keys.UserSigningKey.PublicKey()
}

func (c *Client) publish(ctx context.Context, password Password) error {
	keys, err := c.seeds(ctx)
	if err != nil {
		return err
	}
	var failed error
	used := false
	err = c.mach.PublishCrossSigningKeys(ctx, keys, func(ui *mautrix.RespUserInteractive) any {
		word, err := password.ask(ctx)
		if err != nil {
			failed = err
			return nil // the library then ends with the first answer
		}
		used = true
		return c.proof(ui.Session, word)
	})
	if failed != nil {
		return failed
	}
	if used && isStatus(err, http.StatusUnauthorized) {
		return ErrPassword
	}
	return err
}

// proof is the password for a request that needs it.
func (c *Client) proof(session, password string) any {
	return &mautrix.ReqUIAuthLogin{
		BaseAuthData: mautrix.BaseAuthData{Type: mautrix.AuthTypePassword, Session: session},
		Identifier:   mautrix.UserIdentifier{Type: mautrix.IdentifierTypeUser, User: c.http.UserID.String()},
		User:         c.http.UserID.String(),
		Password:     password,
	}
}

func (c *Client) seeds(ctx context.Context) (*crypto.CrossSigningKeysCache, error) {
	text, err := c.store.GetSecret(ctx, seedsName)
	if err != nil {
		return nil, err
	}
	return decodeSeeds(text)
}

func (c *Client) queryOwn(ctx context.Context) (*mautrix.RespQueryKeys, error) {
	return c.query(ctx, c.http.UserID)
}

func (c *Client) query(ctx context.Context, user id.UserID) (*mautrix.RespQueryKeys, error) {
	got, err := c.http.QueryKeys(ctx, &mautrix.ReqQueryKeys{
		DeviceKeys: mautrix.DeviceKeysRequest{user: mautrix.DeviceIDList{}},
		Timeout:    10_000,
	})
	if err != nil {
		return nil, fmt.Errorf("ask for keys: %w", refusal(err))
	}
	if got == nil {
		return nil, errors.New("ask for keys: the homeserver sent nothing")
	}
	return got, nil
}

// MasterKey is the public master key of the bot, or nothing before Setup.
func (c *Client) MasterKey() string {
	keys := c.mach.GetCrossSigningKeys()
	if keys == nil {
		return ""
	}
	return keys.MasterKey.PublicKey().String()
}

// User is the Matrix ID of the bot.
func (c *Client) User() string { return c.login.User }

// Device is the name of the device of the bot.
func (c *Client) Device() string { return c.login.Device }

// Homeserver is the address that the bot logged in at.
func (c *Client) Homeserver() string { return c.login.Homeserver }
