package bridge

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

// Folder is the data folder: config.json, state.json, login.json and crypto.db.
type Folder struct {
	dir    string
	config Config
	// shared is one folder for all data folders of this user.
	shared string
	step   func(string)
	// pairTime is how long a pairing can take.
	pairTime time.Duration
	word     string
	deaf     bool
	// tokenWaits is the variable of that name, or what a test has in its place.
	tokenWaits []time.Duration
}

// Options are for tests. The zero value is right for a user.
type Options struct {
	// Shared is the folder for the locks of the accounts.
	Shared string
	// PairTime is in the place of the 10 minutes for a pairing.
	PairTime time.Duration
	// Word is in the place of the random word that ends a pairing.
	Word string
	// Deaf leaves out Orca and all that goes to the owner. What came in stays in the
	// state then, where a proof can look at it.
	Deaf bool
	// TokenWaits is in the place of the pauses after a refused login.
	TokenWaits []time.Duration
	// Step is called after each save and request, with its name.
	Step func(string)
}

// Open checks the folder and reads config.json. It changes nothing.
func Open(dir string, o Options) (*Folder, error) {
	syscall.Umask(0o077)
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be a folder that only you can open: run chmod 700 on it", dir)
	}
	for _, name := range []string{configFile, stateFile, "login.json", "crypto.db", "crypto.db-wal", "crypto.db-shm"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("%s must be a file that only you can read: run chmod 600 on it", filepath.Join(dir, name))
		}
	}
	c, err := loadConfig(dir)
	if err != nil {
		return nil, err
	}
	if o.Shared == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return nil, err
		}
		o.Shared = filepath.Join(cache, "kali-matrix")
	}
	if o.Step == nil {
		o.Step = func(string) {}
	}
	if o.PairTime == 0 {
		o.PairTime = pairTime
	}
	if o.TokenWaits == nil {
		o.TokenWaits = tokenWaits
	}
	return &Folder{dir: dir, config: c, shared: o.Shared, step: o.Step, pairTime: o.PairTime, word: o.Word, deaf: o.Deaf, tokenWaits: o.TokenWaits}, nil
}

func (f *Folder) options() matrix.Options {
	return matrix.Options{Owner: f.config.Owner, Step: f.step}
}

var errSetup = errors.New("the setup of the bot is not complete: run kali-matrix setup")

// OnePassword reads a password up to the end of its line.
func OnePassword(in io.Reader) (string, error) {
	text, err := bufio.NewReader(io.LimitReader(in, 4096)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if text = strings.TrimRight(text, "\r\n"); text == "" {
		return "", errors.New("there is no password")
	}
	return text, nil
}

// Setup logs the bot in, makes its keys and signs its device, one time. After a
// stop halfway it goes on. password is called at most once, and only when the
// homeserver needs it.
func (f *Folder) Setup(ctx context.Context, password matrix.Password, out io.Writer) error {
	unlock, err := f.lock("setup")
	if err != nil {
		return err
	}
	defer unlock()
	s, err := f.loadState()
	if err != nil {
		return err
	}
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format+"\n", args...) }
	ask := sync.OnceValues(func() (string, error) { return password(ctx) })
	once := func(context.Context) (string, error) { return ask() }

	changed := true
	err = matrix.LogIn(ctx, f.dir, f.config.Homeserver, f.config.Bot, once, f.options())
	if errors.Is(err, matrix.ErrLoggedIn) {
		changed, err = false, nil
	}
	if err != nil {
		return explain(err)
	}
	c, err := matrix.Open(ctx, f.dir, f.options())
	if err != nil {
		return explain(err)
	}
	defer c.Close()
	did, err := c.Setup(ctx, once)
	if errors.Is(err, matrix.ErrToken) {
		say("the homeserver has ended the login of the bot. it logs in again, with the same keys.")
		if err = c.LogInAgain(ctx, once); err == nil {
			_, err = c.Setup(ctx, once)
		}
		did = true
	}
	if err != nil {
		return explain(err)
	}
	f.leaveRooms(ctx, c, &s, say, s.Leave...)
	if err = c.DropOld(ctx, once); err != nil {
		return fmt.Errorf("the setup is complete, but the bot still has an old device. run setup again, or log it out in a client: %w", err)
	}
	if changed || did {
		say("the bot is logged in, and its device is signed.")
	} else {
		say("the setup is complete already. nothing was changed.")
	}
	say("device:     %s\nmaster key: %s", c.Device(), c.MasterKey())
	if n, err := c.Others(ctx); err != nil {
		return err
	} else if n > 0 {
		say("the account of the bot has %d more device(s), which the bridge does not use. log out in a client each one that you do not know.", n)
	}
	if !f.fits(s.Pairing, c.MasterKey()) {
		say("next: kali-matrix pair")
	}
	return nil
}

// explain says what to do about an error of the login.
func explain(err error) error {
	switch {
	case errors.Is(err, matrix.ErrOther):
		return fmt.Errorf("%w than config.json says. correct config.json, or use a new folder for another bot", err)
	case errors.Is(err, matrix.ErrDamaged):
		return fmt.Errorf("%w: see \"when something is lost\" in README.md", err)
	case errors.Is(err, matrix.ErrLostStore), errors.Is(err, matrix.ErrNoLogin), errors.Is(err, matrix.ErrToken):
		return fmt.Errorf("%w: run kali-matrix setup", err)
	}
	return err
}

// fits reports whether a pairing is with the owner of config.json and with this
// key of the bot. One of an older version has no word, so nobody knows which
// messages are from before it.
func (f *Folder) fits(p *pairing, botKey string) bool {
	return p != nil && p.Owner == f.config.Owner && botKey != "" && p.BotKey == botKey && p.Word != ""
}

const leaveTime = 10 * time.Second

// leaveRooms leaves rooms of an earlier or a failed pairing, and refuses invites,
// also after ctrl-c. What it cannot leave stays in the state for the next start. It
// returns how many rooms it left.
func (f *Folder) leaveRooms(ctx context.Context, c interface {
	Leave(ctx context.Context, room string) error
}, s *state, say func(string, ...any), rooms ...string) (left int) {
	if len(rooms) == 0 {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaveTime)
	defer cancel()
	for _, room := range rooms {
		if err := c.Leave(ctx, room); err != nil {
			say("the bot could not leave a room. the next setup or pair tries again: %v", err)
			continue
		}
		f.step("left")
		s.stays(room)
		left++
	}
	if err := f.saveState(*s); err != nil {
		say("%v", err)
	}
	return left
}
