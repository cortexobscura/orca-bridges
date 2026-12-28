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
func TestProofs(t *testing.T) {
	server := matrixtest.NewServer()
	t.Cleanup(server.Close)
	for _, p := range matrixtest.Proofs(matrixtest.Env{URL: server.URL, Runs: 2}) {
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
