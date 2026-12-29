package bridge

import (
	"context"
	"runtime/pprof"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
)

// batchCore gives one batch of events. With ends, core ends before anyone reads it.
type batchCore struct {
	*fakeCore
	batch    []deltachat.Event
	ends     bool
	startErr error
}

func (c *batchCore) Events(ctx context.Context, account uint32) ([]deltachat.Event, error) {
	if batch := c.batch; batch != nil {
		c.batch = nil
		if c.ends {
			c.Kill()
		}
		return batch, nil
	}
	return c.fakeCore.Events(ctx, account)
}

func (c *batchCore) StartIO(ctx context.Context, account uint32) error {
	if c.startErr != nil {
		return c.startErr
	}
	return c.fakeCore.StartIO(ctx, account)
}

func batchOf(n int) []deltachat.Event {
	batch := make([]deltachat.Event, n)
	for i := range batch {
		batch[i].MsgID = uint32(i + 1) // #nosec G115 -- a small number
	}
	return batch
}

// listeners counts the goroutines of Listen in the whole process, so a test that
// uses it must not be parallel.
func listeners(t *testing.T) int {
	t.Helper()
	var stacks strings.Builder
	if err := pprof.Lookup("goroutine").WriteTo(&stacks, 2); err != nil {
		t.Fatal(err)
	}
	return strings.Count(stacks.String(), "bridge.Listen.func1(")
}

// Nobody reads the events of a core that is gone. Its reader must not wait until the
// bridge stops.
func TestUnreadEventsAtTheEndOfCore(t *testing.T) {
	for name, core := range map[string]batchCore{
		"core ends":     {ends: true},
		"StartIO fails": {startErr: errDead},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T, x *fixture) {
				start, starts := x.start, 0
				x.start = func(binary, accounts string) (Core, error) {
					c, err := start(binary, accounts)
					if err != nil {
						return nil, err
					}
					starts++
					next := core
					next.fakeCore, next.batch = c.(*fakeCore), batchOf(5000)
					return &next, nil
				}
				x.ok(t, func() {
					nap(5 * time.Minute)
					if starts < 5 {
						t.Errorf("core was started only %d times", starts)
					}
					equal(t, "the ends of core in the log", strings.Count(x.log.String(), "core does not run"), starts)
					equal(t, "the readers that are left", listeners(t), 0)
				})
			})
		})
	}
}

// A reader that is still there gets all events of a core that runs. Of one that
// ended it gets as many as the channel holds, and then the end.
func TestListenKeepsEvents(t *testing.T) {
	for name, one := range map[string]struct {
		ends      bool
		sent, got int
	}{
		"core runs":                          {false, 5000, 5000},
		"core ended with a full channel":     {true, 1000, 1000},
		"core ended with more than it holds": {true, 5000, 1000},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &batchCore{fakeCore: &fakeCore{t: t, db: &database{}, done: make(chan struct{})}, batch: batchOf(one.sent), ends: one.ends}
				events := Listen(t.Context(), c, 1)
				synctest.Wait()
				for i := range one.got {
					if e, ok := <-events; !ok || e.MsgID != uint32(i+1) { // #nosec G115 -- a small number
						t.Fatalf("event %d: got %d, %v", i+1, e.MsgID, ok)
					}
				}
				c.Kill()
				if e, ok := <-events; ok {
					t.Errorf("the event %d came after the end", e.MsgID)
				}
			})
		})
	}
}
