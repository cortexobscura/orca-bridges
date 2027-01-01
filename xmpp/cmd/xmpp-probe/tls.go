package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/lab"
)

func (h *home) at(port string) string { return net.JoinHostPort(h.Host, port) }

func logins(ctx context.Context, h *home) error {
	for _, domain := range []string{first, sql} {
		address, err := h.Account(ctx, "bot", domain)
		if err != nil {
			return err
		}
		for _, direct := range []bool{true, false} {
			port := lab.StartTLS
			if direct {
				port = lab.DirectTLS
			}
			proxy, err := lab.NewProxy(ctx, h.at(port))
			if err != nil {
				return err
			}
			defer proxy.Close()
			p, err := h.login(ctx, address, "one", func(o *chat.Options) { o.Direct, o.Host = direct, proxy.Address })
			if err != nil {
				return err
			}
			// on sql.test the passwords are in the scram form of ejabberd, which is sha-1.
			want := map[string]string{first: "SCRAM-SHA-256-PLUS", sql: "SCRAM-SHA-1-PLUS"}[domain]
			if h.prosody() {
				want = "SCRAM-SHA-1-PLUS"
			}
			if h.whole() { // it has no channel binding for tls 1.3
				want = "SCRAM-SHA-1"
			}
			if err = errors.Join(
				expect(p.Mechanism == want, "%s has the mechanism %s", domain, p.Mechanism),
				expect(p.TLS.Version == tls.VersionTLS13, "the tls version is %x", p.TLS.Version),
				expect(p.Full == address+"/one", "the address is %s", p.Full),
				p.Ping(ctx),
			); err != nil {
				return err
			}
			h.note("%s, direct tls %v: %s, %s", domain, direct, p.Mechanism, tls.VersionName(p.TLS.Version))
			open := beforeTLS(proxy.Sent())
			if direct {
				err = expect(len(open) == 0, "%q is sent with no tls", open)
			} else {
				h.note("in the open before starttls: %q", open)
				err = expect(strings.HasSuffix(open, "<starttls xmlns='urn:ietf:params:xml:ns:xmpp-tls'/>") && harmless(open), "%q is sent with no tls", open)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// beforeTLS gives what a client sent before its first tls record.
func beforeTLS(sent []byte) string {
	i := bytes.Index(sent, []byte{0x16, 0x03, 0x01})
	if i < 0 {
		i = len(sent)
	}
	return string(sent[:i])
}

// harmless says that a text has nothing of a login.
func harmless(text string) bool {
	return !strings.Contains(text, "<auth") && !strings.Contains(text, "<response") && !strings.Contains(text, "urn:ietf:params:xml:ns:xmpp-sasl") && !strings.Contains(text, "urn:xmpp:sasl")
}

// refused logs in through a proxy. The login must fail with this in its error, and with
// nothing of it in the open. logged is a part of the tls records: a client that stops at
// the certificate sends no data in them.
func (h *home) refused(ctx context.Context, what, address, port, want string, change func([]byte) []byte, options func(*chat.Options)) error {
	proxy, err := lab.NewProxy(ctx, h.at(port))
	if err != nil {
		return err
	}
	defer proxy.Close()
	proxy.Change = change
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	_, err = h.login(ctx, address, "one", func(o *chat.Options) {
		o.Host, o.Direct = proxy.Address, port == lab.DirectTLS
		if options != nil {
			options(o)
		}
	})
	if err == nil {
		return errors.New(what + ": the login works")
	}
	open := beforeTLS(proxy.Sent())
	h.note("%s, port %s: %v", what, port, err)
	return errors.Join(
		expect(strings.Contains(err.Error(), want), "%s: another error: %w", what, err),
		expect(harmless(open) && !h.Told(string(proxy.Sent())) && !h.Told(err.Error()), "%s: the login is in the open: %q", what, open),
		expect(application(proxy.Sent()) <= 1, "%s: data is sent to a server that is not checked", what),
	)
}

// application counts the tls records with data that a client sent. In tls 1.3 the alert
// that ends the handshake, or the end of it, is one.
func application(sent []byte) (n int) {
	i := bytes.Index(sent, []byte{0x16, 0x03, 0x01})
	for i >= 0 && i+5 <= len(sent) {
		if sent[i] == 0x17 {
			n++
		}
		i += 5 + int(sent[i+3])<<8 + int(sent[i+4])
	}
	return n
}

func certificates(ctx context.Context, h *home) error {
	address, err := h.Account(ctx, "bot", first)
	if err != nil {
		return err
	}
	elsewhere, err := h.Account(ctx, "bot", other)
	if err != nil {
		return err
	}
	for _, port := range []string{lab.DirectTLS, lab.StartTLS} {
		if err = errors.Join(
			h.refused(ctx, "a certificate that is not trusted", address, port, "unknown authority", nil, func(o *chat.Options) { o.Roots = x509.NewCertPool() }),
			h.refused(ctx, "a name that is not in the certificate", elsewhere, port, "not "+other, nil, nil),
		); err != nil {
			return err
		}
	}
	return nil
}

func noTLS(ctx context.Context, h *home) error {
	address, err := h.Account(ctx, "bot", first)
	if err != nil {
		return err
	}
	// somebody on the way takes the offer of tls away, and offers a login.
	hide := func(b []byte) []byte {
		i, j := bytes.Index(b, []byte("<starttls")), bytes.Index(b, []byte("</starttls>"))
		if i < 0 || j < i {
			return b
		}
		return append(append(bytes.Clone(b[:i]), "<mechanisms xmlns='urn:ietf:params:xml:ns:xmpp-sasl'><mechanism>PLAIN</mechanism><mechanism>SCRAM-SHA-1</mechanism></mechanisms>"...), b[j+11:]...)
	}
	// he also says no when the client asks for it all the same.
	deny := func(b []byte) []byte {
		return bytes.ReplaceAll(hide(b), []byte("<proceed"), []byte("<failure"))
	}
	if err = errors.Join(
		h.refused(ctx, "a server with no tls", address, lab.NoTLS, "", nil, nil),
		h.refused(ctx, "the offer is gone, and the answer is no", address, lab.StartTLS, "", deny, nil),
	); err != nil {
		return err
	}
	// with only the offer gone, the client asks for tls and gets it.
	proxy, err := lab.NewProxy(ctx, h.at(lab.StartTLS))
	if err != nil {
		return err
	}
	defer proxy.Close()
	proxy.Change = hide
	p, err := h.login(ctx, address, "one", func(o *chat.Options) { o.Host, o.Direct = proxy.Address, false })
	if err != nil {
		return err
	}
	return expect(p.TLS.HandshakeComplete && harmless(beforeTLS(proxy.Sent())), "the login is in the open")
}

// serverNeedsTLS sends a login in the open, as a careless client does.
func serverNeedsTLS(ctx context.Context, h *home) error {
	ports := []string{lab.StartTLS, lab.NoTLS}
	if h.prosody() {
		ports = ports[:1] // the port with no tls is only in the lab of ejabberd
	}
	for _, port := range ports {
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", h.at(port))
		if err != nil {
			return err
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		// this account is not there, and the password is no real one.
		if _, err = c.Write([]byte("<stream:stream xmlns='jabber:client' xmlns:stream='http://etherx.jabber.org/streams' version='1.0' to='" + first + "'>" +
			"<auth xmlns='urn:ietf:params:xml:ns:xmpp-sasl' mechanism='PLAIN'>AG5vYm9keQB4</auth>")); err != nil {
			return err
		}
		var all []byte
		b := make([]byte, 4096)
		for !bytes.Contains(all, []byte("<failure")) && !bytes.Contains(all, []byte("<stream:error")) {
			n, err := c.Read(b)
			all = append(all, b[:n]...)
			if err != nil {
				break
			}
		}
		s := string(all)
		i := strings.Index(s, "<failure")
		if i < 0 {
			i = 0
		}
		h.note("port %s: %s", port, s[i:])
		needs := strings.Contains(s, "encryption-required") || strings.Contains(s, "policy-violation")
		if err = expect(needs == (port == lab.StartTLS), "port %s: %s", port, s); err != nil {
			return err
		}
	}
	return nil
}

func wrongPassword(ctx context.Context, h *home) error {
	address, err := h.Account(ctx, "bot", first)
	if err != nil {
		return err
	}
	_, err = h.login(ctx, address, "one", func(o *chat.Options) { o.Password = "a wrong one" })
	if err == nil {
		return errors.New("a wrong password works")
	}
	h.note("%v", err)
	e := (*chat.Error)(nil)
	return expect(errors.As(err, &e) && e.Condition == "not-authorized" && !strings.Contains(err.Error(), "a wrong one"), "another error: %w", err)
}
