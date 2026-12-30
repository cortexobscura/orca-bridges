package main

import (
	"bufio"
	"net"
	"strings"
	"sync"
	"time"
)

// A wire is a connection that can go dead as a network does: no byte arrives any
// more, a write still seems to work, and neither side hears of an end.
type wire struct {
	net.Conn
	dead, closed chan struct{}
	die, end     sync.Once
}

func newWire(c net.Conn) *wire {
	return &wire{Conn: c, dead: make(chan struct{}), closed: make(chan struct{})}
}

func (w *wire) kill() { w.die.Do(func() { close(w.dead) }) }

func (w *wire) isDead() bool {
	select {
	case <-w.dead:
		return true
	default:
		return false
	}
}

func (w *wire) Read(b []byte) (int, error) {
	n, err := w.Conn.Read(b)
	if w.isDead() {
		<-w.closed
		return 0, net.ErrClosed
	}
	return n, err
}

func (w *wire) Write(b []byte) (int, error) {
	if w.isDead() {
		return len(b), nil
	}
	return w.Conn.Write(b)
}

func (w *wire) Close() error {
	w.end.Do(func() { close(w.closed) })
	if w.isDead() {
		return nil // the server hears nothing
	}
	return w.Conn.Close()
}

// bury ends the connection also for the server.
func (w *wire) bury() {
	if w != nil {
		_ = w.Close()
		_ = w.Conn.Close()
	}
}

// A filter makes a server that has no account-tag out of one that has it. The
// server gets a request for a capability that does not exist, so it refuses it.
type filter struct {
	net.Conn
	in   *bufio.Reader
	rest string
}

const (
	hidden = "account-tag"
	noSuch = "account-xyz"
)

func newFilter(c net.Conn) *filter { return &filter{Conn: c, in: bufio.NewReader(c)} }

func (f *filter) Write(b []byte) (int, error) {
	if _, err := f.Conn.Write([]byte(strings.ReplaceAll(string(b), hidden, noSuch))); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (f *filter) Read(b []byte) (int, error) {
	if f.rest == "" {
		line, err := f.in.ReadString('\n')
		if err != nil {
			return 0, err
		}
		f.rest = withoutTag(line)
	}
	n := copy(b, f.rest)
	f.rest = f.rest[n:]
	return n, nil
}

func (f *filter) SetDeadline(t time.Time) error { return f.Conn.SetDeadline(t) }

func withoutTag(line string) string {
	if strings.Contains(line, " LS ") {
		line = strings.ReplaceAll(line, hidden+" ", "")
	}
	return strings.ReplaceAll(line, noSuch, hidden)
}
