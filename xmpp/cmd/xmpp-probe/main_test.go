package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"echo"}, {"live"}, {"live", "-config", "x", "more"}, {"live", "-server", "example.org"}} {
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
		"config.json": `{"ca":"` + dir + `/cert.pem","password":"` + dir + `/password","host":"ejabberd"}`,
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

// TestBeforeTLS: the proofs of tls need these two to read what was sent.
func TestBeforeTLS(t *testing.T) {
	record := func(kind byte, n int) string {
		return string([]byte{kind, 3, 1, 0, byte(n)}) + strings.Repeat("x", n)
	}
	sent := []byte("<starttls/>" + record(0x16, 200) + record(0x14, 1) + record(0x17, 30) + record(0x17, 90))
	if got := beforeTLS(sent); got != "<starttls/>" {
		t.Errorf("%q", got)
	}
	if got := application(sent); got != 2 {
		t.Error(got)
	}
	if got := beforeTLS([]byte("<auth/>")); got != "<auth/>" || harmless(got) || !harmless("<starttls/>") {
		t.Errorf("%q", got)
	}
}

func TestProofs(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range proofs {
		if seen[p.name] || p.run == nil || !strings.Contains(p.name, ": ") {
			t.Error(p.name)
		}
		seen[p.name] = true
	}
	for _, f := range forms {
		if !strings.Contains(f.stanza("bot@chat.test", "1"), fmt.Sprintf("id='%s'", "1")) {
			t.Error(f.name)
		}
	}
}
