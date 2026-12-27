package kallisti

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// relay passes bytes between the client and the server. After cut, the
// connections that it has go silent with no reset, and new ones work.
type relay struct {
	net.Listener
	accepted, dead atomic.Int64
}

func (r *relay) serve(server string) {
	for {
		in, err := r.Accept()
		if err != nil {
			return
		}
		n := r.accepted.Add(1)
		out, err := net.Dial("tcp", server)
		if err != nil {
			_ = in.Close()
			continue
		}
		pass := func(to, from net.Conn) {
			defer to.Close()
			b := make([]byte, 32<<10)
			for {
				size, err := from.Read(b)
				if err != nil {
					return
				}
				if n > r.dead.Load() {
					_, _ = to.Write(b[:size])
				}
			}
		}
		go pass(out, in)
		go pass(in, out)
	}
}

func (r *relay) cut() { r.dead.Store(r.accepted.Load()) }

func TestDeadConnectionIsNotUsedAgain(t *testing.T) {
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("got %s", r.Proto)
		}
		if !strings.HasSuffix(r.URL.Path, "/events") {
			_, _ = io.WriteString(w, `{"channels":[{"id":3}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: ready\n\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(func() { s.CloseClientConnections(); s.Close() })
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &relay{Listener: l}
	t.Cleanup(func() { _ = l.Close() })
	go r.serve(s.Listener.Addr().String())

	c, err := New("https://"+l.Addr().String(), token)
	if err != nil {
		t.Fatal(err)
	}
	transport := c.http.Transport.(*http.Transport)
	t.Cleanup(transport.CloseIdleConnections)
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	// The limits of the client, made short. Its watchdog keeps its minute, so
	// only a ping can end the stream in the time of this test.
	if h := transport.HTTP2; h != nil {
		h.SendPingTimeout /= 100
		h.PingTimeout /= 100
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = c.Events(ctx, r.cut, func(Message) { t.Error("message") })
	if err == nil || ctx.Err() != nil {
		t.Fatalf("the stream did not leave the dead connection: %v", err)
	}
	if ids, err := c.Channels(ctx); err != nil || len(ids) != 1 {
		t.Errorf("the next call: got %v, %v", ids, err)
	}
	if n := r.accepted.Load(); n != 2 {
		t.Errorf("%d connections", n)
	}
}
