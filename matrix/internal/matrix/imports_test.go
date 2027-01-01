package matrix_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestOnlyThisPackageHasTheLibrary keeps the dependencies of this bridge, the ssh
// client of sshchat, the irc library of the irc part, the html parser of the
// fediverse part and the xmpp library of the xmpp part out of the rest of the repository, which has the standard library alone. A folder of the list can import
// only what stands there, and what is below that. The test reads each go file, so no build tag and no name of a system
// hides an import, and a saved result of the test does not count after a change of any
// of them.
func TestOnlyThisPackageHasTheLibrary(t *testing.T) {
	const module = "github.com/cortexobscura/orca-bridges/"
	allowed := map[string][]string{
		"fediverse/internal/lab":            {"golang.org/x/net/html"},
		"fediverse/internal/text":           {"golang.org/x/net/html"},
		"irc/cmd/irc-probe":                 {"github.com/ergochat/irc-go"},
		"irc/internal/chat":                 {"github.com/ergochat/irc-go"},
		"irc/internal/lab":                  {"github.com/ergochat/irc-go"},
		"irc/internal/mail":                 {"github.com/ergochat/irc-go"},
		"matrix/internal/matrix":            {"go.mau.fi/util", "maunium.net/go/mautrix", "modernc.org/sqlite"},
		"matrix/internal/matrix/matrixtest": {"maunium.net/go/mautrix"},
		"sshchat/internal/room":             {"golang.org/x/crypto/ssh"},
		"xmpp/cmd/xmpp-probe":               {"mellium.im/xmpp"},
		"xmpp/internal/chat":                {"mellium.im/sasl", "mellium.im/xmpp"},
	}
	root := filepath.Join("..", "..", "..")
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal("this is not the top of the repository:", err)
	}
	seen := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if d.IsDir() && (name == ".git" || name == "site/node_modules") {
			return fs.SkipDir
		}
		if d.IsDir() || filepath.Ext(path) != ".go" {
			return nil
		}
		folder := filepath.ToSlash(filepath.Dir(name))
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, i := range file.Imports {
			one, err := strconv.Unquote(i.Path.Value)
			if err != nil {
				return err
			}
			first, _, _ := strings.Cut(one, "/")
			if !strings.Contains(first, ".") || strings.HasPrefix(one, module) {
				continue
			}
			seen[folder] = true
			if !slices.ContainsFunc(allowed[folder], func(l string) bool { return one == l || strings.HasPrefix(one, l+"/") }) {
				t.Errorf("%s imports %s", name, one)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for folder := range allowed {
		if !seen[folder] {
			t.Errorf("the test does not see the imports of %s", folder)
		}
	}
}
