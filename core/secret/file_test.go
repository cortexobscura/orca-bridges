package secret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "password")
	read := func(content string, mode os.FileMode) (string, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return ReadFile(path, "password_file")
	}
	for content, want := range map[string]string{"hush": "hush", "hush\n": "hush", "hush\r\n": "hush", " a b \n": " a b ", "é\n": "é"} {
		if got, err := read(content, 0o600); got != want || err != nil {
			t.Errorf("%q gives %q, %v", content, got, err)
		}
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o620, 0o666} {
		if got, err := read("hush\n", mode); got != "" || err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("mode %o gives %q, %v", mode, got, err)
		}
	}
	for _, content := range []string{"", "\n", "hush\nhush", "hush\x00", "hush\xff", "hush" + strings.Repeat("x", maxFile)} {
		if got, err := read(content, 0o600); got != "" || err == nil || strings.Contains(err.Error(), "hush") {
			t.Errorf("%.10q gives %q, %v", content, got, err)
		}
	}
	if _, err := ReadFile(filepath.Dir(path), "password_file"); err == nil {
		t.Error("a folder is taken")
	}
	if _, err := ReadFile(path+"x", "password_file"); err == nil || !strings.HasPrefix(err.Error(), "password_file: ") {
		t.Error(err)
	}
}
