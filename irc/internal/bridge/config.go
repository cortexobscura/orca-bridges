// Package bridge passes direct messages of an IRC server to one Orca bot, and the
// answers back.
package bridge

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
)

// Config is the whole configuration. It names the file of the password and never holds
// the password.
type Config struct {
	Server string `json:"server"`
	// Certificate is a file with the only certificates to trust: the one of a private
	// CA, or the one of the server itself. Without it, those of the system count.
	Certificate  string `json:"certificate_file"`
	Account      string `json:"account"`
	PasswordFile string `json:"password_file"`
	// Owners are the only accounts whose messages can reach the bot.
	Owners []string `json:"owner_accounts"`
	// Channels are the channels that the bot joins. There an owner must speak to it by
	// its name. With none, it takes direct messages only.
	Channels []string `json:"channels"`

	Bot  string `json:"bot_id"`
	Chat string `json:"chat_id"`
	// Workspace is a folder that Orca has as a workspace. The bridge makes its
	// mailbox terminal there.
	Workspace string `json:"mailbox_workspace"`
	StateFile string `json:"state_file"`
	OrcaBin   string `json:"orca_bin"`
}

// Secrets is what the files of the configuration hold.
type Secrets struct {
	Password string
	Roots    *x509.CertPool
}

// exampleID is in config.example.json, where the operator puts a real id.
const exampleID = "00000000-0000-0000-0000-000000000000"

// maxOwners keeps the list short enough to be read.
const maxOwners = 5

// maxChannels keeps the bot out of more channels than a person can watch.
const maxChannels = 10

// channelForm is a channel of the common kind. A comma or a space would name more
// than one in a command.
var channelForm = regexp.MustCompile(`^#[A-Za-z0-9_.#+-]{1,49}$`)

// accountForm has what a nick can have. A comma or a space would name more than one
// person in a command.
var accountForm = regexp.MustCompile("^[A-Za-z0-9_\\[\\]\\\\^{}|`][A-Za-z0-9_\\[\\]\\\\^{}|`-]{0,31}$")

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
		return errors.New("config: server must be a host and the port for tls, such as irc.example.org:6697")
	}
	if !accountForm.MatchString(c.Account) {
		return errors.New("config: account must be the name of the bot's account on the server")
	}
	if len(c.Owners) == 0 || len(c.Owners) > maxOwners {
		return fmt.Errorf("config: owner_accounts must have 1 to %d names of accounts", maxOwners)
	}
	for i, o := range c.Owners {
		if !accountForm.MatchString(o) {
			return errors.New("config: owner_accounts must have names of accounts, with no pattern")
		}
		if mail.Same(o, c.Account) || slices.ContainsFunc(c.Owners[:i], func(p string) bool { return mail.Same(o, p) }) {
			return errors.New("config: owner_accounts must be different accounts, and not the one of the bot")
		}
	}
	if len(c.Channels) > maxChannels {
		return fmt.Errorf("config: channels can have %d names at most", maxChannels)
	}
	for i, name := range c.Channels {
		if !channelForm.MatchString(name) {
			return errors.New("config: channels must have names such as #lab, of letters, numbers and _ . # + -")
		}
		if slices.ContainsFunc(c.Channels[:i], func(p string) bool { return mail.Same(name, p) }) {
			return errors.New("config: channels must be different channels")
		}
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
	if c.Certificate != "" && !filepath.IsAbs(c.Certificate) {
		return errors.New("config: certificate_file must be an absolute path, or left out")
	}
	return nil
}

// CheckOffline checks everything that needs neither Orca nor the server, and
// changes nothing. It returns what the files hold.
func CheckOffline(c Config) (Secrets, error) {
	var s Secrets
	var err error
	if s.Password, err = secret.ReadFile(c.PasswordFile, "password_file"); err != nil {
		return s, err
	}
	if c.Certificate != "" {
		b, err := strict.ReadFile(c.Certificate, "certificate_file", 1<<20)
		if err != nil {
			return s, fmt.Errorf("certificate_file: %w", err)
		}
		s.Roots = x509.NewCertPool()
		if !s.Roots.AppendCertsFromPEM(b) {
			return s, errors.New("certificate_file: has no certificate in the form of pem")
		}
	}
	info, err := os.Stat(c.OrcaBin)
	if err != nil {
		return s, fmt.Errorf("orca_bin: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return s, errors.New("orca_bin: is not a program")
	}
	_, err = loadState(c)
	return s, err
}
