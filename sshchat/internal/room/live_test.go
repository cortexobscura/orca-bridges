//go:build live

package room_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// The test binary is also the orca program of the bridge.
func TestMain(m *testing.M) {
	if dir := os.Getenv("SSHCHAT_LIVE_ORCA"); dir != "" {
		if err := orcaProgram(dir, os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const (
	botID  = "00000000-0000-4000-8000-000000000001"
	chatID = "00000000-0000-4000-8000-000000000002"
	boxID  = "term_00000000-0000-4000-8000-000000000003"
)

// orcaProgram keeps each question as a file, and answers it at once.
func orcaProgram(dir string, args []string) error {
	type obj map[string]any
	var result obj
	switch strings.Join(args[:2], " ") {
	case "terminal create":
		result = obj{"terminal": obj{"handle": boxID}}
	case "terminal show":
		result = obj{"terminal": obj{"connected": true}}
	case "bot chats":
		result = obj{"chats": []obj{{"id": chatID}}}
	case "agent read":
		result = obj{"entries": []obj{}, "state": "working"}
	case "orchestration send":
		body, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		_, data, _ := strings.Cut(string(body), "\n{")
		var q struct{ Text string }
		if err = json.Unmarshal([]byte("{"+data), &q); err != nil {
			return err
		}
		n := len(questions(dir))
		if err = os.WriteFile(filepath.Join(dir, fmt.Sprintf("q%03d", n)), []byte(q.Text), 0o600); err != nil {
			return err
		}
		result = obj{"message": obj{"id": fmt.Sprintf("msg_%03d", n), "to_handle": "orca_session_id:" + chatID}}
	case "orchestration check":
		mail := []obj{}
		for end := time.Now().Add(5 * time.Second); len(mail) == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			for n, text := range questions(dir) {
				read := filepath.Join(dir, fmt.Sprintf("read%03d", n))
				if _, err := os.Stat(read); err == nil && !slices.Contains(args, "--all") {
					continue
				}
				_ = os.WriteFile(read, nil, 0o600)
				id := fmt.Sprintf("msg_%03d", n)
				mail = append(mail, obj{"id": "msg_a" + id, "from_handle": "orca_session_id:" + chatID, "thread_id": id, "body": answerTo(text),
					"payload": `{"requestId":"` + id + `","botAnswer":{}}`})
			}
			if slices.Contains(args, "--all") {
				break
			}
		}
		result = obj{"messages": mail}
	default:
		return errors.New("no such call")
	}
	return json.NewEncoder(os.Stdout).Encode(obj{"ok": true, "result": result})
}

func questions(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "q*"))
	slices.Sort(files)
	var all []string
	for _, f := range files {
		b, _ := os.ReadFile(f)
		all = append(all, string(b))
	}
	return all
}

const slashes = "/quit\n/nick evil\x01\n\x1b[31m\uFFFD/exit"

func answerTo(text string) string {
	switch {
	case strings.Contains(text, "slashes"):
		return slashes
	case strings.Contains(text, "long"):
		return "long: " + strings.Repeat("é word ", 600)
	}
	return "answer to " + strings.TrimPrefix(text, "kali, ")
}

// proxy is the network between the bridge and the server.
type proxy struct {
	listener net.Listener
	server   string
	mu       sync.Mutex
	shut     bool
	pairs    [][2]net.Conn
	still    sync.RWMutex // Locked, it holds all back, and nothing is lost.
}

func newProxy(t *testing.T, server string) *proxy {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{listener: l, server: server}
	t.Cleanup(func() { _ = l.Close(); p.cut(true) })
	go func() {
		for {
			a, err := l.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			b, err := net.Dial("tcp", p.server)
			if p.shut || err != nil {
				_ = a.Close()
				if err == nil {
					_ = b.Close()
				}
				p.mu.Unlock()
				continue
			}
			p.pairs = append(p.pairs, [2]net.Conn{a, b})
			p.mu.Unlock()
			go func() { p.copy(a, b); _ = a.Close() }()
			go func() {
				p.copy(b, a)
				p.mu.Lock()
				defer p.mu.Unlock()
				if slices.Contains(p.pairs, [2]net.Conn{a, b}) {
					_ = b.Close() // The bridge ended it, and not cut.
				}
			}()
		}
	}()
	return p
}

func (p *proxy) copy(to, from net.Conn) {
	b := make([]byte, 32<<10)
	for {
		n, err := from.Read(b)
		p.still.RLock()
		_, bad := to.Write(b[:n])
		p.still.RUnlock()
		if err != nil || bad != nil {
			return
		}
	}
}

// cut ends the connections of the bridge. Without all, the server does not hear of
// it, and keeps the old session. It returns what ends that one too.
func (p *proxy) cut(all bool) (later func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pairs := p.pairs
	p.pairs = nil
	end := func() {
		for _, c := range pairs {
			_ = c[1].Close()
		}
	}
	for _, c := range pairs {
		_ = c[0].Close()
	}
	if all {
		end()
	}
	return end
}

func (p *proxy) close(shut bool) { p.mu.Lock(); p.shut = shut; p.mu.Unlock() }

type output struct {
	mu   sync.Mutex
	text strings.Builder
}

func (o *output) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(b)
}
func (o *output) String() string { o.mu.Lock(); defer o.mu.Unlock(); return o.text.String() }

func wait(t *testing.T, limit time.Duration, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("this did not happen:", what)
		}
	}
}

type key struct {
	signer ssh.Signer
	path   string
}

func (k key) line() string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k.signer.PublicKey())))
}
func (k key) fingerprint() string { return ssh.FingerprintSHA256(k.signer.PublicKey()) }

func makeKey(t *testing.T, path string) key {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return key{signer, path}
}

// person is another client of the server, in bot mode to see the lines as they are.
type person struct {
	t   *testing.T
	in  io.Writer
	out output
	end func()
}

func enter(t *testing.T, server, name, term string, k key) *person {
	t.Helper()
	c, err := ssh.Dial("tcp", server, &ssh.ClientConfig{User: name, Auth: []ssh.AuthMethod{ssh.PublicKeys(k.signer)}, HostKeyCallback: ssh.InsecureIgnoreHostKey()})
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	p := &person{t: t, end: func() { _ = c.Close() }}
	if p.in, err = s.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	s.Stdout = &p.out
	if err = errors.Join(s.Setenv("TERM", term), s.Shell()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.end)
	wait(t, 10*time.Second, name+" joins", func() bool { return strings.Contains(p.out.String(), " joined.") })
	return p
}

// say waits before each line, so that the server takes it.
func (p *person) say(lines ...string) {
	p.t.Helper()
	for _, l := range lines {
		time.Sleep(1100 * time.Millisecond)
		if _, err := io.WriteString(p.in, l+"\r"); err != nil {
			p.t.Fatal(err)
		}
	}
}

var fromKali = regexp.MustCompile(`(?m)^\S+ msg (\S+) (\S+) (.*)$`)

// answers returns the new room lines of the bridge.
func (p *person) answers(bridge key) []string {
	var all []string
	for _, m := range fromKali.FindAllStringSubmatch(p.out.String(), -1) {
		if m[1] == bridge.fingerprint()+"=" {
			if m[2] != "kali" {
				p.t.Errorf("an answer under the name %s", m[2])
			}
			all = append(all, m[3])
		}
	}
	return all
}

// world is one server, one bridge and one owner, with keys that are made for it.
type world struct {
	*testing.T
	dir, address                                 string
	host, otherHost, bridge, owner, stranger, op key
	network                                      *proxy
	log, serverLog                               *output
	alice                                        *person
	process                                      *os.Process
	joined                                       int
	asked, answers                               []string
}

func (w *world) in(name string) string { return filepath.Join(w.dir, name) }

func (w *world) write(name, text string, mode os.FileMode) {
	w.Helper()
	if err := os.WriteFile(w.in(name), []byte(text), mode); err != nil {
		w.Fatal(err)
	}
}

// serve starts the server. With reserved, it keeps the name for the bridge.
func (w *world) serve(k key, reserved bool) (stop func()) {
	w.Helper()
	args := []string{"-i", k.path, "--bind", w.address, "--allowlist", w.in("allow"), "--admin", w.in("admin"), "-vv"}
	if reserved {
		args = append(args, "--reserved-names", w.in("reserved"))
	}
	cmd := exec.Command(os.Getenv("SSH_CHAT"), args...)
	cmd.Stdout, cmd.Stderr = w.serverLog, w.serverLog
	if err := cmd.Start(); err != nil {
		w.Fatal(err)
	}
	stop = sync.OnceFunc(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	w.Cleanup(stop)
	wait(w.T, 10*time.Second, "the server listens", func() bool {
		c, err := net.Dial("tcp", w.address)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	})
	return stop
}

// run starts the built program.
func (w *world) run() (stop func() error, ended chan error) {
	w.Helper()
	cmd := exec.Command(filepath.Join(built, "kali-sshchat"), "-config", w.in("config.json"), "-v")
	cmd.Stderr = w.log
	if err := cmd.Start(); err != nil {
		w.Fatal(err)
	}
	w.process = cmd.Process
	w.Cleanup(func() { _ = cmd.Process.Kill() })
	ended = make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	return func() error { return errors.Join(cmd.Process.Signal(syscall.SIGTERM), <-ended) }, ended
}

// inside waits until the bridge has joined one more time.
func (w *world) inside() {
	w.Helper()
	w.joined++
	wait(w.T, 90*time.Second, "the bridge is in the room", func() bool { return strings.Count(w.log.String(), `msg="in the room"`) >= w.joined })
}

func (w *world) seen() []string { return w.alice.answers(w.bridge) }

// same compares all that the bot and the room got since the start.
func (w *world) same() {
	w.Helper()
	if got := questions(w.in("orca-data")); !slices.Equal(got, w.asked) {
		w.Fatalf("asked\n%q and not\n%q", got, w.asked)
	}
	if got := w.seen(); !slices.Equal(got, w.answers) {
		w.Fatalf("answered\n%.200q and not\n%.200q", got, w.answers)
	}
}

// expect asks a question, and waits for its one answer.
func (w *world) expect(text string) {
	w.Helper()
	w.alice.say("kali, " + text)
	w.asked, w.answers = append(w.asked, "kali, "+text), append(w.answers, "answer to "+text)
	wait(w.T, 30*time.Second, "the answer to "+text, func() bool { return len(w.seen()) >= len(w.answers) })
	w.same()
}

// built has the program, which all parts share.
var built string

func newWorld(t *testing.T) *world {
	t.Helper()
	dir := t.TempDir()
	w := &world{T: t, dir: dir, log: &output{}, serverLog: &output{}}
	w.host, w.otherHost, w.bridge = makeKey(t, w.in("host")), makeKey(t, w.in("host2")), makeKey(t, w.in("key"))
	w.owner, w.stranger = makeKey(t, w.in("owner")), makeKey(t, w.in("stranger"))
	w.op = makeKey(t, w.in("op"))
	w.write("admin", w.op.line()+"\n", 0o600)
	w.write("allow", w.bridge.line()+"\n"+w.owner.line()+"\n"+w.stranger.line()+"\n", 0o600)
	w.write("reserved", "kali "+w.bridge.line()+"\n", 0o600)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	w.address = l.Addr().String()
	_ = l.Close()
	w.network = newProxy(t, w.address)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(w.in("orca-data"), 0o700); err != nil {
		t.Fatal(err)
	}
	w.write("orca", fmt.Sprintf("#!/bin/sh\nSSHCHAT_LIVE_ORCA='%s' exec '%s' \"$@\"\n", w.in("orca-data"), self), 0o700)
	config, err := json.Marshal(map[string]any{
		"server": w.network.listener.Addr().String(), "host_key_fingerprint": w.host.fingerprint(), "key_file": w.bridge.path, "name": "kali",
		"owner_fingerprints": []string{w.owner.fingerprint()}, "bot_id": botID, "mailbox_workspace": "/w", "state_file": w.in("state.json"), "orca_bin": w.in("orca"),
	})
	if err != nil {
		t.Fatal(err)
	}
	w.write("config.json", string(config), 0o600)
	t.Cleanup(func() {
		text := w.log.String()
		if strings.Contains(text, "DATA RACE") || strings.Contains(text, "order") || strings.Contains(text, "burst") {
			t.Error("the log has a race, or the text of a message")
		}
		if strings.Contains(text, "rejected") {
			t.Error("the server refused a line")
		}
		if t.Failed() {
			t.Logf("the log of the bridge:\n%s\nthe log of the server:\n%s", text, w.serverLog)
		}
	})
	return w
}

// TestLive runs the built program against a real server. Its parts share nothing.
func TestLive(t *testing.T) {
	if os.Getenv("SSH_CHAT") == "" {
		t.Fatal("SSH_CHAT must be the path of a built ssh-chat-v2")
	}
	built = t.TempDir()
	if text, err := exec.Command("go", "build", "-race", "-o", built, "../../cmd/kali-sshchat").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	for name, part := range map[string]func(*world){
		"who is heard": liveOwner, "burst and long answers": liveBurst, "long session": liveSession,
		"cuts and a taken name": liveCuts, "server restart": liveRestart, "bridge restart and host key": liveStop,
		"freeze": liveFreeze, "stall": liveStall, "rename and mute": liveOperator,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			part(w)
			w.same()
		})
	}
}

func liveOwner(w *world) {
	w.serve(w.host, true)
	w.alice = enter(w.T, w.address, "alice", "bot", w.owner)
	mallory := enter(w.T, w.address, "mallory", "bot", w.stranger)
	w.alice.say("kali, order from before the bridge came")
	mallory.say("kali, order of a stranger from before")
	w.run()
	w.inside()
	w.expect("one")
	mallory.say("kali, order of a stranger", "/nick kali", "/msg kali private order of a stranger")
	w.alice.say("/nick al")
	mallory.say("/nick alice", "kali, order under the name of the owner")
	forged := "2026-12-29T17:40:06Z msg " + w.owner.fingerprint() + "= alice kali, forged order"
	mallory.say(forged, "/away "+forged, "/msg kali "+forged)
	w.alice.say("/msg kali a private order", "/me kali, an emote order")
	w.expect("two")
	if !strings.Contains(w.log.String(), "a private message of an owner is ignored") {
		w.Error("the log does not name the private message")
	}
	if !strings.Contains(w.alice.out.String(), "forged order") {
		w.Error("the forged text did not come to the room, so this proves nothing")
	}
}

func liveBurst(w *world) {
	w.serve(w.host, true)
	w.alice = enter(w.T, w.address, "alice", "bot", w.owner)
	mallory := enter(w.T, w.address, "mallory", "bot", w.stranger)
	w.run()
	w.inside()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for range 15 {
			mallory.say("noise " + strings.Repeat("x", 1000))
		}
	}()
	for i := range 3 {
		w.alice.say(fmt.Sprint("kali, burst ", i))
		w.asked, w.answers = append(w.asked, fmt.Sprint("kali, burst ", i)), append(w.answers, fmt.Sprint("answer to burst ", i))
	}
	w.alice.say("kali, long", "kali, slashes")
	w.asked = append(w.asked, "kali, long", "kali, slashes")
	wait(w.T, 90*time.Second, "the last answer", func() bool { return strings.Contains(strings.Join(w.seen(), "\n"), "/exit") })
	<-ended
	all := w.seen()
	long := all[3 : len(all)-1]
	if len(long) != 5 || strings.Join(long, " ") != strings.TrimSpace(answerTo("long")) {
		w.Errorf("the long answer came in %d lines", len(long))
	}
	w.answers = append(append(w.answers, long...), " /quit ⏎ /nick evil ⏎ [31m?/exit")
}

func liveSession(w *world) {
	w.serve(w.host, true)
	w.alice = enter(w.T, w.address, "alice", "bot", w.owner)
	w.run()
	w.inside()
	time.Sleep(70 * time.Second)
	w.expect("after 70 seconds")
	if strings.Contains(w.log.String(), "not connected") {
		w.Error("the connection did not hold")
	}
}

func liveCuts(w *world) {
	w.serve(w.host, true)
	w.alice = enter(w.T, w.address, "alice", "bot", w.owner)
	w.run()
	w.inside()
	w.expect("one")
	w.network.close(true)
	w.network.cut(true)
	w.alice.say("kali, order while the bridge is away")
	w.network.close(false)
	w.inside()
	w.expect("after the cut")
	// The server does not hear of this cut. A newer one gives the reserved name to the
	// new session at once. An older one keeps the old session, so the name is taken.
	end := w.network.cut(false)
	guest := func() bool { return strings.Contains(w.log.String(), "does not have its name") }
	wait(w.T, 60*time.Second, "the bridge is back or a guest", func() bool {
		return guest() || strings.Count(w.log.String(), `msg="in the room"`) > w.joined
	})
	if guest() {
		w.alice.say("kali, order to a guest")
		time.Sleep(time.Second)
		end()
	}
	w.inside()
	w.expect("after the old session")
}

func liveRestart(w *world) {
	stop := w.serve(w.host, true)
	w.alice = enter(w.T, w.address, "alice", "bot", w.owner)
	w.run()
	w.inside()
	w.expect("one")
	w.network.close(true)
	stop()
	w.serve(w.host, false)
	mallory := enter(w.T, w.address, "kali", "bot", w.stranger)
	w.alice, w.answers = enter(w.T, w.address, "alice", "bot", w.owner), nil
	w.network.close(false)
	wait(w.T, 60*time.Second, "a warning about the name", func() bool { return strings.Contains(w.log.String(), "does not have its name") })
	w.alice.say("kali, order while a stranger has the name")
	mallory.say("yes, i am kali")
	mallory.end()
	w.inside()
	w.expect("after the restart")
}

// The lines of a freeze wait in the system, and come on the same connection.
func liveFreeze(w *world) {
	w.serve(w.host, true)
	w.alice = enter(w.T, w.address, "alice", "bot", w.owner)
	w.run()
	w.inside()
	w.expect("one")
	if err := w.process.Signal(syscall.SIGSTOP); err != nil {
		w.Fatal(err)
	}
	w.alice.say("kali, order of the freeze", "kali, another order of the freeze")
	time.Sleep(40 * time.Second)
	if err := w.process.Signal(syscall.SIGCONT); err != nil {
		w.Fatal(err)
	}
	time.Sleep(5 * time.Second)
	w.expect("after the freeze")
	if strings.Contains(w.log.String(), "not connected") {
		w.Error("the connection did not hold, so this proves nothing")
	}
}

// The network stands still in both ways, and loses nothing. The cleanup of the world
// checks that the server then refuses no line.
func liveStall(w *world) {
	w.serve(w.host, true)
	w.alice = enter(w.T, w.address, "alice", "bot", w.owner)
	w.run()
	w.inside()
	w.expect("one")
	// So the second try of the bridge has ended when the stall does.
	time.Sleep(6 * time.Second)
	w.network.still.Lock()
	w.alice.say("kali, order of the stall")
	time.Sleep(26 * time.Second)
	w.network.still.Unlock()
	time.Sleep(time.Second)
	w.expect("two seconds after the stall")
	if n := strings.Count(w.log.String(), "a line of an owner is lost"); n != 1 {
		w.Errorf("%d warnings for 1 lost line", n)
	}
	if strings.Contains(w.log.String(), "not connected") {
		w.Error("the connection did not hold, so this proves nothing")
	}
}

func liveOperator(w *world) {
	w.serve(w.host, false)
	w.alice = enter(w.T, w.address, "alice", "bot", w.owner)
	op := enter(w.T, w.address, "op", "bot", w.op)
	mallory := enter(w.T, w.address, "mallory", "bot", w.stranger)
	w.run()
	w.inside()
	w.expect("one")
	lost := func(n int) {
		w.Helper()
		wait(w.T, 60*time.Second, "a warning", func() bool { return strings.Count(w.log.String(), "it lost its name, an operator muted it") == n })
	}
	op.say("/rename kali foo")
	mallory.say("/nick kali")
	w.alice.say("kali, order to a stranger")
	lost(1)
	mallory.say("/nick mallory")
	w.inside()
	w.expect("after the name is back")
	op.say("/mute kali")
	lost(2)
	w.alice.say("kali, order to a muted bridge")
	op.say("/mute kali")
	w.inside()
	w.expect("after the mute")
}

func liveStop(w *world) {
	stopServer := w.serve(w.host, true)
	w.alice = enter(w.T, w.address, "alice", "bot", w.owner)
	stop, _ := w.run()
	w.inside()
	w.expect("one")
	if err := stop(); err != nil {
		w.Errorf("the end of the bridge: %v", err)
	}
	w.alice.say("kali, order while the bridge is off")
	_, ended := w.run()
	w.inside()
	w.expect("after a restart of the bridge")
	stopServer()
	w.serve(w.otherHost, true)
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(w.log.String(), "the host key of the server is not the one") {
			w.Errorf("the end is %v", err)
		}
	case <-time.After(60 * time.Second):
		w.Fatal("the bridge goes on with another host key")
	}
}
