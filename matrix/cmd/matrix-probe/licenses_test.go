package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const licenseList = "../../licenses.txt"

var licenseFile = regexp.MustCompile(`(?i)^(licen[sc]e|copying|notice|copyright|patents)`)

// TestLicenses compares licenses.txt with the modules that go into the programs
// of this bridge, on each system that `make build` names. A person reads each
// license. The sum says that it is still the text that the person has read.
func TestLicenses(t *testing.T) {
	// a change of these two makes a saved result of this test old.
	b, err := os.ReadFile(licenseList)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.ReadFile("../../../go.mod"); err != nil {
		t.Fatal(err)
	}
	listed := map[string]string{} // module, file and sum, to the license
	for lines := bufio.NewScanner(bytes.NewReader(b)); lines.Scan(); {
		line := lines.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 4 {
			t.Fatalf("a line needs module, file, license and sum: %q", line)
		}
		key := f[0] + " " + f[1] + " " + f[3]
		if listed[key] != "" {
			t.Errorf("two times in the list: %s", key)
		}
		listed[key] = f[2]
	}
	found := map[string]bool{}
	for _, system := range []string{"darwin/arm64", "darwin/amd64", "linux/arm64", "linux/amd64"} {
		licensesOf(t, system, found)
	}
	for _, key := range slices.Sorted(maps.Keys(found)) {
		if listed[key] == "" {
			f := strings.Fields(key)
			t.Errorf("not in the list, read the file and add: %s %s <license> %s", f[0], f[1], f[2])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(listed)) {
		if !found[key] {
			t.Errorf("in the list, but not in the program: %s", key)
		}
	}
}

// licensesOf adds the license files of the modules in the programs: those next
// to a package that is in, and those of the folders above it.
func licensesOf(t *testing.T, system string, found map[string]bool) {
	t.Helper()
	goos, arch, _ := strings.Cut(system, "/")
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", // #nosec G204 -- fixed arguments
		`{{with .Module}}{{if not .Main}}{{.Path}}|{{.Dir}}|{{$.Dir}}{{end}}{{end}}`, "../...")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+arch)
	var problem strings.Builder
	cmd.Stderr = &problem
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v: %s", system, err, problem.String())
	}
	seen, has := map[string]bool{}, map[string]bool{}
	for line := range strings.Lines(string(out)) {
		f := strings.Split(strings.TrimSpace(line), "|")
		if len(f) != 3 {
			continue // the standard library, or this repository
		}
		module, top, dir := f[0], f[1], f[2]
		has[module] = has[module] || false
		for ; ; dir = filepath.Dir(dir) {
			if !seen[dir] {
				seen[dir] = true
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range entries {
					if e.IsDir() || filepath.Ext(e.Name()) == ".go" || !licenseFile.MatchString(e.Name()) {
						continue
					}
					text, err := os.ReadFile(filepath.Join(dir, e.Name())) // #nosec G304 -- a module of go.mod
					if err != nil {
						t.Fatal(err)
					}
					name, err := filepath.Rel(top, filepath.Join(dir, e.Name()))
					if err != nil {
						t.Fatal(err)
					}
					found[fmt.Sprintf("%s %s %x", module, filepath.ToSlash(name), sha256.Sum256(text))] = true
					has[module] = true
				}
			}
			if dir == top || len(dir) <= len(top) {
				break
			}
		}
	}
	if len(has) == 0 {
		t.Fatal("the test sees no module")
	}
	for module, some := range has {
		if !some {
			t.Errorf("%s has no license file", module)
		}
	}
}
