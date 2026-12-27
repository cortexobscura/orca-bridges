// Package matrix is the one package that knows mautrix-go. It logs a bot in,
// pairs it with one owner, reads what the owner writes and sends the answers.
//
// The library decrypts everything and gives keys to everyone by default. What
// may pass is decided here, in gate.go, and who can read an answer in send.go.
package matrix

import (
	"context"
	"crypto/rand"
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
	"github.com/cortexobscura/orca-bridges/core/strict"
)

const (
	loginFile  = "login.json"
	cryptoFile = "crypto.db"
	lockFile   = "matrix.lock"
	deviceName = "orca bridge"
)

// Login is what the bot needs to be the same device again. All of it is secret
// but the first three.
type Login struct {
	Homeserver string `json:"homeserver"`
	User       string `json:"user"`
	Device     string `json:"device"`
	Token      string `json:"token"`
	// Pickle encrypts the private parts of the key store. It lies next to the
	// store, so it is no protection on this computer.
	Pickle []byte `json:"pickle"`
}

// Options are the settings of a Client that are not in its folder.
type Options struct {
	// Owner is the Matrix ID that may pair, and later write.
	Owner string
	// Step is called after each save, with its name. A test ends the process there.
	Step func(name string)
}

// Client is the bot on its homeserver. One goroutine at a time may use it.
//
// Give its methods a context that ends only when the program ends. If it ends
// while the key store works, the Client is of no use after it, see ErrStore. A
// short timeout for one Send or Next would need a new Open each time.
type Client struct {
	login   Login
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

	wedgedLock sync.Mutex
	wedged     []wedged
}

// ErrLoggedIn says that the folder has a login already.
var ErrLoggedIn = errors.New("this folder has a login already")

// LogIn makes a new device of the bot account and saves it in the folder. The
// password is not saved. A folder that has a key store and no login is refused:
// a new store must never get an old device, nor the other way around.
func LogIn(ctx context.Context, dir, homeserver, user, password string) error {
	for _, name := range []string{loginFile, cryptoFile} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return fmt.Errorf("%w: %s", ErrLoggedIn, name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	client, err := newHTTP(homeserver)
	if err != nil {
		return err
	}
	got, err := client.Login(ctx, &mautrix.ReqLogin{
		Type:                     mautrix.AuthTypePassword,
		Identifier:               mautrix.UserIdentifier{Type: mautrix.IdentifierTypeUser, User: user},
		Password:                 password,
		InitialDeviceDisplayName: deviceName,
	})
	if err != nil {
		return fmt.Errorf("log in: %w", err)
	}
	if got == nil || got.UserID.String() != user {
		return errors.New("log in: the homeserver answered for another user")
	}
	return SaveLogin(dir, Login{Homeserver: homeserver, User: user, Device: got.DeviceID.String(), Token: got.AccessToken})
}

// SaveLogin writes the login of a new device, with a new pickle key.
func SaveLogin(dir string, l Login) error {
	l.Pickle = make([]byte, 32)
	if _, err := rand.Read(l.Pickle); err != nil {
		return err
	}
	return statefile.Writer{Sync: (*os.File).Sync}.Save(filepath.Join(dir, loginFile), l)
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
	return mautrix.NewClient(homeserver, "", "")
}

// Open opens the folder of a bot. It makes no request. Only one Client can have
// the folder at a time.
func Open(ctx context.Context, dir string, o Options) (_ *Client, err error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("others can open the folder %s: run chmod 700 on it", dir)
	}
	c := &Client{owner: id.UserID(o.Owner), step: o.Step, denied: map[id.SenderKey]time.Time{}}
	if c.step == nil {
		c.step = func(string) {}
	}
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	if c.lock, err = openPrivate(filepath.Join(dir, lockFile)); err != nil {
		return nil, err
	}
	if err = statefile.Lock(c.lock, statefile.IsHeld); err != nil {
		return nil, fmt.Errorf("another program uses this folder: %w", err)
	}
	b, err := strict.ReadFile(filepath.Join(dir, loginFile), loginFile, 1<<16)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &c.login); err != nil {
		return nil, fmt.Errorf("%s is damaged", loginFile) // the error could have the token
	}
	if c.http, err = newHTTP(c.login.Homeserver); err != nil {
		return nil, err
	}
	c.http.Client.Transport = guard{c}
	c.http.UserID, c.http.DeviceID = id.UserID(c.login.User), id.DeviceID(c.login.Device)
	c.http.AccessToken = c.login.Token
	if err = c.openStore(ctx, filepath.Join(dir, cryptoFile)); err != nil {
		return nil, fmt.Errorf("open %s: %w", cryptoFile, err)
	}
	return c, nil
}

// guard refuses each request while the transaction of a batch is open. The
// library should make none there. If one gets here after an update of the
// library, the batch fails, and no key is lost.
type guard struct{ c *Client }

func (g guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if g.c.saving.Load() {
		err := errors.New("a request inside of the transaction of the keys")
		g.c.store.note(err)
		return nil, err
	}
	return http.DefaultTransport.RoundTrip(r)
}

func openPrivate(path string) (*os.File, error) {
	// #nosec G304 -- the folder of the bot is operator configuration.
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
}

func (c *Client) openStore(ctx context.Context, path string) error {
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
	for _, table := range []string{removedTable, noDeviceTable} {
		if _, err = c.db.Exec(ctx, table); err != nil {
			return err
		}
	}
	if known, err := c.store.FindDeviceID(ctx); err != nil {
		return err
	} else if known != "" && known != c.http.DeviceID {
		return errors.New("the keys belong to another device than the login")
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
	if err = c.mach.Load(ctx); err != nil {
		return err
	}
	if err = c.loadCrossSigning(ctx); err != nil {
		return err
	}
	return c.store.failure()
}

// Close ends the use of the folder.
func (c *Client) Close() {
	if c.db != nil {
		_ = c.db.Close()
	}
	if c.lock != nil {
		statefile.Release(c.lock)
	}
}

// ErrStore says that the key store could not read or save something. The Client is of no
// use after it, because the library may have in memory what is not on disk.
// Open the folder again, best in a new process.
var ErrStore = errors.New("the key store failed")

// check returns the first error of the store since Open, for ever.
func (c *Client) check() error {
	if c.broken == nil {
		if err := c.store.failure(); err != nil {
			c.broken = fmt.Errorf("%w: %w", ErrStore, err)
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
// on after a stop halfway. The password is needed only to replace the
// cross-signing keys of an older device.
func (c *Client) Setup(ctx context.Context, password string) error {
	if err := c.check(); err != nil {
		return err
	}
	own, err := c.queryOwn(ctx)
	if err != nil {
		return err
	}
	device, known := own.DeviceKeys[c.http.UserID][c.http.DeviceID]
	switch {
	case !known && c.mach.GetAccount().Shared:
		return errors.New("the homeserver has lost the keys of this device")
	case known && device.Keys.GetEd25519(c.http.DeviceID) != c.mach.OwnIdentity().SigningKey:
		return errors.New("the homeserver has other keys for this device")
	case known && !c.mach.GetAccount().Shared:
		// the keys arrived, but the answer to that did not, or the process ended
		// before it was saved. the private parts were saved before the upload.
		account := c.mach.GetAccount()
		account.Internal.MarkKeysAsPublished()
		account.Shared = true
		if err = c.store.PutAccount(ctx, account); err != nil {
			return errors.Join(c.check(), err)
		}
	case !known:
		if err = c.mach.ShareKeys(ctx, 0); err != nil {
			return fmt.Errorf("upload the keys of the device: %w", err)
		}
	}
	text, err := c.store.GetSecret(ctx, seedsName)
	if err != nil {
		return err
	}
	if text == "" {
		// saved before the upload, so that a stop between the two loses nothing.
		keys, err := c.mach.GenerateCrossSigningKeys()
		if err != nil {
			return err
		}
		b, err := json.Marshal(keys.Seeds())
		if err != nil {
			return err
		}
		if err = c.store.PutSecret(ctx, seedsName, string(b)); err != nil {
			return err
		}
	}
	if err = c.loadCrossSigning(ctx); err != nil {
		return err
	}
	master := own.MasterKeys[c.http.UserID]
	if master.FirstKey().String() != c.MasterKey() {
		if err = c.publish(ctx, password); err != nil {
			return fmt.Errorf("upload the cross-signing keys: %w", err)
		}
	}
	if err = c.mach.SignOwnDevice(ctx, c.mach.OwnIdentity()); err != nil {
		return fmt.Errorf("sign the device: %w", err)
	}
	return c.check()
}

func (c *Client) publish(ctx context.Context, password string) error {
	keys, err := c.seeds(ctx)
	if err != nil {
		return err
	}
	return c.mach.PublishCrossSigningKeys(ctx, keys, func(ui *mautrix.RespUserInteractive) any {
		return &mautrix.ReqUIAuthLogin{
			BaseAuthData: mautrix.BaseAuthData{Type: mautrix.AuthTypePassword, Session: ui.Session},
			User:         c.http.UserID.String(),
			Password:     password,
		}
	})
}

func (c *Client) seeds(ctx context.Context) (*crypto.CrossSigningKeysCache, error) {
	text, err := c.store.GetSecret(ctx, seedsName)
	if err != nil {
		return nil, err
	}
	var seeds crypto.CrossSigningSeeds
	if err = json.Unmarshal([]byte(text), &seeds); err != nil {
		return nil, errors.New("the cross-signing keys are damaged")
	}
	keys, err := seeds.Decode()
	return &keys, err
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
		return nil, fmt.Errorf("ask for keys: %w", err)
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

// Homeserver is the address that the bot logged in at.
func (c *Client) Homeserver() string { return c.login.Homeserver }
