package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPostNeedsABridgeAndAText(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "it's a config.json")
	b, err := json.Marshal(map[string]any{
		"server": "https://chat.example.org", "username": "kali", "channel_id": 7, "allowed_user_ids": []int{1001},
		"bot_id": "00000000-0000-4000-8000-000000000001", "mailbox_terminal": "term_00000000-0000-4000-8000-000000000004",
		"token_file": filepath.Join(dir, "token"), "state_file": filepath.Join(dir, "state.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(config, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = post(config, "", strings.NewReader("hello"), io.Discard); err == nil || !strings.Contains(err.Error(), "not posted: no bridge") {
		t.Errorf("got %v", err)
	}
	if err = run([]string{"post", "-config", config, "-file", filepath.Join(dir, "none")}); err == nil || !strings.Contains(err.Error(), "none") {
		t.Errorf("got %v", err)
	}
	if err = run([]string{"post", "-config", config, "hello"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("got %v", err)
	}
	line, err := postCommand(config)
	if err != nil || !strings.HasSuffix(line, `/it'\''s a config.json'`) || !strings.Contains(line, "' post -config '/") {
		t.Errorf("got %s, %v", line, err)
	}
}
