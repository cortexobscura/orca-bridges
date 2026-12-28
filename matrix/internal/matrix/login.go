package matrix

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"

	"maunium.net/go/mautrix"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
)

// Login is login.json: what the bot needs to be the same device again.
type Login struct {
	Homeserver string `json:"homeserver"`
	User       string `json:"user"`
	// Device is chosen here and saved before the login, so that a stop in the
	// middle does not leave a device behind that nobody knows.
	Device string `json:"device"`
	// Token is secret. It is empty until the login is done.
	Token string `json:"token"`
	// Pickle encrypts the private parts of the key store. It lies next to the
	// store, so it is no protection on this computer.
	Pickle []byte `json:"pickle"`
	// MasterKey is the public key of the bot. It is there when Setup was done.
	MasterKey string `json:"master_key,omitempty"`
	// Old has the devices from before, until the homeserver has forgotten them.
	Old []OldDevice `json:"old,omitempty"`
}

// OldDevice is a device of the bot whose keys are lost. The token can be lost too.
type OldDevice struct {
	Device string `json:"device"`
	Token  string `json:"token,omitempty"`
}

// Secrets returns the secret words of login.json. No answer may have one in it.
func Secrets(dir string) (list []string, err error) {
	l, _, err := readLogin(dir)
	if list = append(list, l.Token, base64.StdEncoding.EncodeToString(l.Pickle)); err != nil {
		return nil, err
	}
	for _, old := range l.Old {
		list = append(list, old.Token)
	}
	return slices.DeleteFunc(list, func(s string) bool { return s == "" }), nil
}

func (l Login) save(dir string) error {
	return statefile.Writer{Sync: (*os.File).Sync}.Save(filepath.Join(dir, loginFile), l)
}

func readLogin(dir string) (l Login, found bool, err error) {
	b, err := strict.ReadFile(filepath.Join(dir, loginFile), loginFile, 1<<16)
	if errors.Is(err, fs.ErrNotExist) {
		return l, false, nil
	}
	if err != nil {
		return l, false, err
	}
	if strict.Decode(b, &l) != nil || l.Homeserver == "" || l.User == "" || l.Device == "" || len(l.Pickle) == 0 {
		return Login{}, false, fmt.Errorf("%s is damaged", loginFile) // the error could have the token
	}
	return l, true, nil
}

// The ways in which a login is missing or refused.
var (
	ErrLoggedIn  = errors.New("this folder has a login already")
	ErrNoLogin   = errors.New("the bot is not logged in")
	ErrLostStore = errors.New("the keys of this login are lost")
	ErrToken     = errors.New("the homeserver does not take the login of the bot any more")
	ErrPassword  = errors.New("the homeserver refused the password")
	ErrOther     = errors.New("the folder belongs to another bot or homeserver")
)

// refusal says when an error means that the login is gone.
func refusal(err error) error {
	if errors.Is(err, mautrix.MUnknownToken) {
		return fmt.Errorf("%w: %w", ErrToken, err)
	}
	return err
}

// Password gives the password of the bot account. It is called only when the
// homeserver needs it, and the password is never saved.
type Password func(context.Context) (string, error)

// Known is a password that is there already.
func Known(password string) Password {
	return func(context.Context) (string, error) { return password, nil }
}

func (p Password) ask(ctx context.Context) (string, error) {
	if p == nil {
		return "", errors.New("the password of the bot is needed")
	}
	return p(ctx)
}

// LogIn makes a new device of the bot account and saves it in the folder. It
// goes on with the same device after a stop halfway. The order of the saves:
//
//  1. the name of the device, with no token
//  2. its keys, which no homeserver has yet
//  3. the token, after the login under this name
//
// So a folder with a token always had a store. When it has none now, or one of
// another device, the store is lost, and the bot gets a new device: a new store
// must never get an old device, nor the other way around. The old devices are
// remembered for DropOld.
func LogIn(ctx context.Context, dir, homeserver, user string, password Password, o Options) error {
	if _, err := newHTTP(homeserver); err != nil {
		return err
	}
	lock, err := lockFolder(dir)
	if err != nil {
		return err
	}
	defer func() {
		if lock != nil {
			statefile.Release(lock)
		}
	}()
	l, found, err := readLogin(dir)
	if err != nil {
		return err
	}
	if found && (l.Homeserver != homeserver || l.User != user) {
		return ErrOther
	}
	stored, err := storedDevice(ctx, filepath.Join(dir, cryptoFile))
	if err != nil {
		return fmt.Errorf("read %s: %w", cryptoFile, err)
	}
	if found && l.Token != "" && stored == l.Device {
		return ErrLoggedIn
	}
	word, err := password.ask(ctx)
	if err != nil {
		return err
	}
	if !found || l.Token != "" {
		old := l.Old
		if found {
			old = append(old, OldDevice{l.Device, l.Token})
		}
		l = Login{Homeserver: homeserver, User: user, Device: rand.Text(), Old: old}
	}
	if stored != "" && stored != l.Device &&
		!slices.ContainsFunc(l.Old, func(o OldDevice) bool { return o.Device == stored }) {
		l.Old = append(l.Old, OldDevice{Device: stored})
	}
	handed := lock
	lock = nil
	c, err := prepare(ctx, dir, l, stored == l.Device, handed, o)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.LogInAgain(ctx, Known(word))
}

// prepare saves a login with no token yet, and then the keys of its device. It
// takes over the lock.
func prepare(ctx context.Context, dir string, l Login, hasStore bool, lock *os.File, o Options) (*Client, error) {
	if err := l.plan(dir, hasStore); err != nil {
		statefile.Release(lock)
		return nil, err
	}
	o.step()("planned")
	c, err := open(ctx, dir, l, lock, o)
	if err != nil {
		return nil, err
	}
	if err = c.store.PutAccount(ctx, c.mach.GetAccount()); err != nil {
		c.Close()
		return nil, err
	}
	c.step("store")
	return c, nil
}

func (l *Login) plan(dir string, hasStore bool) error {
	if len(l.Pickle) == 0 {
		l.Pickle = make([]byte, 32)
		if _, err := rand.Read(l.Pickle); err != nil {
			return err
		}
	}
	if err := l.save(dir); err != nil || hasStore {
		return err
	}
	// nobody can read what is there without the login that it had.
	for _, end := range []string{"-wal", "-shm", ""} {
		if err := os.Remove(filepath.Join(dir, cryptoFile+end)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// storedDevice returns the name of the device whose keys are in a store, or
// nothing. It makes no store.
func storedDevice(ctx context.Context, path string) (name string, err error) {
	if _, err = os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	where := url.URL{Scheme: "file", OmitHost: true, Path: path, RawQuery: "_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", where.String())
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	return deviceIn(ctx, db)
}

func deviceIn(ctx context.Context, db *sql.DB) (name string, err error) {
	made := false
	err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE name='crypto_account')").Scan(&made)
	if err != nil || !made {
		return "", err
	}
	err = db.QueryRowContext(ctx, "SELECT device_id FROM crypto_account").Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return name, err
}

// LogInAgain logs in under the name that the device has already, and with the
// same keys. It is for a login that the homeserver does not take any more.
func (c *Client) LogInAgain(ctx context.Context, password Password) error {
	word, err := password.ask(ctx)
	if err != nil {
		return err
	}
	client, err := newHTTP(c.login.Homeserver)
	if err != nil {
		return err
	}
	got, err := client.Login(ctx, &mautrix.ReqLogin{
		Type:                     mautrix.AuthTypePassword,
		Identifier:               mautrix.UserIdentifier{Type: mautrix.IdentifierTypeUser, User: c.login.User},
		Password:                 word,
		DeviceID:                 c.http.DeviceID,
		InitialDeviceDisplayName: deviceName,
	})
	switch {
	case errors.Is(err, mautrix.MForbidden):
		return fmt.Errorf("log in: %w", ErrPassword)
	case err != nil:
		return fmt.Errorf("log in: %w", err)
	case got == nil || got.AccessToken == "":
		return errors.New("log in: the homeserver sent no login")
	case got.UserID != c.http.UserID || got.DeviceID != c.http.DeviceID:
		client.AccessToken = got.AccessToken
		_, _ = client.Logout(ctx)
		return errors.New("log in: the homeserver answered for another user or device")
	}
	c.step("logged in")
	c.login.Token, c.http.AccessToken = got.AccessToken, got.AccessToken
	if err = c.login.save(c.dir); err != nil {
		return err
	}
	c.step("login")
	return nil
}

// SaveLogin makes the folder of a device that is logged in already. Only a test
// has such a login.
func SaveLogin(ctx context.Context, dir string, l Login) error {
	lock, err := lockFolder(dir)
	if err != nil {
		return err
	}
	token := l.Token
	l.Token = ""
	c, err := prepare(ctx, dir, l, false, lock, Options{})
	if err != nil {
		return err
	}
	defer c.Close()
	c.login.Token = token
	return c.login.save(dir)
}

// DropOld logs out the devices that the bot had before it lost their keys. It
// asks for the password only when a login of such a device is lost too.
func (c *Client) DropOld(ctx context.Context, password Password) error {
	if len(c.login.Old) == 0 {
		return nil
	}
	there, err := c.devices(ctx)
	if err != nil {
		return err
	}
	for _, old := range slices.Clone(c.login.Old) {
		if slices.Contains(there, old.Device) && old.Device != c.login.Device {
			if err = c.drop(ctx, old, password); err != nil {
				return fmt.Errorf("log out an old device of the bot: %w", err)
			}
		}
		c.step("old")
		c.login.Old = slices.DeleteFunc(slices.Clone(c.login.Old), func(o OldDevice) bool { return o == old })
		if err = c.login.save(c.dir); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) drop(ctx context.Context, old OldDevice, password Password) error {
	if old.Token != "" {
		client, err := newHTTP(c.login.Homeserver)
		if err != nil {
			return err
		}
		client.AccessToken = old.Token
		if _, err = client.Logout(ctx); err == nil {
			return nil
		} else if !errors.Is(err, mautrix.MUnknownToken) {
			return err
		}
	}
	body, err := c.deleteDevice(ctx, old.Device, nil)
	if !isStatus(err, http.StatusUnauthorized) || errors.Is(err, mautrix.MUnknownToken) {
		return refusal(err)
	}
	var ui mautrix.RespUserInteractive
	if json.Unmarshal(body, &ui) != nil || ui.Session == "" {
		return err
	}
	word, err := password.ask(ctx)
	if err != nil {
		return err
	}
	if _, err = c.deleteDevice(ctx, old.Device, c.proof(ui.Session, word)); isStatus(err, http.StatusUnauthorized) {
		return ErrPassword
	}
	return err
}

// deleteDevice also returns the answer. The function of the library does not, and
// without the session in it there is no second try with the password.
func (c *Client) deleteDevice(ctx context.Context, device string, auth any) ([]byte, error) {
	return c.http.MakeFullRequest(ctx, mautrix.FullRequest{
		Method: http.MethodDelete, URL: c.http.BuildClientURL("v3", "devices", device),
		RequestJSON: &mautrix.ReqDeleteDevice[any]{Auth: auth}, SensitiveContent: auth != nil,
	})
}

func isStatus(err error, code int) bool {
	failed, ok := errors.AsType[mautrix.HTTPError](err)
	return ok && failed.IsStatus(code)
}

// devices returns the names of all devices of the bot account.
func (c *Client) devices(ctx context.Context) (names []string, err error) {
	got, err := c.http.GetDevicesInfo(ctx)
	if err != nil {
		return nil, fmt.Errorf("ask for the devices of the bot: %w", refusal(err))
	}
	if got == nil {
		return nil, errors.New("ask for the devices of the bot: the homeserver sent nothing")
	}
	for _, d := range got.Devices {
		names = append(names, d.DeviceID.String())
	}
	return names, nil
}
