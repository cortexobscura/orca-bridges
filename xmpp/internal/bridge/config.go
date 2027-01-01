// Package bridge passes the one to one chats of xmpp to one Orca bot, and the answers
// back.
package bridge

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// Config is the whole configuration. It names the file of the password and never holds
// the password.
type Config struct {
	// Account is the address of the bot, such as kali@example.org. The certificate of the
	// server must be for its domain.
	Account      string `json:"account"`
	PasswordFile string `json:"password_file"`
	// Owners are the only accounts whose messages can reach the bot. They are on the domain
	// of the bot.
	Owners []string `json:"owner_accounts"`
	// Host and Port say where the server is, when that is not the domain and the normal port.
	Host string `json:"host"`
	Port int    `json:"port"`
	// TLS is direct, from the first byte, or starttls. There is no login without it.
	TLS string `json:"tls"`

	Bot  string `json:"bot_id"`
	Chat string `json:"chat_id"`
	// Workspace is a folder that Orca has as a workspace. The bridge makes its
	// mailbox terminal there.
	Workspace string `json:"mailbox_workspace"`
	StateFile string `json:"state_file"`
	OrcaBin   string `json:"orca_bin"`
}

const (
	direct   = "direct"
	startTLS = "starttls"
)

// exampleID is in config.example.json, where the operator puts a real id.
const exampleID = "00000000-0000-0000-0000-000000000000"

// maxOwners keeps the list short enough to be read.
const maxOwners = 5

// domainForm is a name that no rule for addresses changes. An address in numbers is none:
// a certificate has a name.
var domainForm = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)*[a-z]([a-z0-9-]*[a-z0-9])?$`)

var hostForm = regexp.MustCompile(`^[A-Za-z0-9.:_-]+$`)

// LoadConfig reads and checks a configuration file.
func LoadConfig(path string) (Config, error) {
	c := Config{Chat: orca.NewChat, OrcaBin: orca.DefaultBin(), TLS: direct}
	b, err := strict.ReadFile(path, path, 64<<10)
	if err != nil {
		return c, err
	}
	if err = strict.Decode(b, &c); err != nil {
		return c, fmt.Errorf("config: %w", err)
	}
	return c, c.validate()
}

func (c Config) domain() string { _, d, _ := strings.Cut(c.Account, "@"); return d }

// address is where the server listens.
func (c Config) address() string {
	host, port := c.Host, c.Port
	if host == "" {
		host = c.domain()
	}
	if port == 0 {
		port = 5223
		if c.TLS == startTLS {
			port = 5222
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func (c Config) validate() error {
	if d := c.domain(); len(d) > 253 || !domainForm.MatchString(d) || chat.Owner(c.Account, d) != nil {
		return errors.New("config: account must be the address of the bot in small letters, such as kali@example.org")
	}
	if len(c.Owners) == 0 || len(c.Owners) > maxOwners {
		return fmt.Errorf("config: owner_accounts must have 1 to %d addresses", maxOwners)
	}
	for i, o := range c.Owners {
		if err := chat.Owner(o, c.domain()); err != nil {
			return fmt.Errorf("config: owner_accounts: %w", err)
		}
		if o == c.Account || slices.Contains(c.Owners[:i], o) {
			return errors.New("config: owner_accounts must be different accounts, and not the one of the bot")
		}
	}
	switch {
	case c.Host != "" && !hostForm.MatchString(c.Host) || strings.Contains(c.Host, ":") && net.ParseIP(c.Host) == nil:
		return errors.New("config: host must be only the name or the ip address of the server, or left out. port has a field of its own")
	case c.Port < 0 || c.Port > 65535:
		return errors.New("config: port must be 1 to 65535, or left out")
	case c.TLS != direct && c.TLS != startTLS:
		return errors.New("config: tls must be direct or starttls")
	}
	if !orca.ValidID(c.Bot) || c.Bot == exampleID {
		return errors.New("config: bot_id must be the bot's id, without bot:, and not the zeros of the example")
	}
	if c.Chat != orca.NewChat && !orca.ValidID(c.Chat) {
		return errors.New("config: chat_id must be new or a chat id")
	}
	for _, p := range [][2]string{{"password_file", c.PasswordFile}, {"mailbox_workspace", c.Workspace}, {"state_file", c.StateFile}, {"orca_bin", c.OrcaBin}} {
		if !filepath.IsAbs(p[1]) {
			return fmt.Errorf("config: %s must be an absolute path", p[0])
		}
	}
	return nil
}

// CheckOffline checks everything that needs neither Orca nor the server, and changes
// nothing. It returns the password.
func CheckOffline(c Config) (password string, err error) {
	if password, err = secret.ReadFile(c.PasswordFile, "password_file"); err != nil {
		return "", err
	}
	info, err := os.Stat(c.OrcaBin)
	if err != nil {
		return "", fmt.Errorf("orca_bin: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", errors.New("orca_bin: is not a program")
	}
	_, err = loadState(c)
	return password, err
}
