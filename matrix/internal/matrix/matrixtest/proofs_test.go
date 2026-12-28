package matrixtest_test

import (
	"os"
	"testing"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix/matrixtest"
)

func TestMain(m *testing.M) {
	matrixtest.Child()
	os.Exit(m.Run())
}

// TestProofs runs the proofs with real encryption and a small homeserver in
// this process. `make live` runs the same ones against Tuwunel. It is not in the
// package matrix, so that it runs beside those tests, with a time limit of its own.
func TestProofs(t *testing.T) { prove(t, false) }

// TestLongProofs begins together with TestProofs. Go starts the parts of one test in
// any order, and a long one that comes last would make all of it that much longer.
func TestLongProofs(t *testing.T) { prove(t, true) }

func prove(t *testing.T, long bool) {
	t.Parallel()
	server := matrixtest.NewServer()
	t.Cleanup(server.Close)
	for _, p := range matrixtest.Proofs(matrixtest.Env{URL: server.URL, Runs: 2}) {
		if p.Long != long {
			continue
		}
		t.Run(p.Name, func(t *testing.T) {
			if !p.Alone {
				t.Parallel()
			}
			if err := p.Run(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
