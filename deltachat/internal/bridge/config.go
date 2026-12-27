// Package bridge connects one person in Delta Chat with one Orca bot.
package bridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/orca"
)

// Config is config.json. It holds no secret.
type Config struct {
	Relay       string `json:"relay"`        // the host name of a chatmail relay
	DisplayName string `json:"display_name"` // what the owner sees as the name of the bot
	// Avatar is a PNG, JPEG or GIF file, also relative to the data folder. Without
	// one the account has no picture, and without a bio no text.
	Avatar string `json:"avatar"`
	Bio    string `json:"bio"`
	// Only run needs the rest.
	Bot string `json:"bot_id"`
	// Chat is the chat of the bot, or "new" for one of the bridge's own.
	Chat string `json:"chat_id"`
	// Terminal is the terminal in Orca that gets the answers. Workspace is a
	// folder that Orca has as a workspace: the bridge makes a terminal there when
	// it has none.
	Terminal  string `json:"mailbox_terminal"`
	Workspace string `json:"mailbox_workspace"`
	OrcaBin   string `json:"orca_bin"`
}

const (
	maxBio      = 500
	maxBioLines = 10
)

func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- a fixed name in the folder of the operator
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s is too large", filepath.Base(path))
	}
	return b, err
}

// decodeStrict accepts exactly one JSON value with no unknown and no repeated
// field.
func decodeStrict(b []byte, into any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("text after the json value")
	}
	return checkRepeats(json.NewDecoder(bytes.NewReader(b)))
}

// checkRepeats reads one valid JSON value and refuses an object that has a
// field two times. Go would keep the last one, and mix the elements of lists.
func checkRepeats(d *json.Decoder) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	open, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		if open == '{' {
			if t, err = d.Token(); err != nil {
				return err
			}
			name, _ := t.(string)
			if seen[foldName(name)] {
				return fmt.Errorf("the field %q is there more than one time", name)
			}
			seen[foldName(name)] = true
		}
		if err = checkRepeats(d); err != nil {
			return err
		}
	}
	_, err = d.Token() // the end of the object or list
	return err
}

// foldName gives the same text for all names that go takes for one field: it
// ignores the case, also of letters such as the long s.
func foldName(name string) string {
	return strings.Map(func(r rune) rune {
		first := r
		for o := unicode.SimpleFold(r); o != r; o = unicode.SimpleFold(o) {
			first = min(first, o)
		}
		return first
	}, name)
}

func loadConfig(dir string) (Config, error) {
	c := Config{Chat: orca.NewChat, OrcaBin: orca.DefaultBin()}
	b, err := readLimited(filepath.Join(dir, "config.json"), 64<<10)
	if err != nil {
		return c, fmt.Errorf("config: %w", err)
	}
	if err = decodeStrict(b, &c); err != nil {
		return c, fmt.Errorf("config.json: %w", err)
	}
	return c, c.validate()
}

var hostName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]*[a-z0-9]$`)

func (c Config) validate() error {
	if len(c.Relay) > 253 || !hostName.MatchString(c.Relay) {
		return errors.New(`config.json: "relay" must be the host name of a chatmail relay, such as relay.example.org`)
	}
	if n := utf8.RuneCountInString(c.DisplayName); n == 0 || n > 64 || strings.TrimSpace(c.DisplayName) != c.DisplayName ||
		strings.ContainsFunc(c.DisplayName, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return errors.New(`config.json: "display_name" must be the name of the bot in Delta Chat, one line with at most 64 characters`)
	}
	if n := utf8.RuneCountInString(c.Bio); n > maxBio || strings.Count(c.Bio, "\n") >= maxBioLines || strings.TrimSpace(c.Bio) != c.Bio ||
		strings.ContainsFunc(c.Bio, func(r rune) bool { return r != '\n' && r != '\u200d' && !unicode.IsPrint(r) }) {
		return fmt.Errorf(`config.json: "bio" must be a text with at most %d characters and %d lines. a new line is \n`, maxBio, maxBioLines)
	}
	if c.Bot != "" && !orca.ValidID(c.Bot) {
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

// missing says what run still needs, or "".
func (c Config) missing() string {
	switch {
	case c.Bot == "":
		return `"bot_id" is not set in config.json`
	case c.Terminal == "" && c.Workspace == "":
		return `"mailbox_workspace" is not set in config.json`
	case c.OrcaBin == "":
		return `the orca program was not found. set "orca_bin" in config.json`
	}
	return ""
}
