package probe

import (
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb"
)

func TestWatch(t *testing.T) {
	t.Parallel()
	w, start := watch{}, time.Now()
	row := chatdb.Row{ID: 1, FromMe: "0", Text: "a"}
	see := func(what string, at time.Duration, wantSame, wantAge time.Duration, wantFlip bool) {
		t.Helper()
		if same, age, flip := w.look(row, start.Add(at)); same != wantSame || age != wantAge || flip != wantFlip {
			t.Errorf("%s: got %v, %v, %v", what, same, age, flip)
		}
	}
	see("the first look", 0, 0, 0, false)
	see("the same row", 2*time.Second, 2*time.Second, 2*time.Second, false)
	row.Delivery.Delivered = "1"
	see("only the delivery changed", 3*time.Second, 3*time.Second, 3*time.Second, false)
	row.Text = "b"
	see("the text changed", 4*time.Second, 0, 4*time.Second, false)
	see("the same again", 6*time.Second, 2*time.Second, 6*time.Second, false)
	row.FromMe = "1"
	see("a flip", 7*time.Second, 0, 7*time.Second, true)
	see("after the flip", 8*time.Second, time.Second, 8*time.Second, false)
}
