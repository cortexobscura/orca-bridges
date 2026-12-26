package main

import (
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const token = "kallisti_pat_abcdefgh12345678"

// A setup that is not safe must stop the program before it uses the network or
// makes a state file. The offline check does neither at any time.
func TestStart(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		field string
		value any
		mode  os.FileMode
		args  []string
		want  string // a part of the error, or "" for none
	}{
		"offline check":          {"", nil, 0o600, []string{"-check-config"}, ""},
		"offline check, dry run": {"", nil, 0o600, []string{"-check-config", "-dry-run"}, ""},
		"nobody is allowed":      {"allowed_user_ids", []int{}, 0o600, nil, "allowed_user_ids"},
		"unknown field":          {"allow_all", true, 0o600, nil, "allow_all"},
		"others read the token":  {"", nil, 0o644, nil, "token file"},
		"no orca":                {"orca_bin", "/nonexistent", 0o600, nil, "orca_bin"},
		"dry run is checked too": {"allowed_user_ids", []int{0}, 0o600, []string{"-dry-run"}, "allowed_user_ids"},
	} {
		dir := t.TempDir()
		config := map[string]any{
			"server": server.URL, "username": "kali", "channel_id": 7, "allowed_user_ids": []int{1001},
			"bot_id": "00000000-0000-4000-8000-000000000001", "mailbox_terminal": "term_00000000-0000-4000-8000-000000000004",
			"token_file": filepath.Join(dir, "token"), "state_file": filepath.Join(dir, "state", "state.json"), "orca_bin": self,
		}
		if c.field != "" {
			config[c.field] = c.value
		}
		b, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "config.json")
		if err = os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, "token"), []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		if err = os.Chmod(filepath.Join(dir, "token"), c.mode); err != nil {
			t.Fatal(err)
		}
		err = run(append([]string{"-config", path}, c.args...))
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: got %v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), token)):
			t.Errorf("%s: got %v", name, err)
		}
		if n := requests.Load(); n != 0 {
			t.Errorf("%s: %d requests", name, n)
		}
		if _, err = os.Stat(filepath.Join(dir, "state")); !os.IsNotExist(err) {
			t.Errorf("%s: a state folder exists", name)
		}
	}
}

func TestHelpIsNoFailure(t *testing.T) {
	if err := run([]string{"-h"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("got %v", err)
	}
}
