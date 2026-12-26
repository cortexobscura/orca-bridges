package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigStopsTheStart(t *testing.T) {
	w := newWorld(t, "answer")
	good, err := json.Marshal(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.dir, "config.json")
	load := func(b string) error {
		if err := os.WriteFile(path, []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadConfig(path)
		return err
	}
	if err = load(string(good)); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string]string{
		"two values": string(good) + `{"allowed_user_ids":[1]}`,
		"cut":        string(good[:len(good)-1]),
		"too large":  string(good) + strings.Repeat(" ", 64<<10),
		"empty":      "",
		"null":       "null",
	} {
		if load(b) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	limit := func(name string, value int) string {
		return `{"limits":{"` + name + `":` + string(must(json.Marshal(value))) + `}}`
	}
	cases := map[string]string{
		"same id two times":     `{"allowed_user_ids":[1001,1001]}`,
		"0 beside an id":        `{"allowed_user_ids":[1001,0]}`,
		"negative id":           `{"allowed_user_ids":[-1]}`,
		"id that would wrap":    `{"allowed_user_ids":[4294968297]}`,
		"one id, no list":       `{"allowed_user_ids":1001}`,
		"negative channel":      `{"channel_id":-7}`,
		"chat name":             `{"chat_id":"home"}`,
		"no chat":               `{"chat_id":""}`,
		"terminal with no term": `{"mailbox_terminal":"` + strings.TrimPrefix(terminal, "term_") + `"}`,
		"username with a space": `{"username":"kali two"}`,
		"username with a line":  `{"username":"kali\n"}`,
		"no username":           `{"username":""}`,
		"long username":         `{"username":"` + strings.Repeat("k", 65) + `"}`,
		"password in server":    `{"server":"https://kali:x@chat.example.org"}`,
		"relative token":        `{"token_file":"token"}`,
		"relative orca":         `{"orca_bin":"orca"}`,
	}
	for name, span := range map[string][2]int{
		"question_chars": {1, 2000}, "questions_per_minute": {1, 60}, "questions_per_hour": {1, 600}, "waiting_questions": {1, 32},
		"answer_wait_seconds": {10, 7200}, "answer_chars": {100, 20000}, "missed_message_seconds": {10, 3600},
	} {
		cases[name+" too small"] = limit(name, span[0]-1)
		cases[name+" too large"] = limit(name, span[1]+1)
		for _, v := range span {
			if err := load(merged(t, good, limit(name, v))); err != nil {
				t.Errorf("%s = %d: %v", name, v, err)
			}
		}
	}
	for name, change := range cases {
		if load(merged(t, good, change)) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Go keeps the last of two equal fields, and mixes the elements of two lists:
// the role of the first user then goes to the second one.
func TestRepeatedFieldStopsTheStart(t *testing.T) {
	w := withMember(t, "answer")
	w.cfg.Users = nil
	good := strings.Replace(string(must(json.Marshal(w.cfg))), `"users":null`, "USERS", 1)
	path := filepath.Join(w.dir, "config.json")
	for users, ok := range map[string]bool{
		`"users":[{"id":1001,"role":"owner"},{"id":1004,"role":"member"}]`:        true,
		`"users":[{"id":1001,"role":"owner"}],"users":[{"id":1004}]`:              false,
		`"users":[{"id":1004,"role":"member","role":"owner"}]`:                    false,
		`"users":[{"id":1004,"role":"member","ROLE":"owner"}]`:                    false,
		`"users":[{"id":1004,"role":"member","ro\u006ce":"owner"}]`:               false,
		`"users":[{"id":1001,"role":"owner"}],"u\u017fers":[{"id":1004}]`:         false, // A long s, which go reads as an s.
		`"users":[{"id":1001,"role":"owner"}],"username":"kali"`:                  false,
		`"users":[{"id":1001,"role":"owner"}],"limits":{},"limits":{}`:            false,
		`"users":[{"id":1001,"role":"owner"}],"allowed_user_ids":null,"users":[]`: false,
	} {
		if err := os.WriteFile(path, []byte(strings.Replace(good, "USERS", users, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadConfig(path)
		if (err == nil) != ok || !ok && !strings.Contains(err.Error(), "more than one time") {
			t.Errorf("%s: got %v", users, err)
		}
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// merged returns config b with the fields of change in it.
func merged(t *testing.T, b []byte, change string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(change), &m); err != nil {
		t.Fatal(err)
	}
	return string(must(json.Marshal(m)))
}

func TestReadTokenRefusesOtherFiles(t *testing.T) {
	dir := t.TempDir()
	large := filepath.Join(dir, "large")
	// The start of the file alone would be a good token.
	if err := os.WriteFile(large, []byte(goodPAT+strings.Repeat("\n", 2000)), 0o600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(dir, "private")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"a folder": private, "nothing": filepath.Join(dir, "none"), "too large": large} {
		if token, err := ReadToken(path); err == nil || token != "" || strings.Contains(err.Error(), goodPAT) {
			t.Errorf("%s: got %q, %v", name, token, err)
		}
	}
}
