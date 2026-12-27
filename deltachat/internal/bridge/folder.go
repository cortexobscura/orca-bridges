package bridge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const connectTime = time.Minute

// Folder is the data folder: config.json, state.json, accounts/ and core/.
type Folder struct {
	dir    string
	config Config
	// shared is one folder for all data folders of this user.
	shared string

	// The tests replace these.
	fetch func(ctx context.Context, dir string) (string, error)
	start func(binary, accounts string) (Core, error)
	sync  func(*os.File) error // a real one takes some milliseconds
}

// Open checks the folder and reads config.json. It changes nothing.
func Open(dir string) (*Folder, error) {
	syscall.Umask(0o077)
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be a folder that only you can open: chmod 700", dir)
	}
	c, err := loadConfig(dir)
	if err != nil {
		return nil, err
	}
	shared, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	return &Folder{dir: dir, config: c, shared: filepath.Join(shared, "kali-delta"), fetch: deltachat.Fetch, sync: (*os.File).Sync,
		start: func(binary, accounts string) (Core, error) { return deltachat.Start(binary, accounts) }}, nil
}

func (f *Folder) accounts() string { return filepath.Join(f.dir, "accounts") }

func (f *Folder) coreDir() string { return filepath.Join(f.dir, "core", deltachat.Version()) }

var errNoAccount = errors.New("there is no complete account yet: run kali-delta setup")

// findCore returns the path of the pinned core. Its digest is checked at a start.
func (f *Folder) findCore() (string, error) {
	binary, err := deltachat.Path(f.coreDir())
	if err == nil {
		_, err = os.Stat(binary)
	}
	if err != nil {
		return "", fmt.Errorf("the pinned core is not there: run kali-delta setup: %w", err)
	}
	return binary, nil
}

// startError says if a new try can help. The system can refuse a file or a process
// for a moment, but a missing file or a wrong digest stays.
func startError(err error) error {
	if _, ok := errors.AsType[syscall.Errno](err); ok && !errors.Is(err, fs.ErrNotExist) {
		return unclear{err}
	}
	return Stop{err}
}

// open starts core, but does not go online. The account is 0 when there is none
// yet. It first removes all invites, so that a crash in a pairing leaves none.
func (f *Folder) open(ctx context.Context) (c Core, account uint32, configured bool, err error) {
	binary, err := f.findCore()
	if err != nil {
		return nil, 0, false, startError(err)
	}
	started, err := f.start(binary, f.accounts())
	if err != nil {
		return nil, 0, false, startError(err)
	}
	defer func() {
		if err != nil {
			started.Stop()
		}
	}()
	ids, err := started.AccountIDs(ctx)
	if err != nil || len(ids) == 0 {
		return started, 0, false, err
	}
	if len(ids) > 1 {
		return nil, 0, false, Stop{fmt.Errorf("the accounts folder has %d accounts and not one", len(ids))}
	}
	if configured, err = started.IsConfigured(ctx, ids[0]); err == nil && configured {
		err = started.WithdrawInvites(ctx, ids[0])
	}
	return started, ids[0], configured, err
}

// Setup downloads core and makes the account of the bot, one time. After a stop
// halfway it goes on with the same account.
func (f *Folder) Setup(ctx context.Context, out io.Writer) error {
	unlock, err := f.lock("")
	if err != nil {
		return err
	}
	defer unlock()
	for _, dir := range []string{f.accounts(), f.coreDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if _, err := f.fetch(ctx, f.coreDir()); err != nil {
		return err
	}
	c, account, configured, err := f.open(ctx)
	if err != nil {
		return err
	}
	defer c.Stop()
	if configured {
		_, err = fmt.Fprintln(out, "the account is there already. nothing was changed. a new relay in config.json has no effect on it. run takes a new name, avatar and bio.")
		return err
	}
	if account == 0 {
		if account, err = c.AddAccount(ctx); err != nil {
			return err
		}
	}
	// Core adds two chats of its own when "bot" comes after the transport. So a
	// configured account always has all of these.
	for _, kv := range [][2]string{{"bot", "1"}, {"displayname", f.config.DisplayName}} {
		if err := c.SetConfig(ctx, account, kv[0], kv[1]); err != nil {
			return err
		}
	}
	if err := c.AddTransport(ctx, account, "dcaccount:"+f.config.Relay); err != nil {
		return fmt.Errorf("the relay %s made no account. setup can run again: %w", f.config.Relay, err)
	}
	_, err = fmt.Fprintf(out, "the bot has an account on %s. next: kali-delta pair\n", f.config.Relay)
	return err
}

// firstLook waits until core has read the inbox. At its first connection an
// account starts at the end of the inbox, so a handshake that comes before that
// is lost for good, and the owner could never send the code.
func firstLook(ctx context.Context, events <-chan deltachat.Event, wait time.Duration) error {
	end := time.After(wait)
	for {
		select {
		case e, ok := <-events:
			if !ok {
				return ended(ctx)
			}
			if e.Kind == deltachat.ImapInboxIdle {
				return nil
			}
		case <-end:
			return errors.New("there is no connection to the relay, so no invite was made. look at the network and run kali-delta pair again")
		case <-ctx.Done():
			return ended(ctx)
		}
	}
}

// Pair finds the owner and saves it. An owner from before stays until the new
// code was right. terminal gets the link and the code, and out all else.
func (f *Folder) Pair(ctx context.Context, terminal, out io.Writer) error {
	unlock, err := f.lock("")
	if err != nil {
		return err
	}
	defer unlock()
	s, err := f.loadState()
	if err != nil {
		return err
	}
	if s.Owner != nil {
		free, err := f.lockAccount(*s.Owner)
		if err != nil {
			return err
		}
		defer free()
	}
	c, account, configured, err := f.open(ctx)
	if err != nil {
		return err
	}
	defer c.Stop()
	if !configured {
		return errNoAccount
	}
	if s.Owner != nil {
		if _, err := fmt.Fprintln(out, "there is an owner already. it stays until a new code was right."); err != nil {
			return err
		}
	}
	listening, cancel := context.WithCancel(ctx)
	defer cancel()
	events := Listen(listening, c, account)
	if err := c.StartIO(ctx, account); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out, "connecting to the relay"); err != nil {
		return err
	}
	if err := firstLook(ctx, events, connectTime); err != nil {
		return err
	}
	o, err := Invite(ctx, c, account, events, func(link, code string, until time.Time) error {
		_, err := fmt.Fprintf(terminal, "\ninvite link:\n%s\n\ncode: %s\n\n"+
			"open the link in Delta Chat, and send the code as the first message before %s.\n"+
			"if the chat takes no message and still says \"establishing connection\" after a minute, open the same link again.\n"+
			"whoever has both can become the owner, so show them to nobody.\n\n", link, code, until.Format("15:04"))
		return err
	}, func(text string) { _, _ = fmt.Fprintln(out, text) })
	if err != nil {
		return err
	}
	s.adopt(o)
	if err := f.saveState(s); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "paired. the link and the code do not work any more.")
	return err
}

func when(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// Status says what is there, with no secret. It does not go online. ready is
// false when something is missing.
func (f *Folder) Status(ctx context.Context, out io.Writer) (ready bool, err error) {
	say := func(name, format string, args ...any) {
		if err == nil {
			_, err = fmt.Fprintf(out, "%-9s %s\n", name+":", fmt.Sprintf(format, args...))
		}
	}
	say("relay", "%s", f.config.Relay)
	say("name", "%s", f.config.DisplayName)
	if pic, problem := f.readAvatar(); problem != "" {
		say("avatar", "%s", problem)
	} else if pic.digest == "" {
		say("avatar", "none")
	} else {
		say("avatar", "the file is good")
	}
	if what := f.config.missing(); what != "" {
		say("orca", "not ready for run: %s", what)
	} else {
		say("orca", "the settings are there")
	}
	s, stateErr := f.loadState()
	if stateErr != nil {
		return false, stateErr
	}
	if s.Avatar != nil && s.Avatar.Refused {
		say("avatar", "core refused the file at the last start of run")
	}
	if s.Owner != nil {
		since := ""
		if len(s.Outbox) > 0 {
			since = " since " + when(s.Outbox[0].At)
		}
		say("waiting", "%d for the bot, %d for the owner%s", len(s.Queue), len(s.Outbox), since)
		if s.Open != nil {
			say("open", "the bot has a question since %s", when(s.Open.Sent))
		}
		if s.Outage != nil {
			say("outage", "the bot cannot be reached since %s", when(s.Outage.Since))
		}
		say("last in", "%s", when(s.LastMessage))
		say("last out", "%s", when(s.LastDelivery))
		if s.GivenUp > 0 {
			say("lost", "%d for the owner that could not be delivered", s.GivenUp)
		}
	}
	unlock, lockErr := f.lock("")
	if errors.Is(lockErr, errActive) {
		say("account", "in use. it and the key of the owner are checked at each start of the bridge")
		return s.Owner != nil && f.config.missing() == "", err
	}
	if errors.Is(lockErr, errRunning) {
		say("account", "not checked, because another kali-delta works in this folder now")
		return false, err
	}
	if lockErr != nil {
		return false, lockErr
	}
	defer unlock()

	// Core would make a new and empty accounts folder.
	if _, statErr := os.Stat(f.accounts()); errors.Is(statErr, fs.ErrNotExist) {
		say("account", "not there. run kali-delta setup")
		return false, err
	}
	c, account, configured, openErr := f.open(ctx)
	if openErr != nil {
		return false, openErr
	}
	defer c.Stop()
	say("core", "%s", deltachat.Version())
	if !configured {
		say("account", "not complete. run kali-delta setup")
		return false, err
	}
	say("account", "ready")
	if s.Owner == nil {
		say("owner", "none. run kali-delta pair")
		return false, err
	}
	switch checkErr := s.Owner.Check(ctx, c, account); {
	case errors.Is(checkErr, errOtherOwner):
		say("owner", "%v. run kali-delta pair", checkErr)
		return false, err
	case errors.Is(checkErr, errNoKey):
		say("owner", "%v", checkErr)
		return false, err
	case checkErr != nil:
		return false, checkErr
	}
	say("owner", "paired, and the key is the same")
	return true, err
}
