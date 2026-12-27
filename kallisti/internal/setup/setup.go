// Package setup asks a person for the few things that the bridge cannot find,
// finds the rest, and writes the configuration.
package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/bridge"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
)

// hello is what the bridge posts to learn its own name and id. The agent API
// has no other way to ask for them.
const hello = "this is the setup of a bridge. this account will answer here. now i wait for a code from my owner."

// Server is the part of the agent API that the setup uses.
type Server interface {
	ChannelList(ctx context.Context) ([]kallisti.Channel, error)
	History(ctx context.Context, channel, before int64) ([]kallisti.Message, bool, error)
	Post(ctx context.Context, channel, reply int64, text, nonce string) (kallisti.Message, error)
}

// Orca is the part of the Orca client that the setup uses.
type Orca interface {
	Bots(ctx context.Context) ([]orca.Bot, error)
	Workspaces(ctx context.Context) ([]orca.Workspace, bool, error)
}

// Setup is one run of the command.
type Setup struct {
	// Config is the absolute path of the file to write.
	Config string
	// Server and TokenFile are asked for when they are empty.
	Server, TokenFile string
	// OrcaBin goes into the configuration when it is not empty.
	OrcaBin string
	In      io.Reader
	Out     io.Writer
	// Flush drops the input that the terminal holds and that nobody read yet. It
	// is nil for an In that holds none.
	Flush func() error
	Dial  func(server, token string) (Server, error)
	Orca  Orca
	// Install starts the bridge now and at each login. It is nil on a system
	// where the bridge cannot do that. Installed says that it did so before.
	Install   func() error
	Installed bool

	poll, settle time.Duration
	now          func() time.Time
	in           *input
	// states are the state files of the bridges that must not run.
	states []string
	// last is the newest message that the setup saw in the channel.
	last int64
	// left says at the end what is still in the channel.
	left string
}

// file is the configuration that the setup writes. All else has a default.
type file struct {
	Server    string        `json:"server"`
	TokenFile string        `json:"token_file"`
	Username  string        `json:"username"`
	Channel   int64         `json:"channel_id"`
	Users     []bridge.User `json:"users"`
	Bot       string        `json:"bot_id"`
	Chat      string        `json:"chat_id"`
	Workspace string        `json:"mailbox_workspace"`
	StateFile string        `json:"state_file"`
	OrcaBin   string        `json:"orca_bin,omitempty"`
}

var errStopped = errors.New("the setup was stopped, and nothing was written")

// Run does the whole setup. The configuration is there completely or not at all.
func (s *Setup) Run(ctx context.Context) error {
	if s.poll == 0 {
		s.poll = 2 * time.Second
	}
	if s.settle == 0 {
		s.settle = 50 * time.Millisecond
	}
	if s.now == nil {
		// The wall clock, because the other one can stand still while a machine sleeps.
		s.now = func() time.Time { return time.Now().Round(0) }
	}
	s.in = readInput(s.In)
	defer func() {
		if s.left != "" {
			s.say("\n%s", s.left)
		}
	}()
	err := s.configure(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return errStopped
		}
		return err
	}
	return s.offerInstall(ctx)
}

func (s *Setup) configure(ctx context.Context) error {
	c := file{Chat: orca.NewChat, StateFile: statePath(s.Config), OrcaBin: s.OrcaBin}
	replace, err := s.checkOld(ctx, c.StateFile)
	if err != nil {
		return err
	}
	server, err := s.connect(ctx, &c)
	if err != nil {
		return err
	}
	channel, self, err := s.chooseAndPost(ctx, server, &c)
	if err != nil {
		return err
	}
	c.Username = self.Author
	owner, err := s.findOwner(ctx, server, channel, self)
	if err != nil {
		return err
	}
	c.Users = []bridge.User{{ID: owner, Role: "owner"}}
	if err = s.write(ctx, c, replace); err != nil {
		return err
	}
	s.say("\nthe configuration is written and checked: %s", clean(s.Config, pathChars))
	return nil
}

// statePath gives each configuration in a folder a state file of its own.
func statePath(config string) string {
	name := strings.TrimSuffix(filepath.Base(config), filepath.Ext(config))
	if name == "config" {
		return filepath.Join(filepath.Dir(config), "state.json")
	}
	return filepath.Join(filepath.Dir(config), name+".state.json")
}

// checkOld asks before a configuration is replaced, and refuses while its bridge
// runs: that bridge would take the code for a question.
func (s *Setup) checkOld(ctx context.Context, stateFile string) (replace bool, err error) {
	s.states = []string{stateFile}
	info, err := os.Lstat(s.Config)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return false, err
	case !info.Mode().IsRegular():
		return false, errors.New("the path of the configuration is there and is not a file")
	default:
		replace = true
		// One with an error can still name its state file.
		if old, _ := bridge.LoadConfig(s.Config); old.StateFile != "" {
			s.states = append(s.states, old.StateFile)
		}
	}
	if err = s.checkRunning(); err != nil {
		return false, err
	}
	if !replace {
		return false, nil
	}
	s.say("there is a configuration already: %s", clean(s.Config, pathChars))
	return true, s.confirm(ctx, "replace it at the end? all that is in it is lost, also members and limits", "yes")
}

var errRuns = errors.New("a bridge runs with this configuration. use kali stop, then run kali setup again")

func (s *Setup) checkRunning() error {
	for _, f := range s.states {
		if _, running, err := bridge.Running(f); err != nil {
			return err
		} else if running {
			return errRuns
		}
	}
	return nil
}

// connect asks for the server and the token file, and makes the client.
func (s *Setup) connect(ctx context.Context, c *file) (_ Server, err error) {
	if c.Server = s.Server; c.Server == "" {
		if c.Server, err = s.ask(ctx, "address of the server, such as https://chat.example.org"); err != nil {
			return nil, err
		}
	}
	if holdsToken(c.Server) {
		return nil, errToken
	}
	c.Server = strings.TrimRight(c.Server, "/")
	if err = kallisti.CheckServer(c.Server); err != nil {
		return nil, err
	}
	usual := filepath.Join(filepath.Dir(s.Config), "token")
	if c.TokenFile = s.TokenFile; c.TokenFile == "" {
		if c.TokenFile, err = s.ask(ctx, "file with the access token, or only enter for "+clean(usual, pathChars)); err != nil {
			return nil, err
		}
		if c.TokenFile == "" {
			c.TokenFile = usual
		}
	}
	// An error can have the path in it.
	if holdsToken(c.TokenFile) {
		return nil, errToken
	}
	if c.TokenFile, err = absolute(c.TokenFile); err != nil {
		return nil, err
	}
	token, err := bridge.ReadToken(c.TokenFile)
	if err != nil {
		return nil, err
	}
	return s.Dial(c.Server, token)
}

// absolute also knows ~/, because no shell replaces it in an answer.
func absolute(path string) (string, error) {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, rest)
	}
	return filepath.Abs(path)
}

// explain says what a refusal of the server means. It never has the text of the
// server.
func explain(err error) error {
	switch kallisti.Status(err) {
	case http.StatusUnauthorized:
		return fmt.Errorf("the server refuses the access token. make a new one, and join the server one time with that account: %w", err)
	case http.StatusForbidden:
		return fmt.Errorf(`the token may only read, or the account is banned. make a token with "may post" on: %w`, err)
	case http.StatusTooManyRequests:
		return fmt.Errorf("too many requests, or slow mode in the channel. wait a moment and run kali setup again: %w", err)
	}
	return err
}

// chooseAndPost asks for the channel, the bot and the workspace, shows them
// together, and posts after a yes. Any other answer starts the choice again.
func (s *Setup) chooseAndPost(ctx context.Context, server Server, c *file) (channel kallisti.Channel, self kallisti.Message, err error) {
	for {
		if channel, err = s.chooseChannel(ctx, server); err != nil {
			return channel, self, err
		}
		c.Channel = channel.ID
		if _, _, _, err = bridge.Work(bridge.Config{Server: c.Server, Channel: c.Channel, StateFile: c.StateFile}); err != nil {
			return channel, self, fmt.Errorf("%w. it is %s. move it away, or use another -config", err, c.StateFile)
		}
		bot, folder, err := s.chooseInOrca(ctx, c)
		if err != nil {
			return channel, self, err
		}
		s.say("\nyour choice:\n\n  channel    %s\n  bot        %s\n  workspace  %s\n", channelText(channel), bot, folder)
		self, err = s.introduce(ctx, server, channel)
		if !errors.Is(err, errNo) {
			return channel, self, err
		}
		s.say("nothing was posted. choose again, or stop with ctrl-c.")
	}
}

func channelText(c kallisti.Channel) string { return fmt.Sprintf("%s  (id %d)", quote(c.Name), c.ID) }

func (s *Setup) chooseChannel(ctx context.Context, server Server) (kallisti.Channel, error) {
	list, err := server.ChannelList(ctx)
	if err != nil {
		return kallisti.Channel{}, explain(err)
	}
	var entries []entry
	var valid []kallisti.Channel
	for _, c := range list {
		if c.ID > 0 {
			valid = append(valid, c)
			entries = append(entries, entry{text: channelText(c), names: []string{strings.Trim(quote(c.Name), `"`)}})
		}
	}
	if len(valid) == 0 {
		return kallisti.Channel{}, errors.New("the account of the token sees no text channel. let it into one first")
	}
	i, err := s.choose(ctx, "channel", entries)
	if err != nil {
		return kallisti.Channel{}, err
	}
	return valid[i], nil
}

// chooseInOrca also returns the texts of the bot and the workspace.
func (s *Setup) chooseInOrca(ctx context.Context, c *file) (bot, folder string, _ error) {
	bots, err := s.Orca.Bots(ctx)
	if err != nil {
		return "", "", explainOrca(err)
	}
	if len(bots) == 0 {
		return "", "", errors.New("orca has no bot on this computer. make one in orca, then run kali setup again")
	}
	same := map[string]int{}
	for _, b := range bots {
		same[strings.ToLower(quote(b.Name))]++
	}
	var entries []entry
	for _, b := range bots {
		e := entry{text: quote(b.Name), names: []string{strings.Trim(quote(b.Name), `"`)}}
		if same[strings.ToLower(e.text)] > 1 {
			e.text += "  (id " + b.ID + ")"
		}
		if b.Paused {
			e.text += ", paused"
		}
		entries = append(entries, e)
	}
	i, err := s.choose(ctx, "bot", entries)
	if err != nil {
		return "", "", err
	}
	c.Bot, bot = bots[i].ID, entries[i].text

	// The main ones come first.
	folders, more, err := s.Orca.Workspaces(ctx)
	if err != nil {
		return "", "", explainOrca(err)
	}
	if len(folders) == 0 {
		return "", "", errors.New("orca has no workspace on this computer. add a project or a folder in orca, then run kali setup again")
	}
	entries = nil
	for _, w := range folders {
		path := clean(w.Path, pathChars)
		e := entry{text: path, names: []string{path, filepath.Base(path)}, extra: !w.Main}
		if e.extra {
			e.text += "  (a further worktree, which can go away)"
		}
		entries = append(entries, e)
	}
	s.say("\nthe bridge opens a terminal in a workspace. choose one that stays.")
	if more {
		s.say("orca has more workspaces than it lists here.")
	}
	if i, err = s.choose(ctx, "workspace", entries); err != nil {
		return "", "", err
	}
	c.Workspace = folders[i].Path
	return bot, entries[i].text, nil
}

func explainOrca(err error) error {
	switch {
	case orca.NotRunning(err):
		return fmt.Errorf("orca does not run. open it, then run kali setup again: %w", err)
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("the program of orca is not there. name it with -orca-bin: %w", err)
	}
	return err
}

// write puts the configuration in place in one step, after the same check that
// -check-config does. No bridge can start with its state file in that moment.
func (s *Setup) write(ctx context.Context, c file, replace bool) error {
	path := s.Config
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".kali-setup-*") // with mode 0600
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() // It is gone after the rename.
	_, err = f.Write(append(b, '\n'))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	checked, err := bridge.LoadConfig(f.Name())
	if err == nil {
		err = bridge.CheckOffline(checked)
	}
	if err != nil {
		return fmt.Errorf("nothing was written: %w", err)
	}
	if _, err = os.Lstat(path); !replace && !errors.Is(err, fs.ErrNotExist) {
		return errors.New("nothing was written: a configuration came to this path during the setup")
	}
	if err = s.checkRunning(); err != nil {
		return fmt.Errorf("nothing was written: %w", err)
	}
	err = bridge.SkipTo(checked, s.last, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return os.Rename(f.Name(), path)
	})
	if err != nil {
		return fmt.Errorf("nothing was written: %w", err)
	}
	return nil
}

func (s *Setup) offerInstall(ctx context.Context) error {
	run := "start the bridge with: kali -config '" + strings.ReplaceAll(clean(s.Config, pathChars), "'", `'\''`) + "'"
	if s.Install == nil {
		s.say("%s", run)
		return nil
	}
	question := "start the bridge now and at each login?"
	if s.Installed {
		question = "start the bridge now and at each login? this replaces the automatic start that is there"
	}
	// Another word than before: a second "yes" is typed too easily.
	switch err := s.confirm(ctx, question, "start"); {
	case errors.Is(err, errNo), errors.Is(err, errClosed), ctx.Err() != nil:
		s.say("%s\nor later, for each login: kali install, with the same -config", run)
		return nil
	case err != nil:
		return err
	}
	if err := s.Install(); err != nil {
		return fmt.Errorf("the configuration is written, but the start failed: %w", err)
	}
	return nil
}
