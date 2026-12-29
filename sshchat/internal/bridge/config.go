// Package bridge passes questions from one ssh-chat room to one Orca bot, and the
// answers back.
package bridge

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/sshchat/internal/room"
)

// Config is the whole configuration. It names the key file and never holds the key.
type Config struct {
	Server  string `json:"server"`
	HostKey string `json:"host_key_fingerprint"`
	KeyFile string `json:"key_file"`
	Name    string `json:"name"`
	// Owners are the only keys whose lines can reach the bot. The allowlist of the
	// server gives nothing here.
	Owners []string `json:"owner_fingerprints"`

	Bot  string `json:"bot_id"`
	Chat string `json:"chat_id"`
	// Workspace is a folder that Orca has as a workspace. The bridge makes its
	// mailbox terminal there.
	Workspace string `json:"mailbox_workspace"`
	StateFile string `json:"state_file"`
	OrcaBin   string `json:"orca_bin"`

	hostKey room.Fingerprint
	owners  []room.Fingerprint
}

// exampleID is in config.example.json, where the operator puts a real id.
const exampleID = "00000000-0000-0000-0000-000000000000"

// maxOwners keeps the list short enough to be read.
const maxOwners = 5

// LoadConfig reads and checks a configuration file.
func LoadConfig(path string) (Config, error) {
	c := Config{Chat: orca.NewChat, OrcaBin: orca.DefaultBin()}
	b, err := strict.ReadFile(path, path, 64<<10)
	if err != nil {
		return c, err
	}
	if err = strict.Decode(b, &c); err != nil {
		return c, fmt.Errorf("config: %w", err)
	}
	return c, c.validate()
}

func (c *Config) validate() error {
	host, port, err := net.SplitHostPort(c.Server)
	if n, bad := strconv.Atoi(port); err != nil || host == "" || bad != nil || n < 1 || n > 65535 {
		return errors.New("config: server must be a host and a port, such as chat.example.org:2022")
	}
	if c.hostKey, err = room.ParseFingerprint(c.HostKey); err != nil {
		return fmt.Errorf("config: host_key_fingerprint: %w", err)
	}
	if !room.ValidName(c.Name) {
		return errors.New("config: name must be 1 to 16 of the characters A-Z a-z 0-9 _ . -")
	}
	if len(c.Owners) == 0 || len(c.Owners) > maxOwners {
		return fmt.Errorf("config: owner_fingerprints must have 1 to %d keys", maxOwners)
	}
	c.owners = nil
	for _, s := range c.Owners {
		f, err := room.ParseFingerprint(s)
		if err != nil {
			return fmt.Errorf("config: owner_fingerprints: %w", err)
		}
		if slices.Contains(c.owners, f) || f == c.hostKey {
			return errors.New("config: owner_fingerprints must be different keys, and not the host key")
		}
		c.owners = append(c.owners, f)
	}
	if !orca.ValidID(c.Bot) || c.Bot == exampleID {
		return errors.New("config: bot_id must be the bot's id, without bot:, and not the zeros of the example")
	}
	if c.Chat != orca.NewChat && !orca.ValidID(c.Chat) {
		return errors.New("config: chat_id must be new or a chat id")
	}
	for _, p := range [][2]string{{"key_file", c.KeyFile}, {"mailbox_workspace", c.Workspace}, {"state_file", c.StateFile}, {"orca_bin", c.OrcaBin}} {
		if !filepath.IsAbs(p[1]) {
			return fmt.Errorf("config: %s must be an absolute path", p[0])
		}
	}
	return nil
}

// CheckOffline checks everything that needs neither Orca nor the server, and
// changes nothing. It returns the bridge's own key.
func CheckOffline(c Config) (room.Key, error) {
	key, err := room.ReadKey(c.KeyFile)
	if err != nil {
		return key, err
	}
	if slices.Contains(c.owners, key.Fingerprint()) {
		return key, errors.New("owner_fingerprints has the bridge's own key; remove it")
	}
	info, err := os.Stat(c.OrcaBin)
	if err != nil {
		return key, fmt.Errorf("orca_bin: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return key, errors.New("orca_bin: is not a program")
	}
	_, err = loadState(c)
	return key, err
}
