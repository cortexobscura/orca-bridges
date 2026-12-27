package probe

import (
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb"
)

// watch knows since when each open row is there, and since when it is the same.
// It is only in the memory: after a new start, each row must be the same for the
// whole time again.
//
// The times have the clock that stands still while the computer sleeps, because
// Messages also does nothing in this time.
type watch map[int64]sight

type sight struct {
	row         chatdb.Row
	first, same time.Time
}

// look takes the present form of a row. flipped is true when it looked like a
// received one before, and now this account sent it.
func (w watch) look(row chatdb.Row, now time.Time) (same, age time.Duration, flipped bool) {
	row = row.Stable()
	s, known := w[row.ID]
	switch {
	case !known:
		s = sight{row: row, first: now, same: now}
	case s.row != row:
		flipped = s.row.FromMe == "0" && row.FromMe == "1"
		s.row, s.same = row, now
	}
	w[row.ID] = s
	return now.Sub(s.same), now.Sub(s.first), flipped
}
