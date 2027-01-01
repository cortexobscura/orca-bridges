package matrixtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/cortexobscura/orca-bridges/matrix/internal/bridge"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

// These proofs use the setup, the pairing and the status of the real program,
// with a folder for each. Only the terminal and the client of the owner are not
// real.
func (e Env) bridgeProofs() []Proof {
	list := []Proof{
		{Name: "7 setup, and a second one that changes nothing", Run: e.setUp},
		{Name: "7 a login that the homeserver has ended", Run: e.endedLogin},
		{Name: "7 a lost store that is found in pair", Run: e.lostInPair},
		{Name: "8 the rooms that are not right, and then the right one", Run: e.wrongRooms},
		{Name: "8 a homeserver that does not take the refusal of an invite", Run: e.leaveRefused},
		{Name: "8 a failed leave loses no message", Run: e.leaveAsks},
		{Name: "8 a third member while the owner looks for the key", Run: e.lateMember},
		{Name: "8 a wrong key", Run: e.wrongKey},
		{Name: "8 a pairing that is stopped", Run: func(ctx context.Context) error { return e.stopped(ctx, false) }},
		{Name: "8 a pairing that takes too long", Run: func(ctx context.Context) error { return e.stopped(ctx, true) }},
		{Name: "8 the same key again, also with no state file", Run: e.pairAgain},
		{Name: "8 a changed master key", Run: e.changedKey},
		{Name: "8 an old key comes back when the state file is lost", Run: e.oldKeyAgain},
		{Name: "8 the last key comes back after a reset", Run: e.lastKeyAgain},
		{Name: "8 an invite that is named two times", Run: e.invitedTwice},
		{Name: "8 two processes at once", Run: e.twoAtOnce},
		{Name: "8 the status sees a key store that is not right", Run: e.badStore},
		{Name: "8 the status sees what the homeserver says", Run: e.badAnswers},
		{Name: "8 another bot, homeserver or owner in config.json", Run: e.otherConfig},
	}
	for _, what := range []string{"crypto.db", "an empty crypto.db", "the crypto.db of another device", "login.json", "both"} {
		list = append(list, Proof{Name: "7 a lost store: " + what, Run: func(ctx context.Context) error { return e.lostStore(ctx, what, "") }})
	}
	for _, step := range []string{"planned", "login", "signed", "old"} {
		list = append(list, Proof{Name: fmt.Sprintf("7 a lost store, and killed after %q", step),
			Run: func(ctx context.Context) error { return e.lostStore(ctx, "crypto.db", step) }})
	}
	for _, step := range []string{"planned", "store", "logged in", "login", "device keys", "seeds", "identity", "signed"} {
		list = append(list, Proof{Name: fmt.Sprintf("7 setup killed after %q", step),
			Run: func(ctx context.Context) error { return e.killedSetup(ctx, step) }})
	}
	for _, step := range []string{"rooms noted", "joined", "proved", "paired", "left"} {
		list = append(list, Proof{Name: fmt.Sprintf("8 pair killed after %q", step),
			Run: func(ctx context.Context) error { return e.killedPair(ctx, step) }})
	}
	return list
}

// place is a data folder of kali-matrix.
type place struct {
	e           Env
	dir, shared string
	owner       *party
	bot         *party    // the account, with no device
	log         io.Writer // of the bridge, or nil
}

func (e Env) place(ctx context.Context) (_ *place, err error) {
	x := &place{e: e}
	if x.owner, err = e.person(ctx, "owner"); err != nil {
		return nil, err
	}
	if x.bot, err = e.account(ctx, "bot"); err != nil {
		return nil, err
	}
	if _, err = x.bot.Logout(ctx); err != nil { // the registration has made a device
		return nil, err
	}
	top, err := os.MkdirTemp("", "matrix-proof-")
	if err != nil {
		return nil, err
	}
	x.dir, x.shared = filepath.Join(top, "bot"), filepath.Join(top, "shared")
	if err = os.Mkdir(x.dir, 0o700); err != nil {
		return nil, err
	}
	return x, x.config(e.URL, x.bot.UserID, x.owner.UserID)
}

func (x *place) config(homeserver string, bot, owner id.UserID) error {
	program, err := orcaScript(filepath.Dir(x.dir))
	if err != nil {
		return err
	}
	b, err := json.Marshal(obj{"homeserver": homeserver, "bot": bot, "owner": owner,
		"bot_id": orcaBot, "mailbox_workspace": orcaWorkspace, "orca_bin": program})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(x.dir, "config.json"), b, 0o600)
}

func (x *place) end() { _ = os.RemoveAll(filepath.Dir(x.dir)) }

func (x *place) open(o bridge.Options) (*bridge.Folder, error) {
	o.Shared = x.shared
	return bridge.Open(x.dir, o)
}

// ready is a place whose setup is complete.
func (e Env) ready(ctx context.Context) (*place, error) {
	x, err := e.place(ctx)
	if err == nil {
		_, err = x.setup(ctx, x.bot.password)
	}
	return x, err
}

var errAsked = errors.New("it asked for a password that it does not need")

// setup runs it. With no password, it must not ask for one.
func (x *place) setup(ctx context.Context, password string) (string, error) {
	f, err := x.open(bridge.Options{})
	if err != nil {
		return "", err
	}
	asked := 0
	var out bytes.Buffer
	err = f.Setup(ctx, func(context.Context) (string, error) {
		if asked++; password == "" || asked > 1 {
			return "", errAsked
		}
		return password, nil
	}, &out)
	if password != "" && strings.Contains(out.String()+fmt.Sprint(err), password) {
		return "", errors.New("the password is on the screen")
	}
	return out.String(), err
}

// files returns all that is in the folder, with the time of each change.
func (x *place) files() (map[string]string, error) {
	got := map[string]string{}
	err := filepath.WalkDir(x.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		var b []byte
		if !d.IsDir() {
			if b, err = os.ReadFile(path); err != nil { // #nosec G122 G304 -- a file of this proof
				return err
			}
		}
		got[path] = fmt.Sprint(info.Mode(), info.ModTime().UnixNano(), " ", string(b))
		return nil
	})
	return got, err
}

// changed names the files that are not the same in both, and nothing of their content.
func (x *place) changed(before, after map[string]string) (names []string) {
	all := maps.Clone(before)
	maps.Copy(all, after)
	for _, path := range slices.Sorted(maps.Keys(all)) {
		old, was := before[path]
		now, is := after[path]
		if was == is && old == now {
			continue
		}
		name, err := filepath.Rel(x.dir, path)
		if err != nil {
			name = filepath.Base(path)
		}
		names = append(names, name)
	}
	return names
}

// status runs it, and checks that it tells no name. It must change nothing in the
// folder, which this can see when no other process works there.
func (x *place) status(ctx context.Context, ready bool, want ...string) error {
	f, err := x.open(bridge.Options{})
	if err != nil {
		return err
	}
	busy, err := bridge.Running(x.dir)
	if err != nil {
		return err
	}
	before, err := x.files()
	if err != nil {
		return err
	}
	var out bytes.Buffer
	got, err := f.Status(ctx, &out)
	text := out.String()
	after, filesErr := x.files()
	if filesErr != nil {
		return fmt.Errorf("the folder after the status: %w", filesErr)
	}
	if names := x.changed(before, after); !busy.Held && len(names) > 0 {
		return fmt.Errorf("the status has changed the folder: %q", names)
	}
	if err != nil || got != ready {
		return fmt.Errorf("the status: ready is %v, not %v, %w:\n%s", got, ready, orNil(err), text)
	}
	for _, w := range want {
		if !strings.Contains(text, w) {
			return fmt.Errorf("the status does not say %q:\n%s", w, text)
		}
	}
	secrets := []string{"@", "!", x.owner.UserID.String(), x.bot.UserID.String()}
	if l, err := x.login(); err == nil && l.Token != "" {
		secrets = append(secrets, l.Token)
	}
	for _, s := range secrets {
		if strings.Contains(text, s) {
			return fmt.Errorf("the status shows a name or a secret:\n%s", text)
		}
	}
	return nil
}

func (x *place) login() (l matrix.Login, err error) {
	b, err := os.ReadFile(filepath.Join(x.dir, "login.json"))
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	return l, err
}

// record is what state.json has.
type bridgeRecord struct {
	Pairing *struct {
		matrix.Pairing
		BotKey string `json:"bot_key"`
	} `json:"pairing"`
	Leave []string `json:"leave"`
}

func (x *place) record() (r bridgeRecord, err error) {
	b, err := os.ReadFile(filepath.Join(x.dir, "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	return r, err
}

// paired checks the saved pairing, and that the bot is in this one room alone.
func (x *place) paired(ctx context.Context, room id.RoomID, key string) error {
	r, err := x.record()
	if err != nil {
		return err
	}
	if r.Pairing == nil || r.Pairing.Room != room.String() || r.Pairing.MasterKey != key ||
		r.Pairing.Owner != x.owner.UserID.String() || len(r.Leave) > 0 {
		return errors.New("the saved pairing is not the right one")
	}
	return x.in(ctx, room)
}

// in checks the rooms of the bot, as the homeserver has them.
func (x *place) in(ctx context.Context, want ...id.RoomID) error {
	c, err := x.client()
	if err != nil {
		return err
	}
	got, err := c.JoinedRooms(ctx)
	if err != nil {
		return err
	}
	slices.Sort(got.JoinedRooms)
	slices.Sort(want)
	if !slices.Equal(got.JoinedRooms, want) {
		return fmt.Errorf("the bot is in %d rooms, and not in the %d right ones", len(got.JoinedRooms), len(want))
	}
	return nil
}

// client uses the login of the bot, for questions that the program does not ask.
func (x *place) client() (*mautrix.Client, error) {
	l, err := x.login()
	if err != nil {
		return nil, err
	}
	return mautrix.NewClient(x.e.URL, x.bot.UserID, l.Token)
}

// devices checks that the bot has these devices and no other one, and that the
// first one has keys on the homeserver, with the signature of the identity.
func (x *place) devices(ctx context.Context, want ...string) error {
	c, err := x.client()
	if err != nil {
		return err
	}
	got, err := c.GetDevicesInfo(ctx)
	if err != nil {
		return err
	}
	var names []string
	for _, d := range got.Devices {
		names = append(names, d.DeviceID.String())
	}
	first := want[0]
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		return fmt.Errorf("the bot has %d devices, and not the %d right ones", len(names), len(want))
	}
	keys, err := c.QueryKeys(ctx, &mautrix.ReqQueryKeys{DeviceKeys: mautrix.DeviceKeysRequest{x.bot.UserID: {}}})
	if err != nil {
		return err
	}
	device := keys.DeviceKeys[x.bot.UserID][id.DeviceID(first)]
	if len(device.Signatures[x.bot.UserID]) != 2 {
		return errors.New("the device of the bot is not signed")
	}
	return nil
}

// session is a pairing that runs, with a person at its terminal.
type session struct {
	lock  sync.Mutex
	text  bytes.Buffer
	typed chan string
	ended chan error
	stop  func()
}

func (s *session) Write(b []byte) (int, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.text.Write(b)
}

func (s *session) shown() string {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.text.String()
}

func (s *session) line(ctx context.Context) (string, error) {
	select {
	case text := <-s.typed:
		return text, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// sees waits for a text on the screen.
func (s *session) sees(text string) error {
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if strings.Contains(s.shown(), text) {
			return nil
		}
		select {
		case err := <-s.ended:
			return fmt.Errorf("the pairing ended before %q: %w", text, orNil(err))
		default:
		}
	}
	return fmt.Errorf("the screen never had %q:\n%s", text, s.shown())
}

func (s *session) end() error {
	select {
	case err := <-s.ended:
		return err
	case <-time.After(30 * time.Second):
		return errors.New("the pairing does not end")
	}
}

const (
	waits = "now open a new direct"
	asks  = "paste it here"
	// this is there only when the bot has a key from before.
	saysNo = "type no and press enter"
	// after this comes the word that ends the pairing.
	asksWord = "write this word into the room"
)

// confirm writes the word of the terminal into the room, and waits for the end.
func (x *place) confirm(ctx context.Context, s *session, room id.RoomID) error {
	const last = "does not go to the bot."
	if err := s.sees(last); err != nil {
		return err
	}
	_, after, _ := strings.Cut(s.shown(), asksWord)
	_, after, _ = strings.Cut(after, "\n\n")
	word, _, _ := strings.Cut(strings.TrimSpace(after), "\n")
	// a client knows the device of the bot, also when it is a new one.
	if err := x.owner.catchUp(ctx); err != nil {
		return err
	}
	if _, err := x.owner.tell(ctx, room, x.bot.UserID, " "+strings.ToUpper(word)+"\n"); err != nil {
		return err
	}
	return s.end()
}

func (x *place) pair(ctx context.Context, o bridge.Options) (*session, error) {
	f, err := x.open(o)
	if err != nil {
		return nil, err
	}
	s := &session{typed: make(chan string, 5), ended: make(chan error, 1)}
	ctx, s.stop = context.WithCancel(ctx)
	go func() { s.ended <- f.Pair(ctx, s.line, s) }()
	return s, nil
}

// pairWith goes the whole way. With an empty key, the person says that the key of
// the last pairing is still right.
func (x *place) pairWith(ctx context.Context, key string) (id.RoomID, error) {
	s, err := x.pair(ctx, bridge.Options{})
	if err != nil {
		return "", err
	}
	defer s.stop()
	if err = s.sees(waits); err != nil {
		return "", err
	}
	room, err := x.owner.room(ctx, x.bot.UserID)
	if err != nil {
		return "", err
	}
	if err = s.sees(asks); err != nil {
		return room, err
	}
	taken := key
	if key == "" {
		key, taken = "no", x.owner.master()
		if !strings.Contains(s.shown(), saysNo) || !strings.Contains(s.shown(), taken) {
			return room, fmt.Errorf("it does not ask about the saved key:\n%s", s.shown())
		}
	}
	s.typed <- key
	if err = x.confirm(ctx, s, room); err != nil {
		return room, err
	}
	if _, after, _ := strings.Cut(s.shown(), "paired. "); !strings.Contains(after, taken) {
		return room, errors.New("it does not show the key that it took")
	}
	return room, nil
}

func (x *place) member(ctx context.Context, room id.RoomID) (string, error) {
	state, err := x.owner.State(ctx, room)
	if err != nil {
		return "", err
	}
	evt := state[event.StateMember][x.bot.UserID.String()]
	if evt == nil {
		return "", nil
	}
	how, _ := evt.Content.Raw["membership"].(string)
	return how, nil
}

func (e Env) setUp(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	e.URL = p.URL
	x, err := e.place(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	if err = x.status(ctx, false, "run kali-matrix setup"); err != nil {
		return err
	}
	if _, err = x.setup(ctx, "wrong"); !errors.Is(err, matrix.ErrPassword) {
		return fmt.Errorf("a wrong password: %w", orNil(err))
	}
	if err = x.status(ctx, false, "not complete. run kali-matrix setup"); err != nil {
		return err
	}
	p.lie("/login", func(o obj) { o["device_id"] = "OTHER" })
	if _, err = x.setup(ctx, x.bot.password); err == nil || !strings.Contains(err.Error(), "another user or device") {
		return fmt.Errorf("a login for another device: %w", orNil(err))
	}
	if l, err := x.login(); err != nil || l.Token != "" {
		return fmt.Errorf("the login for another device is saved: %w", orNil(err))
	}
	p.lie("/login", func(obj) {})
	out, err := x.setup(ctx, x.bot.password)
	if err != nil {
		return err
	}
	first, err := x.login()
	if err != nil {
		return err
	}
	if first.MasterKey == "" || !strings.Contains(out, first.MasterKey) || strings.Contains(out, first.Token) {
		return errors.New("setup does not show the master key, or it shows the token")
	}
	if err = x.devices(ctx, first.Device); err != nil {
		return err
	}
	if err = x.status(ctx, false, "complete, as device "+first.Device, first.MasterKey, "not paired", "it takes the login"); err != nil {
		return err
	}
	err = filepath.WalkDir(x.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path) // #nosec G122 G304 -- a file of this proof
		if err == nil && bytes.Contains(b, []byte(x.bot.password)) {
			err = fmt.Errorf("the password is in %s", d.Name())
		}
		if info, err2 := d.Info(); err2 != nil || info.Mode().Perm() != 0o600 {
			err = errors.Join(err, err2, fmt.Errorf("others can read %s", d.Name()))
		}
		return err
	})
	if err != nil {
		return err
	}
	before, calls := first, len(p.calls(""))
	if out, err = x.setup(ctx, ""); err != nil {
		return named("a second setup", err)
	}
	if !strings.Contains(out, "nothing was changed") || !strings.Contains(out, first.MasterKey) {
		return fmt.Errorf("the second setup says: %s", out)
	}
	for _, c := range p.calls("")[calls:] {
		if !strings.HasSuffix(c.path, "/keys/query") && !strings.HasSuffix(c.path, "/devices") {
			return fmt.Errorf("the second setup makes a request to %s", c.path)
		}
	}
	after, err := x.login()
	if err != nil {
		return err
	}
	if a, b := fmt.Sprint(before), fmt.Sprint(after); a != b {
		return errors.New("the second setup changed the login")
	}
	return x.devices(ctx, first.Device)
}

func (x *place) child(ctx context.Context, command, answer, step string) (killed bool, err error) {
	return spawn(ctx, x.dir, step, 1, x.env(command, answer)...)
}

func (x *place) env(command, answer string) []string {
	return []string{childCommand + "=" + command, childShared + "=" + x.shared, childAnswer + "=" + answer}
}

// commandChild is kali-matrix in a process of its own. The answer is what the
// person types.
func commandChild(ctx context.Context, dir, command string, step func(string)) error {
	f, err := bridge.Open(dir, bridge.Options{Shared: os.Getenv(childShared), Step: step, Word: childWord, Deaf: command == "run"})
	if err != nil {
		return err
	}
	answer := func(ctx context.Context) (string, error) {
		if text := os.Getenv(childAnswer); text != "" {
			return text, nil
		}
		<-ctx.Done()
		return "", ctx.Err()
	}
	if command == "setup" {
		return f.Setup(ctx, answer, os.Stdout)
	}
	if command == "run" || command == "loop" { // the first one is deaf
		return f.Run(ctx, slog.New(slog.NewTextHandler(os.Stdout, nil)))
	}
	return f.Pair(ctx, answer, os.Stdout)
}

func (e Env) killedSetup(ctx context.Context, step string) error {
	x, err := e.place(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	if killed, err := x.child(ctx, "setup", x.bot.password, step); err != nil || !killed {
		return fmt.Errorf("the child was not killed: %w", orNil(err))
	}
	first, err := x.login()
	if err != nil {
		return err
	}
	password := x.bot.password
	if first.Token != "" {
		password = "" // the login is done, so nothing needs it any more
	}
	if _, err = x.setup(ctx, password); err != nil {
		return named("setup again", err)
	}
	if err = x.devices(ctx, first.Device); err != nil {
		return err
	}
	room, err := x.pairWith(ctx, x.owner.master())
	if err != nil {
		return err
	}
	if err = x.works(ctx, room); err != nil {
		return err
	}
	// all of the matrix side is right, and the settings for orca are not there.
	config := fmt.Appendf(nil, `{"homeserver":%q,"bot":%q,"owner":%q}`, e.URL, x.bot.UserID, x.owner.UserID)
	if err = os.WriteFile(filepath.Join(x.dir, "config.json"), config, 0o600); err != nil {
		return err
	}
	return x.status(ctx, false, `"bot_id" is not set`)
}

// works checks that the bot of the program can do its work: the owner reads its
// text, and it reads the one of the owner.
func (x *place) works(ctx context.Context, room id.RoomID) error {
	if err := x.paired(ctx, room, x.owner.master()); err != nil {
		return err
	}
	if err := x.status(ctx, true, "the settings are there", "the same as at the pairing", "encrypted, with the owner and the bot alone"); err != nil {
		return err
	}
	texts, sealed, err := x.owner.reads(ctx, room, x.bot.UserID)
	if err != nil || sealed != 1 || len(texts) != 1 {
		return fmt.Errorf("the owner reads %d of %d texts: %w", len(texts), sealed, orNil(err))
	}
	r, err := x.record()
	if err != nil {
		return err
	}
	b := &bot{dir: x.dir, pair: r.Pairing.Pairing}
	if err = b.open(ctx, x.owner); err != nil {
		return err
	}
	defer b.Close()
	sent, err := x.owner.tell(ctx, room, x.bot.UserID, "one")
	if err != nil {
		return err
	}
	return b.expect(ctx, sent, passed)
}

// lostStore checks that a lost store always means a new device, and that the old
// one is gone after it. With a step, the second setup is killed there.
func (e Env) lostStore(ctx context.Context, what, step string) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	if _, err = x.pairWith(ctx, x.owner.master()); err != nil {
		return err
	}
	before, err := x.login()
	if err != nil {
		return err
	}
	for _, name := range []string{"crypto.db", "crypto.db-wal", "crypto.db-shm", "login.json"} {
		if isLogin := name == "login.json"; what != "both" && isLogin != (what == "login.json") {
			continue
		}
		if err = os.Remove(filepath.Join(x.dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if what == "an empty crypto.db" {
		if err = os.WriteFile(filepath.Join(x.dir, "crypto.db"), nil, 0o600); err != nil {
			return err
		}
	}
	if what == "the crypto.db of another device" {
		if err = x.takeStoreOf(ctx, e); err != nil {
			return err
		}
	}
	password := x.bot.password
	if step != "" {
		if killed, err := x.child(ctx, "setup", password, step); err != nil || !killed {
			return fmt.Errorf("the child was not killed: %w", orNil(err))
		}
		if step == "signed" || step == "old" {
			password = "" // the old device goes with its own login
		}
	}
	out, err := x.setup(ctx, password)
	if err != nil {
		return err
	}
	after, err := x.login()
	if err != nil {
		return err
	}
	if after.Device == before.Device || after.MasterKey == before.MasterKey || len(after.Old) > 0 {
		return errors.New("the new store has the old device or the old identity")
	}
	if what == "both" {
		// nothing here knows the old device any more, so setup can only say it.
		if !strings.Contains(out, "1 more device") {
			return fmt.Errorf("setup does not tell of the other device: %s", out)
		}
		err = x.devices(ctx, after.Device, before.Device)
	} else {
		err = x.devices(ctx, after.Device)
	}
	if err != nil {
		return err
	}
	if err = x.status(ctx, false, "paired with older keys of the bot"); err != nil {
		return err
	}
	// the new identity has not signed the owner, so the owner must prove the key.
	room, err := x.pairWith(ctx, x.owner.master())
	if err != nil {
		return err
	}
	return x.works(ctx, room)
}

// takeStoreOf puts the whole key store of another bot into this folder.
func (x *place) takeStoreOf(ctx context.Context, e Env) error {
	other, err := e.ready(ctx)
	if other != nil {
		defer other.end()
	}
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(other.dir, "crypto.db"))
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(x.dir, "crypto.db"), b, 0o600) // #nosec G703 -- a file of this proof
}

func (e Env) lostInPair(ctx context.Context) error {
	x, err := e.place(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	fails := func(want string) error {
		s, err := x.pair(ctx, bridge.Options{})
		if err != nil {
			return err
		}
		defer s.stop()
		if err = s.end(); err == nil || !strings.Contains(err.Error(), want) {
			return fmt.Errorf("want %q: %w", want, orNil(err))
		}
		return nil
	}
	if err = named("with no setup", fails("run kali-matrix setup")); err != nil {
		return err
	}
	if _, err = x.setup(ctx, x.bot.password); err != nil {
		return err
	}
	for _, end := range []string{"", "-wal", "-shm"} {
		if err = os.Remove(filepath.Join(x.dir, "crypto.db"+end)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err = named("with no store", fails(matrix.ErrLostStore.Error())); err != nil {
		return err
	}
	if _, err = os.Stat(filepath.Join(x.dir, "crypto.db")); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("pair made a new store for the old device")
	}
	if err = os.WriteFile(filepath.Join(x.dir, "crypto.db"), nil, 0o600); err != nil {
		return err
	}
	if err = named("with an empty store", fails(matrix.ErrLostStore.Error())); err != nil {
		return err
	}
	if err = x.takeStoreOf(ctx, e); err != nil {
		return err
	}
	return named("with the store of another device", fails(matrix.ErrLostStore.Error()))
}

func (e Env) endedLogin(ctx context.Context) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	if _, err = x.pairWith(ctx, x.owner.master()); err != nil {
		return err
	}
	before, err := x.login()
	if err != nil {
		return err
	}
	c, err := x.client()
	if err != nil {
		return err
	}
	old, err := c.JoinedRooms(ctx)
	if err != nil {
		return err
	}
	if _, err = c.Logout(ctx); err != nil {
		return err
	}
	if err = x.status(ctx, false, "it does not take the login of the bot any more"); err != nil {
		return err
	}
	s, err := x.pair(ctx, bridge.Options{})
	if err != nil {
		return err
	}
	defer s.stop()
	if err = s.end(); !errors.Is(err, matrix.ErrToken) {
		return fmt.Errorf("pair with a login that is gone: %w", orNil(err))
	}
	if _, err = x.setup(ctx, x.bot.password); err != nil {
		return err
	}
	after, err := x.login()
	if err != nil {
		return err
	}
	if after.Device != before.Device || after.MasterKey != before.MasterKey || after.Token == before.Token {
		return errors.New("the new login is not the same device with the same keys")
	}
	if err = x.devices(ctx, after.Device); err != nil {
		return err
	}
	if err = x.paired(ctx, old.JoinedRooms[0], x.owner.master()); err != nil {
		return named("the pairing after the new login", err)
	}
	if err = x.owner.catchUp(ctx); err != nil {
		return err
	}
	room, err := x.pairWith(ctx, "")
	if err != nil {
		return err
	}
	return x.works(ctx, room)
}

// wrongRooms lets a stranger invite the bot, and then the owner to a room with no
// encryption and to one with a third member. The bot leaves each, and waits on.
func (e Env) wrongRooms(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	e.URL = p.URL
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	s, err := x.pair(ctx, bridge.Options{})
	if err != nil {
		return err
	}
	defer s.stop()
	if err = s.sees(waits); err != nil {
		return err
	}
	// the bot says that it refused an invite when it has, and not before.
	const refused = "refused an invite of somebody else"
	var early atomic.Bool
	p.lie("/leave", func(obj) {
		if strings.Contains(s.shown(), refused) {
			early.Store(true)
		}
	})
	foreign, err := stranger.room(ctx, x.bot.UserID)
	if err != nil {
		return err
	}
	if err = s.sees(refused); err != nil {
		return err
	}
	p.lie("/leave", func(obj) {})
	if early.Load() {
		return errors.New("the bot said that it refused an invite before it had")
	}
	state, err := stranger.State(ctx, foreign)
	if err != nil {
		return err
	}
	if how := state[event.StateMember][x.bot.UserID.String()]; how == nil || how.Content.Raw["membership"] != "leave" ||
		strings.Contains(s.shown(), "the bot is in the room") {
		return errors.New("the bot did not refuse the invite of the stranger")
	}
	plain, err := x.owner.CreateRoom(ctx, &mautrix.ReqCreateRoom{Preset: "trusted_private_chat", IsDirect: true, Invite: []id.UserID{x.bot.UserID}})
	if err != nil {
		return err
	}
	left := func(room id.RoomID, times int) error {
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			how, err := x.member(ctx, room)
			if err != nil {
				return err
			}
			if how == "leave" && strings.Count(s.shown(), "the bot leaves it") == times {
				return nil
			}
		}
		return errors.New("the bot stays")
	}
	if err = named("a room with no encryption", left(plain.RoomID, 1)); err != nil {
		return err
	}
	three, err := x.owner.room(ctx, x.bot.UserID, stranger.UserID)
	if err != nil {
		return err
	}
	if err = named("a room with a third member", left(three, 2)); err != nil {
		return err
	}
	room, err := x.owner.room(ctx, x.bot.UserID)
	if err != nil {
		return err
	}
	if err = s.sees(asks); err != nil {
		return err
	}
	for _, text := range []string{"", x.owner.master()[:42], " " + x.owner.master() + "\r\n"} {
		s.typed <- text
	}
	if err = x.confirm(ctx, s, room); err != nil {
		return err
	}
	return x.works(ctx, room)
}

// leaveRefused is a homeserver that answers a leave with an error, and shows the
// rooms of the bot as they are. The bot must not say that it refused the invite. It
// keeps the room in its state, pairs all the same, and tries again.
func (e Env) leaveRefused(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	e.URL = p.URL
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	how := func(room id.RoomID) (string, error) {
		state, err := stranger.State(ctx, room)
		if err != nil {
			return "", err
		}
		text, _ := state[event.StateMember][x.bot.UserID.String()].Content.Raw["membership"].(string)
		return text, nil
	}
	s, err := x.pair(ctx, bridge.Options{})
	if err != nil {
		return err
	}
	defer s.stop()
	if err = s.sees(waits); err != nil {
		return err
	}
	const failed = "the bot could not leave a room"
	var open []id.RoomID
	for i, code := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusInternalServerError} {
		p.refuse("/leave", code)
		room, err := stranger.room(ctx, x.bot.UserID)
		if err != nil {
			return err
		}
		open = append(open, room)
		for end := time.Now().Add(20 * time.Second); strings.Count(s.shown(), failed) <= i; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				return fmt.Errorf("after code %d, the bot did not say that it is still invited:\n%s", code, s.shown())
			}
		}
		r, err := x.record()
		if err != nil {
			return err
		}
		is, err := how(room)
		if err != nil {
			return err
		}
		if is != "invite" || !slices.Contains(r.Leave, room.String()) {
			return fmt.Errorf("after code %d, the bot has %q, and the state has %d rooms to leave", code, is, len(r.Leave))
		}
	}
	// the owner can pair all the same.
	room, err := x.owner.room(ctx, x.bot.UserID)
	if err != nil {
		return err
	}
	if err = s.sees(asks); err != nil {
		return err
	}
	s.typed <- x.owner.master()
	if err = x.confirm(ctx, s, room); err != nil {
		return err
	}
	if strings.Contains(s.shown(), "refused an invite") {
		return errors.New("the bot said that it refused an invite, and it did not")
	}
	r, err := x.record()
	if err != nil {
		return err
	}
	if r.Pairing == nil || len(r.Leave) != len(open) {
		return fmt.Errorf("the state has %d rooms to leave, not %d", len(r.Leave), len(open))
	}
	// another client of the bot refuses one invite. that room must not stay in the
	// state, also while the homeserver takes no leave.
	c, err := x.client()
	if err != nil {
		return err
	}
	p.refuse("/leave", 0)
	if _, err = c.LeaveRoom(ctx, open[0]); err != nil {
		return err
	}
	p.refuse("/leave", http.StatusForbidden)
	if _, err = x.setup(ctx, ""); err != nil {
		return err
	}
	if r, err = x.record(); err != nil {
		return err
	}
	if len(r.Leave) != len(open)-1 || slices.Contains(r.Leave, open[0].String()) {
		return errors.New("a room that the bot is not in any more is not taken out alone")
	}
	p.refuse("/leave", 0)
	if _, err = x.setup(ctx, ""); err != nil {
		return err
	}
	for _, room := range open {
		if is, err := how(room); err != nil || is != "leave" {
			return fmt.Errorf("the next start did not refuse the invite, the bot has %q: %w", is, orNil(err))
		}
	}
	return x.works(ctx, room)
}

// leaveAsks leaves a room that is not there while the key of a message waits at the
// homeserver. The bot asks with a sync then, which must not take the key away.
func (e Env) leaveAsks(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	owner, b, err := e.couple(ctx, p.URL)
	if b != nil {
		defer b.end()
	}
	if err != nil {
		return err
	}
	if err = b.quiet(ctx); err != nil {
		return err
	}
	sent, err := owner.tell(ctx, b.room, b.user, "one")
	if err != nil {
		return err
	}
	p.refuse("/leave", http.StatusNotFound)
	before := len(p.calls("/sync"))
	if err = b.Leave(ctx, "!gone:example.org"); err != nil {
		return fmt.Errorf("a room that is not there: %w", err)
	}
	if len(p.calls("/sync")) != before+1 {
		return errors.New("the bot did not ask, so this proves nothing")
	}
	// an answer that is not whole does not say that there is no invite.
	for _, answer := range []string{"{}", "null", `{"rooms":{}}`} {
		p.cut("/sync", func([]byte) []byte { return []byte(answer) })
		if err = b.Leave(ctx, "!gone:example.org"); err == nil {
			return fmt.Errorf("the bot takes %s for the list of its invites", answer)
		}
	}
	p.cut("/sync", func(b []byte) []byte { return b })
	return b.expect(ctx, sent, passed)
}

func (e Env) lateMember(ctx context.Context) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	s, err := x.pair(ctx, bridge.Options{})
	if err != nil {
		return err
	}
	defer s.stop()
	room, err := x.owner.room(ctx, x.bot.UserID)
	if err != nil {
		return err
	}
	if err = s.sees(asks); err != nil {
		return err
	}
	if _, err = x.owner.InviteUser(ctx, room, inviteOf(stranger)); err != nil {
		return err
	}
	s.typed <- x.owner.master()
	if err = s.end(); err == nil || !strings.Contains(err.Error(), "somebody else") {
		return fmt.Errorf("a third member: %w", orNil(err))
	}
	return x.nothing(ctx)
}

// nothing checks that a failed pairing leaves no pairing and no room.
func (x *place) nothing(ctx context.Context) error {
	r, err := x.record()
	if err != nil {
		return err
	}
	if r.Pairing != nil || len(r.Leave) > 0 {
		return errors.New("something is left in state.json")
	}
	return x.in(ctx)
}

func (e Env) wrongKey(ctx context.Context) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	right := x.owner.master()
	flipped := "A" + right[1:]
	if right[0] == 'A' {
		flipped = "B" + right[1:]
	}
	for what, key := range map[string]string{"one other letter": flipped, "the key of a stranger": stranger.master()} {
		if _, err = x.pairWith(ctx, key); !errors.Is(err, matrix.ErrOtherKey) {
			return fmt.Errorf("%s: %w", what, orNil(err))
		}
		if err = named(what, x.nothing(ctx)); err != nil {
			return err
		}
	}
	room, err := x.pairWith(ctx, right)
	if err != nil {
		return err
	}
	return x.works(ctx, room)
}

func (e Env) stopped(ctx context.Context, late bool) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	o := bridge.Options{}
	if late {
		o.PairTime = 4 * time.Second
	}
	// two invites at once. the bot looks at one, and must not forget the other.
	var rooms []id.RoomID
	for range 2 {
		room, err := x.owner.room(ctx, x.bot.UserID)
		if err != nil {
			return err
		}
		rooms = append(rooms, room)
	}
	s, err := x.pair(ctx, o)
	if err != nil {
		return err
	}
	defer s.stop()
	if err = s.sees(asks); err != nil {
		return err
	}
	want := "time for a pairing is over"
	if !late {
		s.stop()
		want = context.Canceled.Error()
	}
	if err = s.end(); err == nil || !strings.Contains(err.Error(), want) {
		return fmt.Errorf("want %q: %w", want, orNil(err))
	}
	for _, room := range rooms {
		if how, err := x.member(ctx, room); err != nil || how != "leave" {
			return fmt.Errorf("the bot is still there as %q: %w", how, orNil(err))
		}
	}
	return x.nothing(ctx)
}

// killedPair kills a pairing with two invites of the owner, and one of a stranger
// at the first step. The next start leaves all that is not the pairing.
func (e Env) killedPair(ctx context.Context, step string) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	who := []*party{x.owner, x.owner}
	if step == "rooms noted" {
		stranger, err := e.person(ctx, "stranger")
		if err != nil {
			return err
		}
		who = append(who, stranger)
	}
	var rooms []id.RoomID
	for _, p := range who {
		room, err := p.room(ctx, x.bot.UserID)
		if err != nil {
			return err
		}
		rooms = append(rooms, room)
	}
	// a child that is killed later waits for the word. the bot looks at one of the
	// rooms alone, and nobody knows which. it reads the word only after it has asked.
	ctx2, cancel := context.WithCancel(ctx)
	defer cancel()
	if step == "paired" {
		go func() {
			for ctx2.Err() == nil {
				for _, room := range rooms[:2] {
					_, _ = x.owner.tell(ctx2, room, x.bot.UserID, childWord)
				}
				time.Sleep(200 * time.Millisecond)
			}
		}()
	}
	answer := x.owner.master()
	if step == "left" {
		answer = x.owner.mach.OwnIdentity().SigningKey.String() // a wrong key
	}
	if killed, err := x.child(ctx, "pair", answer, step); err != nil || !killed {
		return fmt.Errorf("the child was not killed: %w", orNil(err))
	}
	cancel()
	c, err := x.client()
	if err != nil {
		return err
	}
	in, err := c.JoinedRooms(ctx)
	if err != nil {
		return err
	}
	if n := len(in.JoinedRooms); (n == 1) != (step != "rooms noted" && step != "left") || n > 1 {
		return fmt.Errorf("the kill came at another time, with %d rooms", n)
	}
	paired := step == "paired"
	waiting := len(rooms)
	if paired {
		waiting = 1
	}
	if err = x.status(ctx, paired, fmt.Sprintf("%d to leave", waiting)); err != nil {
		return err
	}
	if _, err = x.setup(ctx, ""); err != nil {
		return err
	}
	for i, room := range rooms {
		want := "leave"
		if paired && room == in.JoinedRooms[0] {
			want = "join"
		}
		state, err := who[i].State(ctx, room)
		if err != nil {
			return err
		}
		if evt := state[event.StateMember][x.bot.UserID.String()]; evt == nil || evt.Content.Raw["membership"] != want {
			return fmt.Errorf("after the next start, the bot has not done %q in room %d", want, i)
		}
	}
	if paired {
		if err = x.paired(ctx, in.JoinedRooms[0], x.owner.master()); err != nil {
			return err
		}
		return x.status(ctx, true)
	}
	if err = x.nothing(ctx); err != nil {
		return err
	}
	// the key was proved before the last kill, so the owner can take it again.
	key := x.owner.master()
	if step == "proved" {
		key = ""
	}
	room, err := x.pairWith(ctx, key)
	if err != nil {
		return err
	}
	return x.works(ctx, room)
}

// invitedTwice is a homeserver that names an invite two times in one answer, and
// that makes up one to the room of the pairing.
func (e Env) invitedTwice(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	e.URL = p.URL
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	var lock sync.Mutex
	var late []string
	joins, twice := 0, 0
	join := func(o obj) {
		lock.Lock()
		defer lock.Unlock()
		joins++
		// the bot does not have this answer yet. a kill now must not lose the room.
		if r, err := x.record(); err != nil || !slices.Contains(r.Leave, str(o, "room_id")) {
			late = append(late, str(o, "room_id"))
		}
	}
	p.lie("/join", join)
	var again string
	p.lie("/sync", func(o obj) {
		lock.Lock()
		defer lock.Unlock()
		rooms := sub(o, "rooms")
		if rooms == nil {
			rooms = obj{}
			o["rooms"] = rooms
		}
		invite := sub(rooms, "invite")
		if invite == nil {
			invite = obj{}
			rooms["invite"] = invite
		}
		for _, room := range invite {
			state := sub(room.(obj), "invite_state")
			events := list(state["events"])
			for _, one := range events {
				other := maps.Clone(one.(obj))
				other["sender"] = "@stranger:example.org"
				events = append(events, one, other)
			}
			state["events"] = events
			twice++
		}
		if again != "" {
			invite[again] = obj{"invite_state": obj{"events": []obj{{"type": "m.room.member", "sender": x.owner.UserID,
				"state_key": x.bot.UserID, "content": obj{"membership": "invite"}}}}}
		}
	})
	// two rooms at once that are not right. the bot looks at each, one time.
	for range 2 {
		if _, err = x.owner.CreateRoom(ctx, &mautrix.ReqCreateRoom{Preset: "trusted_private_chat", IsDirect: true, Invite: []id.UserID{x.bot.UserID}}); err != nil {
			return err
		}
	}
	first, err := x.pair(ctx, bridge.Options{})
	if err != nil {
		return err
	}
	defer first.stop()
	if err = first.sees(waits); err != nil {
		return err
	}
	for end := time.Now().Add(20 * time.Second); strings.Count(first.shown(), "the bot leaves it") < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			return fmt.Errorf("the bot did not look at both rooms:\n%s", first.shown())
		}
	}
	first.stop()
	if err = first.end(); !errors.Is(err, context.Canceled) {
		return fmt.Errorf("the first stop: %w", orNil(err))
	}
	if n := len(p.calls("/join")) - len(p.calls("/joined_rooms")); n != 2 {
		return fmt.Errorf("%d joins of two rooms", n)
	}
	room, err := x.pairWith(ctx, x.owner.master())
	if err != nil {
		return err
	}
	if err = x.works(ctx, room); err != nil {
		return err
	}
	lock.Lock()
	if joins != 3 || twice == 0 || len(late) > 0 {
		err = fmt.Errorf("%d joins of three rooms, %d answers with two invites, %d rooms that were joined before they were noted", joins, twice, len(late))
	}
	again = room.String()
	lock.Unlock()
	if err != nil {
		return err
	}
	s, err := x.pair(ctx, bridge.Options{})
	if err != nil {
		return err
	}
	defer s.stop()
	if err = s.sees("an invite to the room of the pairing from before"); err != nil {
		return err
	}
	s.stop()
	if err = s.end(); !errors.Is(err, context.Canceled) {
		return fmt.Errorf("a stop: %w", orNil(err))
	}
	return named("the pairing from before", x.paired(ctx, room, x.owner.master()))
}

func (e Env) pairAgain(ctx context.Context) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	first, err := x.pairWith(ctx, x.owner.master())
	if err != nil {
		return err
	}
	second, err := x.pairWith(ctx, "")
	if err != nil {
		return err
	}
	if first == second {
		return errors.New("this was no new room")
	}
	if err = x.paired(ctx, second, x.owner.master()); err != nil {
		return named("the old room", err)
	}
	if err = os.Remove(filepath.Join(x.dir, "state.json")); err != nil {
		return err
	}
	if err = x.status(ctx, false, "not paired. run kali-matrix pair"); err != nil {
		return err
	}
	third, err := x.pairWith(ctx, "")
	if err != nil {
		return named("with no state file", err)
	}
	r, err := x.record()
	if err != nil {
		return err
	}
	if r.Pairing == nil || r.Pairing.Room != third.String() || r.Pairing.MasterKey != x.owner.master() {
		return errors.New("the pairing after the loss of the state file is not the right one")
	}
	// nothing knows the room from before the loss.
	return x.in(ctx, second, third)
}

func (e Env) changedKey(ctx context.Context) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	old := x.owner.master()
	first, err := x.pairWith(ctx, old)
	if err != nil {
		return err
	}
	if err = x.owner.reset(ctx); err != nil {
		return err
	}
	if err = x.status(ctx, false, "CHANGED since the pairing"); err != nil {
		return err
	}
	if _, err = x.pairWith(ctx, old); !errors.Is(err, matrix.ErrOtherKey) {
		return fmt.Errorf("the old key: %w", orNil(err))
	}
	if err = named("the old pairing after a failed one", x.paired(ctx, first, old)); err != nil {
		return err
	}
	room, err := x.pairWith(ctx, x.owner.master())
	if err != nil {
		return err
	}
	return x.works(ctx, room)
}

// oldKeyAgain is a homeserver that shows a key which the owner has replaced. The
// bot signed that key once, so only its own record tells it from the last one.
func (e Env) oldKeyAgain(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	e.URL = p.URL
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	name := x.owner.UserID.String()
	var lock sync.Mutex
	var kept obj
	keep := func(o obj) {
		if sub(sub(o, "master_keys"), name) != nil {
			lock.Lock()
			defer lock.Unlock()
			kept = o
		}
	}
	p.lie("/keys/query", keep)
	if _, err = x.pairWith(ctx, x.owner.master()); err != nil {
		return err
	}
	p.lie("/keys/query", func(obj) {})
	if err = x.owner.reset(ctx); err != nil {
		return err
	}
	if _, err = x.pairWith(ctx, x.owner.master()); err != nil {
		return err
	}
	if err = os.Remove(filepath.Join(x.dir, "state.json")); err != nil {
		return err
	}
	p.lie("/keys/query", func(o obj) {
		if sub(sub(o, "master_keys"), name) == nil {
			return
		}
		lock.Lock()
		defer lock.Unlock()
		for _, kind := range []string{"master_keys", "self_signing_keys", "device_keys"} {
			sub(o, kind)[name] = sub(kept, kind)[name]
		}
	})
	s, err := x.pair(ctx, bridge.Options{})
	if err != nil {
		return err
	}
	defer s.stop()
	if err = s.sees(waits); err != nil {
		return err
	}
	if _, err = x.owner.room(ctx, x.bot.UserID); err != nil {
		return err
	}
	if err = s.sees(asks); err != nil {
		return err
	}
	// the key that the bot knows is the new one, and not the one that is shown.
	if !strings.Contains(s.shown(), x.owner.master()) {
		return errors.New("the bot does not know the last key")
	}
	s.typed <- "no"
	if err = s.sees("shows ANOTHER master key"); err != nil {
		return err
	}
	s.typed <- "no" // this is no answer any more
	if err = s.sees("paste it again"); err != nil {
		return err
	}
	s.typed <- x.owner.master() // the owner sees the right one in the client
	if err = s.end(); !errors.Is(err, matrix.ErrOtherKey) {
		return fmt.Errorf("the key from before the reset: %w", orNil(err))
	}
	return nil
}

// lastKeyAgain is a thief with a phone of the owner and the password. The owner
// has reset the identity, and the thief uploads the old one again. That is the
// key of the last pairing, so only the owner can tell the bot not to take it.
func (e Env) lastKeyAgain(ctx context.Context) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	old := x.owner.master()
	first, err := x.pairWith(ctx, old)
	if err != nil {
		return err
	}
	stolen := x.owner.mach.CrossSigningKeys
	if err = x.owner.reset(ctx); err != nil {
		return err
	}
	right := x.owner.master()
	if err = x.owner.publish(ctx, stolen); err != nil {
		return err
	}
	if err = x.owner.mach.SignOwnDevice(ctx, x.owner.mach.OwnIdentity()); err != nil {
		return err
	}
	if old == right || x.owner.master() != old {
		return errors.New("the old identity is not back, so this proves nothing")
	}
	s, err := x.pair(ctx, bridge.Options{})
	if err != nil {
		return err
	}
	defer s.stop()
	if err = s.sees(waits); err != nil {
		return err
	}
	if _, err = x.owner.room(ctx, x.bot.UserID); err != nil {
		return err
	}
	if err = s.sees(saysNo); err != nil {
		return err
	}
	if !strings.Contains(s.shown(), old) {
		return errors.New("it does not show the key that it knows")
	}
	const again = "neither no nor a whole master key"
	for i, text := range []string{"", "\r\n", "yes", "n", "NO", "no no", "not sure", old[:42]} {
		s.typed <- text
		for end := time.Now().Add(20 * time.Second); strings.Count(s.shown(), again) != i+1; time.Sleep(5 * time.Millisecond) {
			select {
			case err = <-s.ended:
				return fmt.Errorf("the pairing ended after %q: %w", text, orNil(err))
			default:
			}
			if time.Now().After(end) {
				return fmt.Errorf("it does not ask again after %q", text)
			}
		}
	}
	s.typed <- right
	if err = s.end(); !errors.Is(err, matrix.ErrOtherKey) {
		return fmt.Errorf("the right key, while the homeserver shows the old one: %w", orNil(err))
	}
	if strings.Contains(s.shown(), "paired. ") {
		return errors.New("it says that it is paired")
	}
	if err = named("the old pairing", x.paired(ctx, first, old)); err != nil {
		return err
	}
	// the owner resets once more, and now the thief is out.
	if err = x.owner.reset(ctx); err != nil {
		return err
	}
	room, err := x.pairWith(ctx, x.owner.master())
	if err != nil {
		return err
	}
	return x.works(ctx, room)
}

func (e Env) twoAtOnce(ctx context.Context) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, self) // #nosec G204 -- this program again
	cmd.Env = append(append(os.Environ(), childDir+"="+x.dir), x.env("pair", "")...)
	if err = cmd.Start(); err != nil {
		return err
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	pid := fmt.Sprintf("pair works in this folder now, as process %d", cmd.Process.Pid)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if h, err := bridge.Running(x.dir); err != nil {
			return err
		} else if h.Held && h.PID == cmd.Process.Pid {
			break
		}
		if time.Now().After(end) {
			return errors.New("the first process never had the folder")
		}
	}
	if err = x.status(ctx, false, pid, "it takes the login", "not paired"); err != nil {
		return err
	}
	both := func(what, want string) error {
		if _, err := x.setup(ctx, x.bot.password); err == nil || !strings.Contains(err.Error(), want) {
			return fmt.Errorf("%s, setup: %w", what, orNil(err))
		}
		s, err := x.pair(ctx, bridge.Options{})
		if err != nil {
			return err
		}
		defer s.stop()
		if err = s.end(); err == nil || !strings.Contains(err.Error(), want) {
			return fmt.Errorf("%s, pair: %w", what, orNil(err))
		}
		return nil
	}
	if err = both("the same folder", pid); err != nil {
		return err
	}
	folder := x.dir
	x.dir += "-copy"
	if err = os.CopyFS(x.dir, os.DirFS(folder)); err != nil {
		return err
	}
	if err = os.Chmod(x.dir, 0o700); err != nil { // #nosec G302 -- a folder
		return err
	}
	if err = both("a copy of the folder", "two copies must never run"); err != nil {
		return err
	}
	x.dir = folder
	if err = cmd.Process.Kill(); err != nil {
		return err
	}
	_ = cmd.Wait()
	_, err = x.setup(ctx, "")
	return named("after a kill of the first process", err)
}

// badStore puts something else in the place of the key store. The homeserver
// still finds all right, so only a look at the file tells.
func (e Env) badStore(ctx context.Context) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	if _, err = x.pairWith(ctx, x.owner.master()); err != nil {
		return err
	}
	if err = x.status(ctx, true, "the ones of this login"); err != nil {
		return err
	}
	path := filepath.Join(x.dir, "crypto.db")
	good, err := os.ReadFile(path) // #nosec G304 -- a file of this proof
	if err != nil {
		return err
	}
	if err = x.takeStoreOf(ctx, e); err != nil {
		return err
	}
	foreign, err := os.ReadFile(path) // #nosec G304 -- a file of this proof
	if err != nil {
		return err
	}
	pages := bytes.Clone(good)
	for i := 4096; i < len(pages); i++ {
		pages[i] = 'x'
	}
	for _, c := range []struct {
		what, want string
		data       []byte
	}{
		{"an empty one", matrix.ErrLostStore.Error(), []byte{}},
		{"the one of another device", matrix.ErrLostStore.Error(), foreign},
		{"garbage", matrix.ErrDamaged.Error(), []byte("this is no database, and it is longer than one header of sqlite is, which has 100 bytes, so that it looks at it")},
		{"the first page alone", matrix.ErrDamaged.Error(), good[:4096]},
		{"garbage after the first page", matrix.ErrDamaged.Error(), pages},
	} {
		if err = os.WriteFile(path, c.data, 0o600); err != nil {
			return err
		}
		if err = named(c.what, x.status(ctx, false, c.want, "the same as at the pairing")); err != nil {
			return err
		}
	}
	if err = os.Remove(path); err != nil {
		return err
	}
	if err = named("none", x.status(ctx, false, matrix.ErrLostStore.Error(), "run kali-matrix setup")); err != nil {
		return err
	}
	if err = os.WriteFile(path, good, 0o600); err != nil { // #nosec G703 -- a file of this proof
		return err
	}
	return named("the right one again", x.status(ctx, true))
}

// badAnswers is what the status must hear from the homeserver.
func (e Env) badAnswers(ctx context.Context) error {
	p := newProxy(e.URL)
	defer p.Close()
	e.URL = p.URL
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	room, err := x.pairWith(ctx, x.owner.master())
	if err != nil {
		return err
	}
	if err = x.status(ctx, true, "with 1 signed device"); err != nil {
		return err
	}
	// the bot has a device that its own identity did not sign.
	name := x.bot.UserID.String()
	p.lie("/keys/query", func(o obj) {
		for _, device := range sub(sub(o, "device_keys"), name) {
			for key := range sub(sub(device.(obj), "signatures"), name) {
				if key != "ed25519:"+str(device.(obj), "device_id") {
					delete(sub(sub(device.(obj), "signatures"), name), key)
				}
			}
		}
	})
	if err = named("the device of the bot is not signed", x.status(ctx, false, "no signed device")); err != nil {
		return err
	}
	p.lie("/keys/query", func(obj) {})

	// the bot knows that the one device of the owner was removed, so it cannot
	// come back with its old signature.
	b := &bot{dir: x.dir}
	if err = b.sql(ctx, "INSERT INTO orca_removed_key VALUES (?, ?)", x.owner.UserID, x.owner.mach.OwnIdentity().SigningKey); err != nil {
		return err
	}
	if err = named("a removed device", x.status(ctx, false, "no device that is signed")); err != nil {
		return err
	}
	if err = b.sql(ctx, "DELETE FROM orca_removed_key"); err != nil {
		return err
	}

	fresh, err := e.another(ctx, x.owner)
	if err != nil {
		return err
	}
	if err = named("one device of two is signed", x.status(ctx, true, "with 1 signed device")); err != nil {
		return err
	}
	if _, err = x.owner.Logout(ctx); err != nil {
		return err
	}
	x.owner.AccessToken = fresh.AccessToken
	if err = named("the last device is not signed", x.status(ctx, false, "no device that is signed")); err != nil {
		return err
	}
	if err = x.owner.sign(ctx, fresh); err != nil {
		return err
	}
	if err = named("it is signed now", x.status(ctx, true, "with 1 signed device")); err != nil {
		return err
	}

	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	if _, err = x.owner.InviteUser(ctx, room, inviteOf(stranger)); err != nil {
		return err
	}
	if err = named("a third member", x.status(ctx, false, "it has 3 members")); err != nil {
		return err
	}
	c, err := x.client()
	if err != nil {
		return err
	}
	if _, err = c.LeaveRoom(ctx, room); err != nil {
		return err
	}
	return named("the bot has left", x.status(ctx, false, "the bot is not in it any more"))
}

// otherConfig changes config.json under a folder that is complete.
func (e Env) otherConfig(ctx context.Context) error {
	x, err := e.ready(ctx)
	if x != nil {
		defer x.end()
	}
	if err != nil {
		return err
	}
	if _, err = x.pairWith(ctx, x.owner.master()); err != nil {
		return err
	}
	stranger, err := e.person(ctx, "stranger")
	if err != nil {
		return err
	}
	again := newProxy(e.URL)
	defer again.Close()
	for what, c := range map[string]struct {
		homeserver string
		bot        id.UserID
	}{
		"another bot":        {e.URL, stranger.UserID},
		"another homeserver": {again.URL, x.bot.UserID},
	} {
		if err = x.config(c.homeserver, c.bot, x.owner.UserID); err != nil {
			return err
		}
		before, err := x.login()
		if err != nil {
			return err
		}
		if err = named(what, x.status(ctx, false, matrix.ErrOther.Error())); err != nil {
			return err
		}
		if _, err = x.setup(ctx, x.bot.password); !errors.Is(err, matrix.ErrOther) {
			return fmt.Errorf("%s, setup: %w", what, orNil(err))
		}
		s, err := x.pair(ctx, bridge.Options{})
		if err != nil {
			return err
		}
		defer s.stop()
		if err = s.end(); !errors.Is(err, matrix.ErrOther) {
			return fmt.Errorf("%s, pair: %w", what, orNil(err))
		}
		if after, err := x.login(); err != nil || fmt.Sprint(before) != fmt.Sprint(after) {
			return fmt.Errorf("%s, and the login has changed: %w", what, orNil(err))
		}
		// also with no store, where the login would start anew.
		path := filepath.Join(x.dir, "crypto.db")
		if err = os.Rename(path, path+".away"); err != nil {
			return err
		}
		if _, err = x.setup(ctx, x.bot.password); !errors.Is(err, matrix.ErrOther) {
			return fmt.Errorf("%s, setup with no store: %w", what, orNil(err))
		}
		if err = os.Rename(path+".away", path); err != nil {
			return err
		}
	}
	if n := len(again.calls("")); n != 0 {
		return fmt.Errorf("the other homeserver got %d requests", n)
	}
	if err = x.config(e.URL, x.bot.UserID, stranger.UserID); err != nil {
		return err
	}
	if err = named("another owner", x.status(ctx, false, "paired with another owner than config.json says")); err != nil {
		return err
	}
	if err = x.config(e.URL, x.bot.UserID, x.owner.UserID); err != nil {
		return err
	}
	return named("the right config.json again", x.status(ctx, true))
}
