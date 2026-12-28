package engine_test

import (
	"testing"

	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
	"github.com/cortexobscura/orca-bridges/peer/internal/engine/transporttest"
)

// TestContract: the false network of the other tests does what a real one must do.
func TestContract(t *testing.T) {
	transporttest.Run(t, func(*testing.T) (g transporttest.Group) {
		g.Transport, g.Self, g.Peer, g.Guest, g.Write, g.Visit, g.Delete, g.Spoil, g.End = engine.FakeGroup()
		return g
	})
}
