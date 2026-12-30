// Package lab starts a real ergo on this computer, and clients for it. It is for the
// probe and for tests.
package lab

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
)

// A lab is the place of one proof: its servers, its clients and its notes. Nothing in
// it can be reached from another computer.
type Lab struct {
	ctx       context.Context
	Ergo, Dir string
	Notes     []string
	lock      sync.Mutex
	end       []func()
}

func (l *Lab) Note(format string, args ...any) {
	l.Notes = append(l.Notes, fmt.Sprintf(format, args...))
}

// Later runs f at the end of the proof, the last one first.
func (l *Lab) Later(f func()) {
	l.lock.Lock()
	defer l.lock.Unlock()
	l.end = append(l.end, f)
}

func (l *Lab) close() {
	for i := len(l.end) - 1; i >= 0; i-- {
		_ = Safely(func() error { l.end[i](); return nil }) // the others must run too
	}
}

// Safely makes an error out of a panic. Without it, the servers would go on after the
// end of the probe. Each goroutine of a proof needs its own.
func Safely(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return f()
}

// New makes a lab with this ergo in a folder that is there.
func New(ctx context.Context, ergo, dir string) *Lab { return &Lab{ctx: ctx, Ergo: ergo, Dir: dir} }

// Run runs f, and then ends the servers and clients.
func (l *Lab) Run(f func() error) error {
	defer l.close()
	return Safely(f)
}
