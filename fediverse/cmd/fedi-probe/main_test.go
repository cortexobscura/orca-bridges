package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/text"
)

func TestArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"echo"}, {"live"}, {"live", "-config", "x", "more"}, {"live", "-server", "https://example.org"}} {
		if err := run(t.Context(), args, nil); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Errorf("%q: %v", args, err)
		}
	}
	if err := run(t.Context(), []string{"live", "-config", filepath.Join(t.TempDir(), "none")}, nil); err == nil {
		t.Error("it starts with no config")
	}
}

// TestRefusesTheInternet: the probe must not start on a normal computer.
func TestRefusesTheInternet(t *testing.T) {
	if runtime.GOOS == "linux" {
		if b, err := os.ReadFile("/proc/net/route"); err != nil || !strings.Contains(string(b), "\t00000000\t") {
			t.Skip("this computer has no way out")
		}
	}
	dir := t.TempDir()
	const pem = "-----BEGIN CERTIFICATE-----\nMIIBhTCCASugAwIBAgIQIRi6zePL6mKjOipn+dNuaTAKBggqhkjOPQQDAjASMRAw\nDgYDVQQKEwdBY21lIENvMB4XDTE3MTAyMDE5NDMwNloXDTE4MTAyMDE5NDMwNlow\nEjEQMA4GA1UEChMHQWNtZSBDbzBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABD0d\n7VNhbWvZLWPuj/RtHFjvtJBEwOkhbN/BnnE8rnZR8+sbwnc/KhCk3FhnpHZnQz7B\n5aETbbIgmuvewdjvSBSjYzBhMA4GA1UdDwEB/wQEAwICpDATBgNVHSUEDDAKBggr\nBgEFBQcDATAPBgNVHRMBAf8EBTADAQH/MCkGA1UdEQQiMCCCDmxvY2FsaG9zdDo1\nNDUzgg4xMjcuMC4wLjE6NTQ1MzAKBggqhkjOPQQDAgNIADBFAiEA2zpJEPQyz6/l\nWf86aX6PepsntZv2GYlA5UpabfT2EZICICpJ5h/iI+i341gBmLiAFQOyTDT+/wQc\n6MF9+Yw1Yy0t\n-----END CERTIFICATE-----\n"
	for name, content := range map[string]string{
		"cert.pem": pem, "password": "pass",
		"config.json": `{"ca":"` + dir + `/cert.pem","password":"` + dir + `/password","servers":[{"url":"https://one.test","login":"%s"},{"url":"https://two.test","login":"%s"}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := run(t.Context(), []string{"live", "-config", filepath.Join(dir, "config.json")}, nil)
	if err == nil || !strings.Contains(err.Error(), "way out") && !strings.Contains(err.Error(), "only in the container") {
		t.Error(err)
	}
}

// TestAnswer: only the name of the owner is a name in an answer, in each form.
func TestAnswer(t *testing.T) {
	owner := &person{address: "owner@two.test"}
	other := &person{Account: masto.Account{Username: "carol"}, server: &place{domain: "one.test"}}
	for _, f := range nameForms {
		p := answer(owner, "1", fill(f.text, "word", other))
		rest, ok := strings.CutPrefix(p.Text, "@owner@two.test ")
		if !ok || p.Visibility != masto.Direct || p.ReplyTo != "1" {
			t.Errorf("%s: %+v", f.name, p)
		}
		for i := range rest {
			if rest[i] == '@' && rest[i-1] != '\\' {
				t.Errorf("%s: %q has a bare @", f.name, rest)
			}
		}
	}
}

func TestLongText(t *testing.T) {
	parts := text.Split(longText(10000), 4000, write)
	if len(parts) < 3 || !strings.Contains(strings.Join(parts, ""), "\n\n\n") {
		t.Errorf("%d parts", len(parts))
	}
	for _, p := range parts {
		if utf8.RuneCountInString(write(p)) > 4000 {
			t.Error("a part is too long")
		}
	}
}
