// Package bridge connects one person on Matrix with one Orca bot. It has the
// setup, the pairing, the status and the way in: from the homeserver into the
// state file. The way to Orca is not there yet, and no command runs the loop.
package bridge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

const configFile = "config.json"

// Config is config.json. It holds no secret.
type Config struct {
	// Homeserver is the address of the homeserver, which can be another name than
	// the one in the Matrix IDs.
	Homeserver string `json:"homeserver"`
	// Bot and Owner are Matrix IDs. The bot has an account of its own.
	Bot   string `json:"bot"`
	Owner string `json:"owner"`
	// Only the bridge itself will need the rest, which is as in kali-delta.
	OrcaBot   string `json:"bot_id"`
	Chat      string `json:"chat_id"`
	Terminal  string `json:"mailbox_terminal"`
	Workspace string `json:"mailbox_workspace"`
	OrcaBin   string `json:"orca_bin"`
}

func loadConfig(dir string) (Config, error) {
	c := Config{Chat: orca.NewChat, OrcaBin: orca.DefaultBin()}
	b, err := strict.ReadFile(filepath.Join(dir, configFile), configFile, 64<<10)
	if err != nil {
		return c, fmt.Errorf("config: %w", err)
	}
	if err = strict.Decode(b, &c); err != nil {
		return c, fmt.Errorf("config.json: %w", err)
	}
	return c, c.validate()
}

// matrixID also takes the old forms with capital letters. At most 255 bytes.
var matrixID = regexp.MustCompile(`^@[!-9;-~]+:([a-zA-Z0-9.-]+|\[[0-9a-fA-F:.]+\])(:[0-9]{1,5})?$`)

func (c Config) validate() error {
	if err := matrix.CheckAddress(c.Homeserver); err != nil {
		return fmt.Errorf(`config.json: "homeserver": %w`, err)
	}
	for _, field := range [][2]string{{"bot", c.Bot}, {"owner", c.Owner}} {
		if len(field[1]) > 255 || !matrixID.MatchString(field[1]) {
			return fmt.Errorf(`config.json: "%s" must be a whole Matrix ID, such as @name:example.org`, field[0])
		}
	}
	if c.Bot == c.Owner {
		return errors.New(`config.json: "bot" and "owner" are the same. the bot needs an account of its own`)
	}
	if c.OrcaBot != "" && !orca.ValidID(c.OrcaBot) {
		return errors.New(`config.json: "bot_id" must be the id of the Orca bot, without "bot:"`)
	}
	if c.Chat != orca.NewChat && !orca.ValidID(c.Chat) {
		return errors.New(`config.json: "chat_id" must be the id of a chat of the bot, or "new". it can be left out`)
	}
	if c.Terminal != "" && !orca.ValidTerminal(c.Terminal) {
		return errors.New(`config.json: "mailbox_terminal" must be the handle of a terminal in Orca, such as term_ and an id. it can be left out`)
	}
	if c.Workspace != "" && !filepath.IsAbs(c.Workspace) {
		return errors.New(`config.json: "mailbox_workspace" must be the absolute path of a folder that Orca has as a workspace`)
	}
	if c.OrcaBin != "" && !filepath.IsAbs(c.OrcaBin) {
		return errors.New(`config.json: "orca_bin" must be the absolute path of the orca program. it can be left out`)
	}
	return nil
}

// missing says what the bridge itself still needs, or "".
func (c Config) missing() string {
	switch {
	case c.OrcaBot == "":
		return `"bot_id" is not set in config.json`
	case c.Terminal == "" && c.Workspace == "":
		return `"mailbox_workspace" is not set in config.json`
	case c.OrcaBin == "":
		return `the orca program was not found. set "orca_bin" in config.json`
	}
	return ""
}

// ReadPassword reads the password of the bot account from a file that only the
// user can read. The end of the line does not count.
func ReadPassword(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- the operator names the file
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("the password must be in a file that only you can read: run chmod 600 on it")
	}
	return OnePassword(f)
}
