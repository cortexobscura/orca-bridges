package bridge

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

// The library names rooms and people in its errors, and the log of the service must not.
func TestReason(t *testing.T) {
	const private = "!room:example.org @owner:example.org"
	for _, c := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("sync %s: %w: %s", private, matrix.ErrToken, private), "run kali-matrix setup"},
		{Stop{explain(fmt.Errorf("sync %s: %w", private, matrix.ErrToken))}, "run kali-matrix setup"},
		{fmt.Errorf("%s: %w: %s", private, matrix.ErrStore, private), "the key store failed"},
		{fmt.Errorf("%s: %w: %w: %s", private, matrix.ErrStore, matrix.ErrDamaged, private), "the key store is damaged: see"},
		{Stop{errPair}, "run kali-matrix pair"},
		{errors.New("save state: no space left"), "no space left"},
	} {
		if got := Reason(c.err); strings.Contains(got, "example.org") || !strings.Contains(got, c.want) {
			t.Errorf("%v: %s", c.err, got)
		}
	}
}
