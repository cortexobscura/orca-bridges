package matrix_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestOnlyThisPackageHasTheLibrary keeps the dependencies of this bridge out of
// the rest of the repository, which has the standard library alone.
func TestOnlyThisPackageHasTheLibrary(t *testing.T) {
	const module = "github.com/cortexobscura/orca-bridges/"
	out, err := exec.CommandContext(t.Context(), "go", "list", "-f",
		`{{.ImportPath}}|{{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}`, module+"...").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	seen := false
	for line := range strings.Lines(string(out)) {
		name, imports, _ := strings.Cut(strings.TrimSpace(line), "|")
		if strings.Contains(name, ".test") {
			continue // a package that go builds for a test; its imports are in the lists of the real one
		}
		inside := strings.HasPrefix(name, module+"matrix/internal/matrix")
		for one := range strings.FieldsSeq(imports) {
			first, _, _ := strings.Cut(one, "/")
			foreign := strings.Contains(first, ".") && !strings.HasPrefix(one, module)
			seen = seen || (foreign && inside)
			if foreign && !inside {
				t.Errorf("%s imports %s", name, one)
			}
		}
	}
	if !seen {
		t.Error("the test does not see the imports of this package")
	}
}
