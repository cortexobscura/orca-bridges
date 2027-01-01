package chat

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	password = "the-password"
	features = "<stream:stream xmlns='jabber:client' xmlns:stream='http://etherx.jabber.org/streams' version='1.0' id='1' from='example.com'><stream:features>"
	sasl_    = "<mechanisms xmlns='urn:ietf:params:xml:ns:xmpp-sasl'>"
)

// TestLoginRefuses has servers that a login must not go on with. Each one is a list of what
// it says, and it waits for a word of the client before each of them.
func TestLoginRefuses(t *testing.T) {
	web := httptest.NewUnstartedServer(nil)
	web.StartTLS()
	defer web.Close()
	good := x509.NewCertPool()
	good.AddCert(web.Certificate())
	for _, one := range []struct {
		name     string
		direct   bool
		address  string
		roots    *x509.CertPool
		says     []string
		want     string
		mayLogin bool
	}{
		{"no tls, and a login", false, "bot@example.com", good, []string{features + sasl_ + "<mechanism>PLAIN</mechanism><mechanism>SCRAM-SHA-256</mechanism></mechanisms></stream:features>", "<failure xmlns='urn:ietf:params:xml:ns:xmpp-tls'/>"}, "TLS", false},
		{"no tls, and nothing to do", false, "bot@example.com", good, []string{features + "</stream:features>", "<failure xmlns='urn:ietf:params:xml:ns:xmpp-tls'/>"}, "TLS", false},
		{"another certificate", true, "bot@example.com", x509.NewCertPool(), nil, "unknown authority", false},
		{"another name", true, "bot@example.net", good, nil, "not example.net", false},
		{"only plain", true, "bot@example.com", good, []string{features + sasl_ + "<mechanism>PLAIN</mechanism></mechanisms></stream:features>"}, "no matching", false},
		{"nothing to do", true, "bot@example.com", good, []string{features + "</stream:features>"}, "did not finish", false},
		{"success with no proof", true, "bot@example.com", good, []string{features + sasl_ + "<mechanism>SCRAM-SHA-256</mechanism></mechanisms></stream:features>", "<success xmlns='urn:ietf:params:xml:ns:xmpp-sasl'/>"}, "", true},
		{"a wrong password", true, "bot@example.com", good, []string{features + sasl_ + "<mechanism>SCRAM-SHA-256</mechanism></mechanisms></stream:features>", "<failure xmlns='urn:ietf:params:xml:ns:xmpp-sasl'><text>the-password</text><not-authorized/></failure>"}, "not-authorized", true},
	} {
		t.Run(one.name, func(t *testing.T) {
			l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = l.Close() }()
			var (
				lock sync.Mutex
				got  bytes.Buffer
			)
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				c, err := l.Accept()
				if err != nil {
					return
				}
				defer func() { _ = c.Close() }()
				if one.direct {
					c = tls.Server(c, &tls.Config{Certificates: web.TLS.Certificates, MinVersion: tls.VersionTLS12})
				}
				b := make([]byte, 4096)
				for i := 0; ; i++ {
					n, err := c.Read(b)
					lock.Lock()
					got.Write(b[:n])
					lock.Unlock()
					if err != nil {
						return
					}
					if i < len(one.says) {
						_, _ = c.Write([]byte(one.says[i]))
					}
				}
			}()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			s, err := Login(ctx, Options{Address: one.address, Password: password, Resource: "one", Host: l.Addr().String(), Direct: one.direct, Roots: one.roots})
			if err == nil || !strings.Contains(err.Error(), one.want) || ctx.Err() != nil || strings.Contains(err.Error(), password) {
				t.Error(err)
			}
			if s != nil {
				s.Cut()
			}
			<-ended
			if sent := got.String(); strings.Contains(sent, password) || !one.mayLogin && strings.Contains(sent, "xmpp-sasl") {
				t.Errorf("the client sends %q", sent)
			}
		})
	}
}

func TestLoginAddress(t *testing.T) {
	for _, address := range []string{"", "chat.test", "Bot@chat.test", "bot@chat.test/one", "bot@CHAT.test", "@chat.test"} {
		if _, err := Login(t.Context(), Options{Address: address, Resource: "one", Host: "127.0.0.1:1"}); err == nil || strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("%q: %v", address, err)
		}
	}
}
