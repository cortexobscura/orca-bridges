package deltachat

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPin(t *testing.T) {
	p, err := readPin()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^v2\.\d+\.\d+$`).MatchString(p.Version) || len(p.SHA256) != 4 {
		t.Errorf("got %+v", p)
	}
	for _, goos := range []string{"darwin", "linux"} {
		for _, goarch := range []string{"arm64", "amd64"} {
			name, err := platform(goos, goarch)
			if err != nil || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(p.SHA256[name]) {
				t.Errorf("%s/%s: %q, %v", goos, goarch, p.SHA256[name], err)
			}
		}
	}
	if _, err := platform("windows", "amd64"); err == nil {
		t.Error("windows has no pin")
	}
}

func TestStartRefusesAnotherBinary(t *testing.T) {
	if _, err := Start(os.Args[0], t.TempDir()); err == nil || !strings.Contains(err.Error(), "not the pinned core") {
		t.Errorf("got %v", err)
	}
}

func TestFetch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/core" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("binary"))
	}))
	defer server.Close()
	sum := sha256.Sum256([]byte("binary"))
	digest := hex.EncodeToString(sum[:])

	dir := t.TempDir()
	path, err := fetch(t.Context(), server.URL+"/core", digest, filepath.Join(dir, "core"))
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("got %v, %v", info, err)
	}

	empty := t.TempDir()
	for url, digest := range map[string]string{"/core": strings.Repeat("0", 64), "/missing": digest} {
		if _, err := fetch(t.Context(), server.URL+url, digest, filepath.Join(empty, "core")); err == nil {
			t.Errorf("%s was accepted", url)
		}
	}
	if left, _ := os.ReadDir(empty); len(left) != 0 {
		t.Errorf("a refused download left %v", left)
	}
}
