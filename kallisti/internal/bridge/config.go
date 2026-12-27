// Package bridge passes questions from one Kallisti channel to one Orca bot,
// and the answers back.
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
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/github"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/orca"
)

// Config is the whole configuration. It names the token file and never holds
// the token.
type Config struct {
	Server    string `json:"server"`
	TokenFile string `json:"token_file"`
	Username  string `json:"username"`
	Channel   int64  `json:"channel_id"`
	// Users gives each registered id its role. Allowed is the older form, in
	// which each id is an owner. A configuration has one of the two.
	Users   []User   `json:"users"`
	Allowed []uint32 `json:"allowed_user_ids"`
	// Repositories are the public ones that members can ask about.
	Repositories []string `json:"public_repositories"`
	Bot          string   `json:"bot_id"`
	Chat         string   `json:"chat_id"`
	Terminal     string   `json:"mailbox_terminal"`
	// Workspace is a folder that Orca has as a workspace. With it, the bridge
	// makes a new mailbox terminal when the old one is gone.
	Workspace string `json:"mailbox_workspace"`
	StateFile string `json:"state_file"`
	OrcaBin   string `json:"orca_bin"`
	// Direct also takes a reply to the bridge, and its name, as an address.
	Direct bool `json:"direct_address"`
	// Unaddressed also gives the bot an owner's messages that do not clearly
	// speak to it. The bot decides if it says something.
	Unaddressed bool `json:"unaddressed_messages"`
	// Offline is what an owner gets one time in an outage of Orca. {user} is the
	// place for the name.
	Offline string `json:"offline_message"`
	Limits  Limits `json:"limits"`
}

// Role decides what a user can do. It comes from the configuration only.
type Role string

const (
	roleNone Role = "none"
	// An owner's questions go to the bot.
	roleOwner Role = "owner"
	// A member gets the fixed commands of the bridge.
	roleMember Role = "member"
)

// User is a registered user id with its role.
type User struct {
	ID   uint32 `json:"id"`
	Role Role   `json:"role"`
}

const maxRepositories = 5

// exampleID is in config.example.json, where the operator puts a real id.
const exampleID = "00000000-0000-0000-0000-000000000000"

// Limits bound what chat users can cause.
type Limits struct {
	QuestionChars int `json:"question_chars"`
	PerMinute     int `json:"questions_per_minute"`
	PerHour       int `json:"questions_per_hour"`
	Queue         int `json:"waiting_questions"`
	AnswerSeconds int `json:"answer_wait_seconds"`
	AnswerChars   int `json:"answer_chars"`
	MissedSeconds int `json:"missed_message_seconds"`
	// The limits above are for owners, and these for members.
	MemberPerMinute int `json:"member_commands_per_minute"`
	MemberPerHour   int `json:"member_commands_per_hour"`
	// These are for messages with no clear address, of all owners together.
	UnaddressedPerMinute int `json:"unaddressed_per_minute"`
	UnaddressedPerHour   int `json:"unaddressed_per_hour"`
	// These bound the messages of owners that wait while Orca is offline.
	OfflineMessages int `json:"offline_messages"`
	OfflineSeconds  int `json:"offline_message_seconds"`
}

func (l Limits) answerWait() time.Duration { return time.Duration(l.AnswerSeconds) * time.Second }
func (l Limits) missedAge() time.Duration  { return time.Duration(l.MissedSeconds) * time.Second }
func (l Limits) offlineAge() time.Duration { return time.Duration(l.OfflineSeconds) * time.Second }

func defaults() Config {
	return Config{
		Chat:    orca.NewChat,
		OrcaBin: orca.DefaultBin(),
		Direct:  true, Unaddressed: true,
		Offline: "Hey {user}, sorry, I am offline right now. I will look at your messages when I am back.",
		Limits: Limits{
			QuestionChars: kallisti.MaxText, PerMinute: 6, PerHour: 60, Queue: 4,
			AnswerSeconds: 600, AnswerChars: 6000, MissedSeconds: 600,
			MemberPerMinute: 4, MemberPerHour: 30,
			UnaddressedPerMinute: 4, UnaddressedPerHour: 40,
			OfflineMessages: 20, OfflineSeconds: 21600,
		},
	}
}

func readLimited(path string, limit int64) ([]byte, error) {
	// #nosec G304 -- paths come only from the operator's command line and configuration.
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s is too large", path)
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

// LoadConfig reads and checks a configuration file.
func LoadConfig(path string) (Config, error) {
	c := defaults()
	b, err := readLimited(path, 64<<10)
	if err != nil {
		return c, err
	}
	if err = decodeStrict(b, &c); err != nil {
		return c, fmt.Errorf("config: %w", err)
	}
	return c, c.Validate()
}

var username = regexp.MustCompile(`^[\p{L}\p{N}_-]{1,64}$`)

// Validate checks all values that need no network.
func (c Config) Validate() error {
	if err := kallisti.CheckServer(c.Server); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if !username.MatchString(c.Username) {
		return errors.New("config: username must be the bridge's chat name, without @")
	}
	if c.Channel <= 0 {
		return errors.New("config: set channel_id")
	}
	if err := c.checkUsers(); err != nil {
		return err
	}
	if err := c.checkRepositories(); err != nil {
		return err
	}
	if !orca.ValidID(c.Bot) || c.Bot == exampleID {
		return errors.New("config: bot_id must be the bot's id, without bot:, and not the zeros of the example")
	}
	if c.Chat != orca.NewChat && !orca.ValidID(c.Chat) {
		return errors.New("config: chat_id must be new or a chat id")
	}
	if !orca.ValidTerminal(c.Terminal) && (c.Terminal != "" || c.Workspace == "") {
		return errors.New("config: mailbox_terminal must be the handle of the bridge's own terminal, or set mailbox_workspace")
	}
	if c.Terminal == "term_"+exampleID {
		return errors.New(`config: mailbox_terminal has the zeros of the example; set the handle of the bridge's own terminal, or "" with mailbox_workspace`)
	}
	if c.Workspace != "" && !filepath.IsAbs(c.Workspace) {
		return errors.New("config: mailbox_workspace must be an absolute path")
	}
	for name, path := range map[string]string{"token_file": c.TokenFile, "state_file": c.StateFile, "orca_bin": c.OrcaBin} {
		// Only a start needs orca, so CheckOffline reports that there is none.
		if name == "orca_bin" && path == "" && runtime.GOOS != "darwin" {
			continue
		}
		if !filepath.IsAbs(path) {
			return fmt.Errorf("config: %s must be an absolute path", name)
		}
	}
	// This is the text as it goes to the channel, with the longest name.
	if text := c.offlineText(strings.Repeat("x", 64)); strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > partChars {
		return fmt.Errorf("config: offline_message must have text, and at most %d characters with a name of 64", partChars)
	}
	for _, l := range []struct {
		name           string
		value, lo, top int
	}{
		{"question_chars", c.Limits.QuestionChars, 1, kallisti.MaxText},
		{"questions_per_minute", c.Limits.PerMinute, 1, 60},
		{"questions_per_hour", c.Limits.PerHour, 1, 600},
		{"waiting_questions", c.Limits.Queue, 1, 32},
		{"answer_wait_seconds", c.Limits.AnswerSeconds, 10, 7200},
		{"answer_chars", c.Limits.AnswerChars, 100, 6000},
		{"missed_message_seconds", c.Limits.MissedSeconds, 10, 3600},
		{"member_commands_per_minute", c.Limits.MemberPerMinute, 1, 10},
		{"member_commands_per_hour", c.Limits.MemberPerHour, 1, 60},
		{"unaddressed_per_minute", c.Limits.UnaddressedPerMinute, 1, 60},
		{"unaddressed_per_hour", c.Limits.UnaddressedPerHour, 1, 600},
		{"offline_messages", c.Limits.OfflineMessages, 1, 50},
		{"offline_message_seconds", c.Limits.OfflineSeconds, 60, 86400},
	} {
		if l.value < l.lo || l.value > l.top {
			return fmt.Errorf("config: limits.%s must be from %d to %d", l.name, l.lo, l.top)
		}
	}
	return nil
}

func (c Config) checkUsers() error {
	if c.Users != nil && c.Allowed != nil {
		return errors.New(`config: set users or allowed_user_ids, not both; move each allowed id to users as {"id": <id>, "role": "owner"}`)
	}
	if len(c.Users)+len(c.Allowed) == 0 {
		return errors.New("config: users (or allowed_user_ids) is empty, so nobody may ask")
	}
	seen := map[uint32]bool{}
	for _, id := range c.Allowed {
		// 0 is the example's placeholder, and the server's superuser.
		if id == 0 || seen[id] {
			return errors.New("config: allowed_user_ids must be different registered ids, not 0")
		}
		seen[id] = true
	}
	for _, u := range c.Users {
		if u.ID == 0 || seen[u.ID] {
			return errors.New("config: users must have different registered ids, not 0")
		}
		seen[u.ID] = true
		if u.Role != roleOwner && u.Role != roleMember {
			return fmt.Errorf("config: the role of user %d must be owner or member", u.ID)
		}
	}
	return nil
}

func (c Config) checkRepositories() error {
	if len(c.Repositories) > maxRepositories {
		return fmt.Errorf("config: public_repositories can have %d entries", maxRepositories)
	}
	seen := map[string]bool{}
	for _, r := range c.Repositories {
		name := strings.ToLower(r)
		if !github.ValidRepository(r) || seen[name] {
			return errors.New("config: public_repositories must be different names such as owner/name")
		}
		seen[name] = true
	}
	return nil
}

// role returns what an id may do. Each id that is not in the configuration has
// no role.
func (c Config) role(id uint32) Role {
	if slices.Contains(c.Allowed, id) {
		return roleOwner
	}
	for _, u := range c.Users {
		if u.ID == id {
			return u.Role
		}
	}
	return roleNone
}

// count returns how many users have a role.
func (c Config) count(r Role) int {
	n := 0
	for _, u := range c.Users {
		if u.Role == r {
			n++
		}
	}
	if r == roleOwner {
		n += len(c.Allowed)
	}
	return n
}

var tokenForm = regexp.MustCompile(`^kallisti_pat_[A-Za-z0-9_-]{8,512}$`)

// ReadToken reads the access token. No error repeats the content.
func ReadToken(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("token file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("token file: must be a regular file that only its owner can read (chmod 600)")
	}
	b, err := readLimited(path, 1024)
	if err != nil {
		return "", fmt.Errorf("token file: %w", err)
	}
	token := strings.TrimSpace(string(b))
	if !tokenForm.MatchString(token) {
		return "", errors.New("token file: does not hold one personal access token")
	}
	return token, nil
}

// CheckOffline checks everything that needs neither Orca nor the server, and
// changes nothing.
func CheckOffline(c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if _, err := ReadToken(c.TokenFile); err != nil {
		return err
	}
	if c.OrcaBin == "" {
		return errors.New("orca_bin: not set, and PATH has no orca-ide or orca; set orca_bin to the absolute path of the orca cli")
	}
	info, err := os.Stat(c.OrcaBin)
	if err != nil {
		return fmt.Errorf("orca_bin: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return errors.New("orca_bin: is not a program")
	}
	_, err = loadState(c)
	return err
}
