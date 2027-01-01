// Package chat is a small client for one account of an xmpp server: the login over tls,
// the messages, the archive of the server, and the rule for what is an order.
//
// The library mellium.im/xmpp does tls, the login and the addresses. The loop that reads
// is ours, see docs/facts.md for why.
package chat

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"mellium.im/sasl"
	"mellium.im/xmpp"
	"mellium.im/xmpp/jid"
)

const (
	client = "jabber:client"
	// writeTime is how long a write can wait for a server that does not read.
	writeTime = 30 * time.Second
)

// Options say how to log in.
type Options struct {
	Address  string // of the account, with no resource
	Password string
	Resource string
	Host     string // the name and the port of the server
	Direct   bool   // tls from the first byte, and not after starttls
	Roots    *x509.CertPool
	// On gets each message, each presence, and what is no stanza, in the order of the
	// server. It must not wait.
	On func(*Node)
	// Bind takes the place of the normal start of a session, for a test.
	Bind *xmpp.StreamFeature
}

// A Session is one connection that is logged in.
type Session struct {
	Self      string // the address with no resource
	Full      string
	Domain    string
	Mechanism string // of the login
	TLS       tls.ConnectionState

	on      func(*Node)
	conn    net.Conn
	write   sync.Mutex
	lock    sync.Mutex
	waiting map[string]*question
	done    chan struct{}
	err     error
}

type question struct {
	to     string
	answer chan *Node
	found  []Item // of the archive
}

// An Error is a refusal by the server.
type Error struct{ Type, Condition string }

func (e *Error) Error() string { return "the server says " + e.Condition + " (" + e.Type + ")" }

// Login connects and logs in. It sends nothing of the password before the certificate of
// the server is checked, and never the password itself: a server that knows only PLAIN is
// refused. No error has the password in it.
func Login(ctx context.Context, o Options) (*Session, error) {
	address, err := jid.Parse(o.Address)
	if err != nil {
		return nil, fmt.Errorf("the address: %w", err)
	}
	if address.Resourcepart() != "" || address.Localpart() == "" || address.String() != o.Address {
		return nil, errors.New("the address is not in its normal form, such as bot@example.org")
	}
	full, err := address.WithResource(o.Resource)
	if err != nil {
		return nil, fmt.Errorf("the resource: %w", err)
	}
	s := &Session{Self: o.Address, Domain: address.Domainpart(), on: o.On, waiting: map[string]*question{}, done: make(chan struct{})}
	if s.on == nil {
		s.on = func(*Node) {}
	}
	conf := &tls.Config{ServerName: s.Domain, RootCAs: o.Roots, MinVersion: tls.VersionTLS12}
	features := []xmpp.StreamFeature{xmpp.StartTLS(conf), xmpp.SASL("", o.Password, s.mechanisms()...)}
	if o.Bind != nil {
		features = append(features, *o.Bind)
	} else {
		features = append(features, xmpp.BindResource())
	}
	var dial net.Dialer
	if s.conn, err = dial.DialContext(ctx, "tcp", o.Host); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = s.conn.Close() })
	defer stop()
	in, err := s.negotiate(ctx, conf, address.Domain(), full, o.Direct, features)
	if err != nil {
		_ = s.conn.Close()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if e := refusal(err); e != nil {
			err = e
		}
		return nil, fmt.Errorf("the login: %w", err)
	}
	s.Full, s.TLS = in.LocalAddr().String(), in.ConnectionState()
	s.conn = in.Conn()
	go s.listen(in.TokenReader())
	return s, nil
}

func (s *Session) negotiate(ctx context.Context, conf *tls.Config, domain, full jid.JID, direct bool, features []xmpp.StreamFeature) (*xmpp.Session, error) {
	conn := s.conn
	if direct {
		c := conf.Clone()
		c.NextProtos = []string{"xmpp-client"}
		t := tls.Client(conn, c)
		if err := t.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		conn = t
	}
	in, err := xmpp.NewSession(ctx, domain, full, conn, 0, xmpp.NewNegotiator(func(*xmpp.Session, *xmpp.StreamConfig) xmpp.StreamConfig {
		return xmpp.StreamConfig{Features: features}
	}))
	if err != nil {
		return nil, err
	}
	// mellium says that a session is ready when the server offers nothing more to do, also
	// with no login.
	const all = xmpp.Secure | xmpp.Authn | xmpp.Ready
	if in.State()&all != all || !in.ConnectionState().HandshakeComplete || in.LocalAddr().Bare().String() != s.Self {
		return nil, errors.New("the server did not finish it")
	}
	return in, nil
}

// refusal gives the reason when the server takes no login, such as not-authorized. A bridge
// must stop then, and not try again: the server can shut out the address after some tries.
// The type of this error is not public in mellium, but it can be written as xml.
func refusal(err error) error {
	var f interface{ TokenReader() xml.TokenReader }
	if !errors.As(err, &f) {
		return nil
	}
	r := f.TokenReader()
	for first := true; ; {
		t, err := r.Token()
		start, ok := t.(xml.StartElement)
		switch {
		case ok && first && start.Name.Local != "failure":
			return nil
		case ok && first:
			first = false
		case ok && start.Name.Local != "text":
			return &Error{Type: "login", Condition: start.Name.Local}
		case err != nil || t == nil:
			return nil
		}
	}
}

// mechanisms are the ways to log in, the best first. With each of them the server proves
// that it knows the password, and the password is never sent.
func (s *Session) mechanisms() []sasl.Mechanism {
	all := []sasl.Mechanism{sasl.ScramSha256Plus, sasl.ScramSha1Plus, sasl.ScramSha256, sasl.ScramSha1}
	for i, m := range all {
		all[i].Start = func(n *sasl.Negotiator) (bool, []byte, any, error) {
			s.Mechanism = m.Name
			return m.Start(n)
		}
	}
	return all
}

// listen reads until the connection ends.
func (s *Session) listen(r xml.TokenReader) {
	err := func() error {
		for {
			t, err := r.Token()
			if err != nil {
				return err
			}
			start, ok := t.(xml.StartElement)
			if !ok {
				continue
			}
			n, err := read(r, start)
			if err != nil {
				return err
			}
			if err = s.take(n); err != nil {
				return err
			}
		}
	}()
	s.end(fmt.Errorf("the connection ended: %w", err))
}

func (s *Session) end(err error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.err == nil {
		s.err = err
		close(s.done)
		_ = s.conn.Close()
	}
}

func (s *Session) take(n *Node) error {
	switch {
	case n.Name.Space == client && n.Name.Local == "iq":
		return s.iq(n)
	case s.archived(n):
		return nil
	}
	s.on(n)
	return nil
}

// own says if a stanza comes from the own account. A server can leave the address out.
func (s *Session) own(from string) bool { return from == "" || from == s.Self }

// iq gives an answer to who waits for it, and answers a question. An answer counts only
// when it comes from the one who was asked.
func (s *Session) iq(n *Node) error {
	id, from := n.Attr["id"], n.Attr["from"]
	if t := n.Attr["type"]; t == "result" || t == "error" {
		s.lock.Lock()
		defer s.lock.Unlock()
		q := s.waiting[id]
		if q != nil && (from == q.to || q.to == "" && (s.own(from) || from == s.Full)) {
			delete(s.waiting, id)
			q.answer <- n // it has room for one
		}
		return nil
	}
	// the server gives the same error for a resource that is not there, so a stranger does
	// not learn from it that the bot is online.
	kind, inner := "error", `<error type='cancel'><service-unavailable xmlns='urn:ietf:params:xml:ns:xmpp-stanzas'/></error>`
	if n.Child("urn:xmpp:ping", "ping") != nil && (s.own(from) || from == s.Domain) {
		kind, inner = "result", ""
	}
	to := ""
	if from != "" {
		to = " to='" + Escape(from) + "'"
	}
	return s.Raw(fmt.Sprintf("<iq type='%s' id='%s'%s>%s</iq>", kind, Escape(id), to, inner))
}

// Raw writes xml to the server as it is. When it fails nobody knows what arrived, and the
// connection ends.
func (s *Session) Raw(text string) error {
	s.write.Lock()
	defer s.write.Unlock()
	err := s.conn.SetWriteDeadline(time.Now().Add(writeTime))
	if err == nil {
		_, err = s.conn.Write([]byte(text))
	}
	if err != nil {
		s.end(fmt.Errorf("the write failed: %w", err))
	}
	return err
}

// Done is closed when the connection ended, and Err says why.
func (s *Session) Done() <-chan struct{} { return s.done }

func (s *Session) Err() error {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.err
}

// Close ends the session in the normal way, so that the server knows that it is over.
func (s *Session) Close() {
	_ = s.Raw("</stream:stream>")
	select {
	case <-s.done:
	case <-time.After(2 * time.Second):
		s.end(errors.New("closed"))
	}
}

// Cut ends the connection with no word to the server.
func (s *Session) Cut() { s.end(errors.New("cut")) }

// ID gives a new id for a stanza that nobody can guess.
func ID() string { return strings.ToLower(rand.Text()) }

// Ask sends a question to the server and gives the answer. kind is get or set, and an
// empty to is the own account.
func (s *Session) Ask(ctx context.Context, to, kind, inner string) (*Node, error) {
	n, _, err := s.ask(ctx, ID(), to, kind, inner)
	return n, err
}

func (s *Session) ask(ctx context.Context, id, to, kind, inner string) (*Node, []Item, error) {
	q := &question{to: to, answer: make(chan *Node, 1)}
	s.lock.Lock()
	s.waiting[id] = q
	s.lock.Unlock()
	defer func() {
		s.lock.Lock()
		defer s.lock.Unlock()
		delete(s.waiting, id)
	}()
	at := ""
	if to != "" {
		at = " to='" + Escape(to) + "'"
	}
	if err := s.Raw(fmt.Sprintf("<iq type='%s' id='%s'%s>%s</iq>", kind, id, at, inner)); err != nil {
		return nil, nil, err
	}
	select {
	case n := <-q.answer:
		if n.Attr["type"] == "error" {
			return n, nil, failure(n)
		}
		return n, q.found, nil
	case <-s.done:
		return nil, nil, s.Err()
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

// failure reads the error in a stanza.
func failure(n *Node) *Error {
	e := n.Child(client, "error")
	if e == nil {
		return &Error{Condition: "nothing"}
	}
	out := &Error{Type: e.Attr["type"], Condition: "nothing"}
	for _, c := range e.Nodes {
		if c.Name.Space == "urn:ietf:params:xml:ns:xmpp-stanzas" && c.Name.Local != "text" {
			out.Condition = c.Name.Local
		}
	}
	return out
}

// Ping fails when the server does not answer. A server works on the stanzas of a
// connection one after the other, so after a ping it has all that was sent before.
func (s *Session) Ping(ctx context.Context) error {
	_, err := s.Ask(ctx, s.Domain, "get", "<ping xmlns='urn:xmpp:ping'/>")
	if e := (*Error)(nil); errors.As(err, &e) {
		return nil
	}
	return err
}

// Online tells the server that the bot is there. Without it, messages do not come.
func (s *Session) Online(priority int) error {
	return s.Raw(fmt.Sprintf("<presence><priority>%d</priority></presence>", priority))
}

// Send writes a message, and waits until the server has it. After an error nobody knows if
// it arrived: log in again with the same resource, and ask Sent with the same id.
func (s *Session) Send(ctx context.Context, to, id, text string) error {
	if err := s.Raw(fmt.Sprintf("<message type='chat' to='%s' id='%s'><body>%s</body><origin-id xmlns='urn:xmpp:sid:0' id='%s'/></message>",
		Escape(to), Escape(id), Escape(text), Escape(id))); err != nil {
		return err
	}
	return s.Ping(ctx)
}

// Library logs in with the library alone. Only the probe uses it, to show what its own loop
// does.
func Library(ctx context.Context, o Options) (*xmpp.Session, error) {
	address, err := jid.Parse(o.Address + "/" + o.Resource)
	if err != nil {
		return nil, err
	}
	conf := &tls.Config{ServerName: address.Domainpart(), RootCAs: o.Roots, MinVersion: tls.VersionTLS12}
	conn, err := (&tls.Dialer{Config: conf}).DialContext(ctx, "tcp", o.Host)
	if err != nil {
		return nil, err
	}
	return xmpp.NewClientSession(ctx, address, conn, xmpp.SASL("", o.Password, sasl.ScramSha256), xmpp.BindResource())
}
