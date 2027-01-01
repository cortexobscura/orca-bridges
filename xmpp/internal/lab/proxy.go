package lab

import (
	"bytes"
	"context"
	"net"
	"sync"
	"time"
)

// A Proxy stands between a client and the server. It keeps what the client sends, and can
// break the connection in several ways.
type Proxy struct {
	Address string
	// Change can change what the server sends. Set it before the first connection.
	Change func([]byte) []byte

	listener net.Listener
	target   string
	lock     sync.Mutex
	sent     bytes.Buffer
	conns    []net.Conn
	frozen   bool
	deaf     bool
	limit    int // how many bytes more of the client go on, or -1
}

// NewProxy listens on this computer only.
func NewProxy(ctx context.Context, target string) (*Proxy, error) {
	var c net.ListenConfig
	l, err := c.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{Address: l.Addr().String(), listener: l, target: target, limit: -1}
	go p.accept()
	return p, nil
}

func (p *Proxy) accept() {
	for {
		c, err := p.listener.Accept()
		if err != nil {
			return
		}
		s, err := net.DialTimeout("tcp", p.target, 5*time.Second)
		if err != nil {
			_ = c.Close()
			continue
		}
		p.lock.Lock()
		p.conns = append(p.conns, c, s)
		p.lock.Unlock()
		go p.copy(s, c, true)
		go p.copy(c, s, false)
	}
}

func (p *Proxy) copy(to, from net.Conn, client bool) {
	defer func() { _, _ = to.Close(), from.Close() }()
	b := make([]byte, 32<<10)
	for {
		n, err := from.Read(b)
		part := b[:n]
		p.lock.Lock()
		frozen := p.frozen || !client && p.deaf
		cut := false
		if client {
			p.sent.Write(part)
			if p.limit >= 0 && !frozen {
				if cut = n >= p.limit; cut {
					part = part[:p.limit]
				}
				p.limit -= len(part)
			}
		}
		p.lock.Unlock()
		if !client && p.Change != nil {
			part = p.Change(part)
		}
		if !frozen && len(part) > 0 {
			if _, err := to.Write(part); err != nil {
				return
			}
		}
		if cut {
			p.lock.Lock()
			p.limit = -1
			p.lock.Unlock()
			return
		}
		if err != nil {
			return
		}
	}
}

// Sent is all that the clients sent until now.
func (p *Proxy) Sent() []byte {
	p.lock.Lock()
	defer p.lock.Unlock()
	return bytes.Clone(p.sent.Bytes())
}

// CutAfter ends the connection after this many more bytes of the client.
func (p *Proxy) CutAfter(n int) {
	p.lock.Lock()
	defer p.lock.Unlock()
	p.limit = n
}

// Freeze throws away all that comes from now on, in both directions, and tells nobody. This
// is what a phone that lost its network looks like.
func (p *Proxy) Freeze(on bool) {
	p.lock.Lock()
	defer p.lock.Unlock()
	p.frozen = on
}

// Deaf throws away only what the server sends, so the client hears no answer.
func (p *Proxy) Deaf(on bool) {
	p.lock.Lock()
	defer p.lock.Unlock()
	p.deaf = on
}

// Cut ends all connections.
func (p *Proxy) Cut() {
	p.lock.Lock()
	defer p.lock.Unlock()
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
}

func (p *Proxy) Close() {
	_ = p.listener.Close()
	p.Cut()
}
