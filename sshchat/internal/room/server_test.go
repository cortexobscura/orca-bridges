package room

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// server is a small ssh-chat-v2: the names, the old lines at each join, the limit of
// the lines and the bot mode. The live test compares the bridge with the real one.
type server struct {
	t        *testing.T
	listener net.Listener
	host     Key

	mu      sync.Mutex
	members map[string]*member
	history []string
	// got has each line that a client wrote, also those that were refused.
	got    []string
	joins  int
	closed bool
	// at can change what happens with a line: "" is nothing, "drop" ends the
	// connection before the server handles it, and "reject" and "swallow" refuse it
	// with and without a word.
	at func(text string) string
	// stall holds back all that the server writes.
	stall sync.RWMutex
}

type member struct {
	key  Fingerprint
	name string
	out  chan string
	end  func()
}

func newKey(t *testing.T) Key {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return Key{signer}
}

func newServer(t *testing.T) *server {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{t: t, listener: l, host: newKey(t), members: map[string]*member{}, at: func(string) string { return "" }}
	t.Cleanup(s.stop)
	go s.accept(l)
	return s
}

func (s *server) accept(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go s.serve(c)
	}
}

func (s *server) stop() {
	_ = s.listener.Close()
	s.kick()
}

// restart forgets the room, and listens at the same address again.
func (s *server) restart() {
	s.stop()
	s.mu.Lock()
	s.history = nil
	s.mu.Unlock()
	l, err := net.Listen("tcp", s.listener.Addr().String())
	if err != nil {
		s.t.Error(err)
		return
	}
	s.listener = l
	go s.accept(l)
}

// kick ends all connections.
func (s *server) kick() {
	s.mu.Lock()
	var ends []func()
	for _, m := range s.members {
		if m.end != nil {
			ends = append(ends, m.end)
		}
	}
	s.mu.Unlock()
	for _, end := range ends {
		end()
	}
}

func (s *server) serve(c net.Conn) {
	var key Fingerprint
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		key = fingerprintOf(k)
		return nil, nil
	}}
	config.AddHostKey(s.host.signer)
	sc, chans, reqs, err := ssh.NewServerConn(c, config)
	if err != nil {
		_ = c.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	ch, chReqs, err := (<-chans).Accept()
	if err != nil {
		return
	}
	bot := false
	for r := range chReqs {
		bot = bot || r.Type == "env" && strings.Contains(string(r.Payload), "TERM") && strings.Contains(string(r.Payload), "bot")
		_ = r.Reply(true, nil)
		if r.Type == "shell" {
			break
		}
	}
	go ssh.DiscardRequests(chReqs)
	if !bot {
		_, _ = ch.Write([]byte("[prompt] "))
	}
	m := &member{key: key, name: sc.User(), out: make(chan string, 100), end: func() { _ = sc.Close() }}
	go func() {
		for l := range m.out {
			s.stall.RLock()
			_, _ = ch.Write([]byte(l))
			s.stall.RUnlock()
		}
	}()
	s.join(m)
	for in := bufio.NewScanner(ch); in.Scan(); {
		if !s.handle(m, in.Text()) {
			break
		}
	}
	_ = sc.Close()
	s.mu.Lock()
	delete(s.members, strings.ToLower(m.name))
	s.mu.Unlock()
}

func at(age time.Duration) string {
	return time.Now().Add(-age).UTC().Format("2006-01-02T15:04:05Z")
}

func (s *server) join(m *member) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.members[strings.ToLower(m.name)] != nil {
		m.name = fmt.Sprintf("Guest%d", s.joins)
	}
	s.joins++
	for _, l := range s.history {
		m.out <- l
	}
	s.members[strings.ToLower(m.name)] = m
	s.sayTo(nil, "ann - - "+m.name+" joined.")
}

// sayTo gives a new line to all but one.
func (s *server) sayTo(not *member, l string) {
	l = at(0) + " " + l + "\n"
	s.history = append(s.history, l)
	for _, m := range s.members {
		if m != not && m.out != nil {
			m.out <- l
		}
	}
}

func (s *server) handle(m *member, text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, text)
	sys := func(body string) { m.out <- at(0) + " sys - - " + body + "\n" }
	switch s.at(text) {
	case "drop":
		return false
	case "reject":
		sys("Message rejected: Rate limiting is in effect.")
		return true
	case "swallow":
		return true
	}
	command, rest, _ := strings.Cut(text, " ")
	switch {
	case command == "/nick" && strings.EqualFold(rest, m.name):
		sys("Err: new name is the same as the original")
	case command == "/nick" && s.members[strings.ToLower(rest)] != nil:
		sys("Err: key already exists")
	case command == "/nick":
		s.rename(m, rest)
	case command == "/msg":
		name, body, _ := strings.Cut(rest, " ")
		to := s.members[strings.ToLower(name)]
		if to == nil {
			sys("Err: user not found")
			break
		}
		if to.out != nil {
			to.out <- at(0) + " pm " + string(m.key) + "= " + m.name + " " + body + "\n"
		}
		sys("[Sent PM to " + to.name + "]")
	case strings.HasPrefix(command, "/"):
		s.t.Errorf("the bridge ran the command %q", text)
	default:
		s.sayTo(m, "msg "+string(m.key)+"= "+m.name+" "+text)
	}
	return true
}

func (s *server) rename(m *member, name string) {
	old := m.name
	delete(s.members, strings.ToLower(old))
	m.name = name
	s.members[strings.ToLower(name)] = m
	s.sayTo(nil, "ann - - "+old+" is now known as "+name+".")
}

// say is a line of somebody in the room.
func (s *server) say(key Fingerprint, name, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sayTo(nil, "msg "+string(key)+"= "+name+" "+text)
}

// raw gives a line to all, as it is.
func (s *server) raw(l string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.members {
		if m.out != nil {
			m.out <- l + "\n"
		}
	}
}

// posted returns what the bridge wrote and that is no command.
func (s *server) posted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.got), func(l string) bool { return strings.HasPrefix(l, "/") })
}

// words counts the private messages that the bridge wrote to itself.
func (s *server) words() (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.got {
		if strings.HasPrefix(l, "/msg ") {
			n++
		}
	}
	return n
}

func (s *server) on(at func(string) string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.at = at
}
