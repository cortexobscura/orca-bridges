package bridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const good = `"homeserver":"https://matrix.example.org","bot":"@bot:example.org","owner":"@owner:example.org"`

// folder makes a data folder with this config.json.
func folder(t *testing.T, config string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bot")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, dir, configFile, config)
	return dir
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fails wants an error with this text, or none for "".
func fails(t *testing.T, what string, err error, want string) {
	t.Helper()
	if (err == nil) != (want == "") || (err != nil && !strings.Contains(err.Error(), want)) {
		t.Errorf("%s: want %q, got %v", what, want, err)
	}
}

func TestConfig(t *testing.T) {
	for config, want := range map[string]string{
		`{` + good + `}`: "",
		`{` + good + `,"bot_id":"00000000-0000-4000-8000-000000000001","mailbox_workspace":"/a","orca_bin":"/b"}`: "",
		`{"homeserver":"http://127.0.0.1:8008","bot":"@bot:example.org:8448","owner":"@o/w=n+er:[::1]"}`:          "",
		`{}`:                                                                      `"homeserver"`,
		`{` + good + `} {}`:                                                       "after the json",
		`{` + good + `,"password":"x"}`:                                           "unknown field",
		`{` + good + `,"Bot":"@a:b"}`:                                             "more than one time",
		`{` + good + `,"bot_id":"x"}`:                                             `"bot_id"`,
		`{` + good + `,"chat_id":"x"}`:                                            `"chat_id"`,
		`{` + good + `,"orca_bin":"x"}`:                                           `"orca_bin"`,
		`{` + good + `,"mailbox_workspace":"x"}`:                                  `"mailbox_workspace"`,
		`{` + good + `,"mailbox_terminal":"x"}`:                                   `"mailbox_terminal"`,
		strings.Replace(`{`+good+`}`, "https:", "http:", 1):                       "https",
		strings.Replace(`{`+good+`}`, "https://", "https://a:b@", 1):              `"homeserver"`,
		strings.Replace(`{`+good+`}`, "@bot:example.org", "bot", 1):               `"bot"`,
		strings.Replace(`{`+good+`}`, "@bot:example.org", "@bot", 1):              `"bot"`,
		strings.Replace(`{`+good+`}`, "@bot:example.org", "@b ot:example.org", 1): `"bot"`,
		strings.Replace(`{`+good+`}`, "@bot:example.org", "@"+strings.Repeat("b", 255)+":example.org", 1): `"bot"`,
		strings.Replace(`{`+good+`}`, "@owner:example.org", "@owner:exa/mple", 1):                         `"owner"`,
		strings.Replace(`{`+good+`}`, "@owner", "@bot", 1):                                                "are the same",
	} {
		_, err := Open(folder(t, config), Options{Shared: t.TempDir()})
		fails(t, config, err, want)
	}
}

func TestModes(t *testing.T) {
	dir := folder(t, `{`+good+`}`)
	open := func(what, want string) {
		t.Helper()
		_, err := Open(dir, Options{Shared: t.TempDir()})
		fails(t, what, err, want)
	}
	open("all is right", "")
	for _, name := range []string{configFile, stateFile, "login.json", "crypto.db", "crypto.db-wal", "crypto.db-shm"} {
		if name != configFile {
			write(t, dir, name, "")
		}
		for _, mode := range []os.FileMode{0o640, 0o604, 0o620} {
			if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
				t.Fatal(err)
			}
			open(name, "chmod 600")
		}
		if err := os.Chmod(filepath.Join(dir, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	open("all is right again", "")
	for _, mode := range []os.FileMode{0o750, 0o701} {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		open("the folder", "chmod 700")
	}
}

func TestReadPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "password")
	for text, want := range map[string]string{"secret": "secret", " a b \r\n": " a b ", "one\ntwo\n": "one", "\n": "", "": ""} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadPassword(path); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v", text, got, err)
		}
	}
	write(t, filepath.Dir(path), "password", "secret")
	if err := os.Chmod(path, 0o640); err != nil { // #nosec G302 -- the test needs an open file
		t.Fatal(err)
	}
	_, err := ReadPassword(path)
	fails(t, "a file that others can read", err, "chmod 600")
	_, err = ReadPassword(filepath.Dir(path))
	fails(t, "a folder", err, "chmod 600")
}

// A state that is not whole is no lost state: nothing may write over it.
func TestDamagedState(t *testing.T) {
	whole := `{"pairing":{"room":"r","owner":"o","master_key":"m","bot_key":"b","paired_at":"2026-12-27T00:00:00Z"}}`
	for text, want := range map[string]string{
		whole:                                   "",
		strings.Replace(whole, `"r"`, `""`, 1):  "not complete",
		strings.Replace(whole, `"o"`, `""`, 1):  "not complete",
		strings.Replace(whole, `"m"`, `""`, 1):  "not complete",
		strings.Replace(whole, `"b"`, `""`, 1):  "not complete",
		`{"pairing":null}`:                      "",
		``:                                      "state.json",
		`{"pairing":{"room":"!a:example.org"}}`: "not complete",
		`{"pairing":null,"other":1}`:            "unknown field",
	} {
		dir := folder(t, `{`+good+`}`)
		write(t, dir, stateFile, text)
		f, err := Open(dir, Options{Shared: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.loadState()
		fails(t, text, err, want)
		if want == "" {
			continue
		}
		fails(t, "setup with "+text, f.Setup(t.Context(), nil, &strings.Builder{}), want)
		if b, err := os.ReadFile(filepath.Join(dir, stateFile)); err != nil || string(b) != text { // #nosec G304 -- a file of this test
			t.Errorf("the state was changed: %s %v", b, err)
		}
	}
}

// The proofs of a pairing that is over have a short time, so this one looks at
// the time that a user gets.
func TestPairTime(t *testing.T) {
	f, err := Open(folder(t, `{`+good+`}`), Options{Shared: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if f.pairTime != 10*time.Minute {
		t.Errorf("a pairing can take %v", f.pairTime)
	}
}
