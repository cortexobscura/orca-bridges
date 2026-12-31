// Package bridge passes direct posts of the fediverse to one Orca bot, and the answers
// back.
package bridge

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/strict"
)

// Config is the whole configuration. It names the file of the token and never holds the
// token.
type Config struct {
	// Server is the address of the bot's server, such as https://social.example.org.
	Server string `json:"server"`
	// Certificate is a file with the only certificates to trust: the one of a private
	// CA, or the one of the server itself. Without it, those of the system count.
	Certificate string `json:"certificate_file"`
	// Account is the full address of the bot. The token must belong to it.
	Account   string `json:"account"`
	TokenFile string `json:"token_file"`
	// Owners are the full addresses of the only accounts whose posts can reach the bot.
	Owners []string `json:"owner_accounts"`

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
	Token string
	Roots *x509.CertPool
}

// exampleID is in config.example.json, where the operator puts a real id.
const exampleID = "00000000-0000-0000-0000-000000000000"

// maxOwners keeps the list short enough to be read.
const maxOwners = 5

// addressForm is name@domain, with no @ in front. A name has letters, numbers and _, and
// a dot or a hyphen only between them.
var addressForm = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_.-]{0,62}[a-z0-9_])?@[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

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

// validate also writes the addresses in lower case, as masto.Address does.
func (c *Config) validate() error {
	u, err := url.Parse(c.Server)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || c.Server != "https://"+u.Host {
		return errors.New("config: server must be https:// and the name of the server, with nothing after it, such as https://social.example.org")
	}
	if c.Account = strings.ToLower(c.Account); !fullAddress(c.Account) {
		return errors.New("config: account must be the full address of the bot, such as kali@example.org")
	}
	if len(c.Owners) == 0 || len(c.Owners) > maxOwners {
		return fmt.Errorf("config: owner_accounts must have 1 to %d addresses", maxOwners)
	}
	c.Owners = slices.Clone(c.Owners)
	for i, o := range c.Owners {
		o = strings.ToLower(o)
		if !fullAddress(o) {
			return errors.New("config: owner_accounts must have full addresses, such as you@example.org, with no @ in front and no pattern")
		}
		if o == c.Account || slices.Contains(c.Owners[:i], o) {
			return errors.New("config: owner_accounts must be different accounts, and not the one of the bot")
		}
		c.Owners[i] = o
	}
	if !orca.ValidID(c.Bot) || c.Bot == exampleID {
		return errors.New("config: bot_id must be the bot's id, without bot:, and not the zeros of the example")
	}
	if c.Chat != orca.NewChat && !orca.ValidID(c.Chat) {
		return errors.New("config: chat_id must be new or a chat id")
	}
	for _, p := range [][2]string{{"token_file", c.TokenFile}, {"mailbox_workspace", c.Workspace}, {"state_file", c.StateFile}, {"orca_bin", c.OrcaBin}} {
		if !filepath.IsAbs(p[1]) {
			return fmt.Errorf("config: %s must be an absolute path", p[0])
		}
	}
	if c.Certificate != "" && !filepath.IsAbs(c.Certificate) {
		return errors.New("config: certificate_file must be an absolute path, or left out")
	}
	return nil
}

func fullAddress(s string) bool { return len(s) <= 200 && addressForm.MatchString(s) }

// CheckOffline checks everything that needs neither Orca nor the server, and
// changes nothing. It returns what the files hold.
func CheckOffline(c Config) (Secrets, error) {
	var s Secrets
	var err error
	if s.Token, err = secret.ReadFile(c.TokenFile, "token_file"); err != nil {
		return s, err
	}
	if strings.ContainsFunc(s.Token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return s, errors.New("token_file: must have only the token, with no space")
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
