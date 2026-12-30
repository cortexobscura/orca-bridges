package chat

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergochat/irc-go/ircmsg"

	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
)

const (
	bot, owner = "kali", "alice"
	password   = "fake-password-1"
	wait       = 5 * time.Second
	started    = "This server was created Mon, 01 Jan 2024 00:00:00 UTC"
)

// fake is an IRC server with the faults that ergo does not make. It has what a bridge
// needs, and each test changes one thing.
type fake struct {
	t      *testing.T
	listen net.Listener
	roots  *x509.CertPool

	mu    sync.Mutex
	conns []*peer
	got   []string // the lines of all connections, with no labels
	// lacks has capabilities that the server refuses, and login is its answer to a
	// password that it does not take.
	lacks []string
	login string
	// on answers a line in place of the server when it returns true.
	on func(p *peer, m ircmsg.Message) bool
}

// peer is the side of the server of one connection.
type peer struct {
	*fake
	n     int
	conn  net.Conn
	write sync.Mutex
	batch map[string]*ircmsg.Message // the first lines of open batches
}

func newFake(t *testing.T) *fake {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	form := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, form, form, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	f := &fake{t: t, roots: x509.NewCertPool()}
	f.roots.AddCert(cert)
	f.listen, err = tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = f.listen.Close()
		f.drop()
	})
	go func() {
		for {
			c, err := f.listen.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			p := &peer{fake: f, conn: c, n: len(f.conns) + 1, batch: map[string]*ircmsg.Message{}}
			f.conns = append(f.conns, p)
			f.mu.Unlock()
			go p.serve()
		}
	}()
	return f
}

// drop ends all connections.
func (f *fake) drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.conns {
		_ = p.conn.Close()
	}
}

func (f *fake) logins() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.conns) }

func (f *fake) last() *peer { f.mu.Lock(); defer f.mu.Unlock(); return f.conns[len(f.conns)-1] }

func (f *fake) sent(prefix string) (all []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.got {
		if strings.HasPrefix(l, prefix) {
			all = append(all, l)
		}
	}
	return all
}

func (p *peer) say(lines ...string) {
	p.write.Lock()
	defer p.write.Unlock()
	for _, l := range lines {
		_, _ = p.conn.Write([]byte(l + "\r\n"))
	}
}

// answer gives lines the label of a command. With more than one it needs a batch.
func (p *peer) answer(m ircmsg.Message, lines ...string) {
	_, label := m.GetTag("label")
	switch {
	case label == "":
		p.say(lines...)
	case len(lines) == 0:
		p.say("@label=" + label + " :irc.test ACK")
	case len(lines) == 1:
		p.say(tag(lines[0], "label="+label))
	default:
		all := []string{"@label=" + label + " :irc.test BATCH +r" + label + " labeled-response"}
		for _, l := range lines {
			all = append(all, tag(l, "batch=r"+label))
		}
		p.say(append(all, ":irc.test BATCH -r"+label)...)
	}
}

func tag(line, more string) string {
	if rest, ok := strings.CutPrefix(line, "@"); ok {
		return "@" + more + ";" + rest
	}
	return "@" + more + " " + line
}

func stamp(t time.Time) string { return t.UTC().Format(mail.TimeForm) }

var capabilities = strings.Join(mail.Needed, " ") + " "

func (p *peer) serve() {
	r := bufio.NewReader(p.conn)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		m, err := ircmsg.ParseLine(line)
		if err != nil {
			p.t.Errorf("the bridge sent a bad line: %q", line)
			return
		}
		clear, _ := ircmsg.ParseLine(line) // the tags of a copy are the same map
		clear.DeleteTag("label")
		text, _ := clear.Line()
		if _, inside := m.GetTag("batch"); inside == "" {
			text = strings.TrimSpace(m.Command + " " + strings.Join(m.Params, " "))
		}
		p.mu.Lock()
		p.got = append(p.got, strings.TrimSpace(text))
		on := p.on
		p.mu.Unlock()
		if on == nil || !on(p, m) {
			p.handle(m)
		}
	}
}

func (p *peer) handle(m ircmsg.Message) {
	first := ""
	if len(m.Params) > 0 {
		first = m.Params[0]
	}
	switch m.Command {
	case "CAP":
		p.capability(m)
	case "AUTHENTICATE":
		if first == "PLAIN" {
			p.say("AUTHENTICATE +")
			return
		}
		text, _ := base64.StdEncoding.DecodeString(first)
		p.mu.Lock()
		no := p.login
		p.mu.Unlock()
		if no != "" {
			p.say(no)
		} else if string(text) == bot+"\x00"+bot+"\x00"+password || string(text) == "\x00"+bot+"\x00"+password {
			p.say(":irc.test 900 "+bot+" * "+bot+" :in", ":irc.test 903 "+bot+" :good")
		} else {
			p.say(":irc.test 904 " + bot + " :no")
		}
	case "QUIT":
		_ = p.conn.Close()
	case "PING":
		p.answer(m, ":irc.test PONG irc.test :"+first)
	case "USERHOST":
		p.say(":irc.test 302 " + bot + " :" + bot + "=+bridge@127.0.0.1")
	case "PERSISTENCE":
		p.answer(m, ":irc.test PERSISTENCE STATUS ON ON")
	case "MODE":
		p.answer(m, ":irc.test 221 "+bot+" +RZi")
	case "NS":
		p.answer(m, ":NickServ!n@irc.test NOTICE "+bot+" :Your setting is: default", ":NickServ!n@irc.test NOTICE "+bot+" :In effect it is: persistent")
	case "MONITOR":
		p.answer(m, ":irc.test 731 "+bot+" :"+owner)
	case "CHATHISTORY":
		p.history(m)
	case "JOIN":
		p.answer(m, joined(first, time.Now()), ":irc.test 353 "+bot+" = "+first+" :"+bot+" alice", ":irc.test 366 "+bot+" "+first+" :end")
	case "PART":
		p.answer(m, ":"+bot+"!b@h PART "+first)
	case "PRIVMSG", "BATCH":
		p.echo(m)
	}
}

// echo takes a message, and answers with the message itself.
func (p *peer) echo(m ircmsg.Message) {
	if m.Command == "PRIVMSG" {
		if in, _ := m.GetTag("batch"); in {
			return
		}
		_, ref := m.GetTag(mail.RefTag)
		p.answer(m, own("id1", ref, m.Params[0], m.Params[1]))
		return
	}
	if strings.HasPrefix(m.Params[0], "+") {
		p.batch[m.Params[0][1:]] = &m
		return
	}
	open := p.batch[m.Params[0][1:]]
	_, ref := open.GetTag(mail.RefTag)
	_, label := open.GetTag("label")
	p.say("@label="+label+";msgid=id1;account="+bot+";"+mail.RefTag+"="+ref+";time="+stamp(time.Now())+" :"+bot+"!b@h BATCH +e "+mail.Multiline+" "+open.Params[2],
		"@batch=e :"+bot+"!b@h PRIVMSG "+open.Params[2]+" :x", ":irc.test BATCH -e")
}

func (p *peer) capability(m ircmsg.Message) {
	p.mu.Lock()
	lacks := p.lacks
	p.mu.Unlock()
	switch m.Params[0] {
	case "LS":
		text := strings.Replace(capabilities, mail.Multiline+" ", mail.Multiline+"=max-bytes=4096,max-lines=100 ", 1)
		p.say(":irc.test CAP * LS :" + strings.TrimSpace(text))
	case "REQ":
		word := "ACK"
		if slices.Contains(lacks, m.Params[1]) {
			word = "NAK"
		}
		p.say(":irc.test CAP * " + word + " :" + m.Params[1])
	case "END":
		p.say(":irc.test 001 "+bot+" :hi", ":irc.test 002 "+bot+" :hi", "@time="+stamp(time.Now())+" :irc.test 003 "+bot+" :"+started,
			":irc.test 004 "+bot+" irc.test ergo a b", ":irc.test 005 "+bot+" CHATHISTORY=1000 MONITOR=100 :are supported", ":irc.test 376 "+bot+" :end")
	}
}

// from is a message of somebody to the bot.
func from(nick, account, id string, at time.Time, text string) string {
	return "@account=" + account + ";msgid=" + id + ";time=" + stamp(at) + " :" + nick + "!u@h PRIVMSG " + bot + " :" + text
}

// joined is the line that says that the bot is in a channel.
func joined(channel string, at time.Time) string {
	return "@time=" + stamp(at) + " :" + bot + "!b@h JOIN " + channel
}

// in is a message of somebody in a channel.
func in(channel, nick, account, id string, at time.Time, text string) string {
	return strings.Replace(from(nick, account, id, at, text), "PRIVMSG "+bot, "PRIVMSG "+channel, 1)
}

// own is a message of the bot.
func own(id, ref, to, text string) string {
	return "@msgid=" + id + ";account=" + bot + ";" + mail.RefTag + "=" + ref + ";time=" + stamp(time.Now()) + " :" + bot + "!b@h PRIVMSG " + to + " :" + text
}

// history answers CHATHISTORY with these messages.
func (p *peer) history(m ircmsg.Message, lines ...string) {
	_, label := m.GetTag("label")
	all := []string{"@label=" + label + " :irc.test BATCH +h chathistory " + owner}
	for _, l := range lines {
		all = append(all, tag(l, "batch=h"))
	}
	p.say(append(all, ":irc.test BATCH -h")...)
}

type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.Write(p) }
func (l *logs) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }

// user is a client that runs, with short times.
type user struct {
	*Client
	t      *testing.T
	log    *logs
	stop   context.CancelFunc
	ended  chan error
	events []Event
}

func (f *fake) client(t *testing.T, change ...func(*Client)) *user {
	t.Helper()
	l := &logs{}
	u := &user{t: t, log: l, ended: make(chan error, 1), Client: New(Config{Server: f.listen.Addr().String(), Roots: f.roots, Account: bot, Password: password, Owners: []string{owner, "bob"}},
		slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug})))}
	u.retryMin, u.retryMax, u.tick = time.Millisecond, 20*time.Millisecond, 5*time.Millisecond
	for _, c := range change {
		c(u.Client)
	}
	ctx, cancel := context.WithCancel(context.Background())
	u.stop = cancel
	done := make(chan struct{})
	go func() { u.ended <- u.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		<-done
		if strings.Contains(l.String(), password) {
			t.Error("the log has the password")
		}
	})
	return u
}

// next waits for an event that ok wants, and forgets those before it.
func (u *user) next(what string, ok func(Event) bool) Event {
	u.t.Helper()
	late := time.After(wait)
	for {
		u.events = append(u.events, u.Take()...)
		for len(u.events) > 0 {
			e := u.events[0]
			u.events = u.events[1:]
			if ok(e) {
				return e
			}
		}
		select {
		case <-u.News():
		case <-late:
			u.t.Fatalf("this did not come: %s\n%s", what, u.log)
		}
	}
}

func (u *user) online() Info {
	u.t.Helper()
	return *u.next("a connection", func(e Event) bool { return e.Online != nil }).Online
}

func (u *user) mail(text string) mail.Mail {
	u.t.Helper()
	e := u.next("the message "+text, func(e Event) bool { return e.Mail != nil })
	if e.Mail.Text != text {
		u.t.Fatalf("the message is %v, and not %q", e.Mail, text)
	}
	return *e.Mail
}

func (u *user) end() error {
	u.t.Helper()
	select {
	case err := <-u.ended:
		return err
	case <-time.After(wait):
		u.t.Fatalf("the client does not end:\n%s", u.log)
		return nil
	}
}

func (u *user) send(texts ...string) error {
	return u.Send(context.Background(), owner, "ref1", pieces(texts...))
}

func is(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) || want == nil && err != nil {
		t.Errorf("the error is %v, and not %v", err, want)
	}
}
