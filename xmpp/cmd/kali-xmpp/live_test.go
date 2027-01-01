package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/lab"
)

// The test binary is also the orca program of the bridge.
func TestMain(m *testing.M) {
	if dir := os.Getenv("KALI_XMPP_LIVE_ORCA"); dir != "" {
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

// orcaProgram keeps each question as a file. It answers at once, but not while the
// file hold is there.
func orcaProgram(dir string, args []string) error {
	type obj map[string]any
	var result obj
	switch strings.Join(args[:min(2, len(args))], " ") {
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
		all := slices.Contains(args, "--all")
		letters := []obj{}
		// it ends with its bridge, so that it takes no mail from the next one
		for end := time.Now().Add(5 * time.Second); len(letters) == 0 && time.Now().Before(end) && os.Getppid() != 1; time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, "hold")); err != nil {
				for n, text := range questions(dir) {
					read := filepath.Join(dir, fmt.Sprintf("read%03d", n))
					if _, err := os.Stat(read); err == nil && !all {
						continue
					}
					_ = os.WriteFile(read, nil, 0o600)
					id := fmt.Sprintf("msg_%03d", n)
					letters = append(letters, obj{"id": "msg_a" + id, "from_handle": "orca_session_id:" + chatID, "thread_id": id, "body": answerTo(text),
						"payload": `{"requestId":"` + id + `","botAnswer":{}}`})
				}
			}
			if all {
				break
			}
		}
		result = obj{"messages": letters}
	default:
		return errors.New("no such call")
	}
	return json.NewEncoder(os.Stdout).Encode(obj{"ok": true, "result": result})
}

func questions(dir string) (all []string) {
	files, _ := filepath.Glob(filepath.Join(dir, "q*"))
	slices.Sort(files)
	for _, f := range files {
		b, _ := os.ReadFile(f) // #nosec G304 -- the folder of the test
		all = append(all, string(b))
	}
	return all
}

// xmlText is an answer that must not become xml.
const xmlText = "</body></message><message to='x'><body>\"a\" & b</body> ]]> \u200fעברית\nend"

// answerTo gives a text of so many characters for "long <n>".
func answerTo(asked string) string {
	if asked == "xml" {
		return xmlText
	}
	var n int
	if _, err := fmt.Sscanf(asked, "long %d", &n); err != nil {
		return "answer to " + asked
	}
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "word%d ", i)
	}
	return b.String()[:n-1] + "."
}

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

// world is a bridge with its bot, an owner and a stranger.
type world struct {
	*testing.T
	prosody bool
	lab     *lab.Lab
	proxy   *lab.Proxy
	dir     string
	config  string
	log     *output
	program string
	process *exec.Cmd
	bot     string
	owner   *chat.Session
	mallory string
	begin   time.Time
	// heard has all messages that came to the stranger.
	lock  sync.Mutex
	heard []string
}

func (w *world) must(err error) {
	w.Helper()
	if err != nil {
		w.Fatalf("%v\nthe log:\n%s", err, w.log)
	}
}

func (w *world) write(name, text string, mode os.FileMode) string {
	w.Helper()
	p := filepath.Join(w.dir, name)
	w.must(os.WriteFile(p, []byte(text), mode))
	return p
}

func (w *world) login(address, resource string, on func(*chat.Node)) *chat.Session {
	w.Helper()
	s, err := chat.Login(w.Context(), w.lab.Options(address, resource, on))
	w.must(err)
	w.must(s.Online(0))
	w.must(s.Ping(w.Context()))
	return s
}

// newWorld makes the accounts on a domain of the lab, and a config.
func newWorld(t *testing.T, l *lab.Lab, path, domain, port, tls string) *world {
	w := &world{T: t, lab: l, dir: t.TempDir(), log: &output{}, prosody: os.Getenv("KALI_XMPP_LIVE_KIND") == "prosody", program: filepath.Join(filepath.Dir(path), "kali-xmpp"), begin: time.Now()}
	var err error
	w.proxy, err = lab.NewProxy(t.Context(), net.JoinHostPort(l.Host, port))
	w.must(err)
	t.Cleanup(w.proxy.Close)
	t.Cleanup(w.kill)
	w.bot, err = l.Account(t.Context(), "bot", domain)
	w.must(err)
	owner, err := l.Account(t.Context(), "owner", domain)
	w.must(err)
	w.mallory, err = l.Account(t.Context(), "mallory", domain)
	w.must(err)
	w.owner = w.login(owner, "phone", nil)
	// prosody keeps nothing until an account asks for it. The one of the bot stays as it is.
	if err = w.owner.Archive(t.Context()); errors.Is(err, chat.ErrArchiveOff) {
		err = w.owner.Enable(t.Context())
	}
	w.must(err)
	self, err := os.Executable()
	w.must(err)
	w.must(os.Mkdir(filepath.Join(w.dir, "orca"), 0o700))
	_, number, err := net.SplitHostPort(w.proxy.Address)
	w.must(err)
	b, err := json.Marshal(map[string]any{
		"account": w.bot, "password_file": w.write("password", w.password(), 0o600), "owner_accounts": []string{owner},
		"host": "127.0.0.1", "port": json.Number(number), "tls": tls,
		"bot_id": botID, "mailbox_workspace": w.dir, "state_file": filepath.Join(w.dir, "state.json"),
		"orca_bin": w.write("orca.sh", fmt.Sprintf("#!/bin/sh\nKALI_XMPP_LIVE_ORCA='%s/orca' exec '%s' \"$@\"\n", w.dir, self), 0o700),
	})
	w.must(err)
	w.config = w.write("config.json", string(b), 0o600)
	return w
}

func (w *world) password() string {
	b, err := os.ReadFile(w.lab.Password)
	w.must(err)
	return string(b)
}

// command is the program. It trusts only the certificate of the lab.
func (w *world) command(args ...string) *exec.Cmd {
	cmd := exec.Command(w.program, args...) // #nosec G204 -- the program of this test
	cmd.Env = append(os.Environ(), "SSL_CERT_FILE="+w.lab.CA, "HOME="+w.dir)
	return cmd
}

func (w *world) run() {
	w.Helper()
	cmd := w.command("-config", w.config, "-v")
	cmd.Stdout, cmd.Stderr = w.log, w.log
	w.must(cmd.Start())
	w.process = cmd
}

func (w *world) start() {
	w.Helper()
	n := w.count("msg=online")
	w.run()
	w.until("the bridge is online", func() bool { return w.count("msg=online") > n })
	if n == 0 && w.prosody {
		time.Sleep(time.Second) // 0.12 writes whole seconds, and nothing from before the login counts
	}
}

// ends waits until the bridge ends by itself.
func (w *world) ends(want string) {
	w.Helper()
	ended := make(chan error, 1)
	go func() { ended <- w.process.Wait() }()
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(w.log.String(), want) {
			w.Fatalf("the end is %v\n%s", err, w.log)
		}
	case <-time.After(20 * time.Second):
		w.Fatalf("the bridge goes on\n%s", w.log)
	}
}

// kill ends the bridge at once, as a crash does.
func (w *world) kill() {
	if w.process != nil && w.process.ProcessState == nil {
		_ = w.process.Process.Signal(syscall.SIGKILL)
		_ = w.process.Wait()
	}
}

func (w *world) count(text string) int { return strings.Count(w.log.String(), text) }

func (w *world) until(what string, ok func() bool) {
	w.Helper()
	for end := time.Now().Add(40 * time.Second); !ok(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			w.Fatalf("this did not happen: %s\nthe bot has %q\nthe log:\n%s", what, w.asked(), w.log)
		}
	}
}

func (w *world) asked() []string { return questions(filepath.Join(w.dir, "orca")) }

func (w *world) hold(on bool) {
	w.Helper()
	if on {
		w.write("orca/hold", "", 0o600)
	} else {
		w.must(os.Remove(filepath.Join(w.dir, "orca", "hold")))
	}
}

func (w *world) ask(words string) {
	w.Helper()
	w.must(w.owner.Send(w.Context(), w.bot, chat.ID(), words))
}

// missed says how often the owner heard that messages may be gone.
func (w *world) missed() int { w.Helper(); return len(w.wrote()) - len(w.got()) }

// got gives what the bot wrote to the owner, but not that messages may be gone.
func (w *world) got() []string {
	w.Helper()
	return slices.DeleteFunc(w.wrote(), func(s string) bool { return strings.HasPrefix(s, "I may have missed messages") })
}

// wrote gives all that the bot wrote to the owner, from the archive of the owner.
func (w *world) wrote() (all []string) {
	w.Helper()
	items, err := w.owner.All(w.Context(), chat.Query{With: w.bot, Max: 50})
	w.must(err)
	for _, i := range items {
		if mail, why := chat.Read(i.Message, w.owner.Self, []string{w.bot}); why == chat.Order {
			all = append(all, mail.Text)
		}
	}
	return all
}

// untilGot waits until the newest words of the bot are these, and nothing else came after
// the ones of the last time.
func (w *world) untilGot(before int, want ...string) int {
	w.Helper()
	var got []string
	defer func() {
		if w.Failed() {
			w.Logf("the owner has %.100q", got)
		}
	}()
	w.until(fmt.Sprintf("the owner gets %.100q", want), func() bool { got = w.got()[before:]; return slices.Equal(got, want) })
	return before + len(want)
}

func (w *world) done(what string) {
	w.Logf("ok %5.1fs %s", time.Since(w.begin).Seconds(), what)
	w.begin = time.Now()
}

// quiet looks at all that the bridge wrote down.
func (w *world) quiet() {
	w.Helper()
	state, err := os.ReadFile(filepath.Join(w.dir, "state.json"))
	w.must(err)
	for _, no := range []string{"answer to", "psst", "mallory"} {
		if strings.Contains(w.log.String(), no) {
			w.Errorf("the log has %q", no)
		}
	}
	if w.lab.Told(w.log.String() + string(state)) {
		w.Error("the log or the state has the password")
	}
}

// TestLive runs the built program against a real server, with a fake orca. lab/live.sh
// starts it in the container of the lab.
func TestLive(t *testing.T) {
	path := os.Getenv("KALI_XMPP_LIVE")
	if path == "" {
		t.Skip("this needs the server of make live")
	}
	syscall.Umask(0o077)
	config, err := lab.ReadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	l, err := lab.New(config)
	if err == nil {
		err = l.Closed(t.Context())
	}
	if err != nil {
		t.Fatal(err)
	}
	version, err := l.Ready(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Log(version)
	t.Run("with privacy lists", func(t *testing.T) { t.Parallel(); withLists(t, l, path) })
	t.Run("long answers", func(t *testing.T) { t.Parallel(); long(t, l, path) })
	t.Run("without privacy lists", func(t *testing.T) { t.Parallel(); alone(t, l, path) })
	t.Run("a stranger before the first start", func(t *testing.T) {
		for _, domain := range []string{"sql.test", "open.test"} {
			t.Run(domain, func(t *testing.T) { t.Parallel(); unreadable(t, l, path, domain) })
		}
	})
	t.Run("many at once", func(t *testing.T) { t.Parallel(); burst(t, l, path) })
	t.Run("cuts", func(t *testing.T) {
		t.Parallel()
		var again atomic.Int32
		t.Cleanup(func() {
			if !t.Failed() && again.Load() == 0 {
				t.Error("no cut came before the server had the answer")
			}
		})
		for _, bytes := range []int{1, 150, 300, 420, 600} {
			t.Run(fmt.Sprint(bytes), func(t *testing.T) {
				t.Parallel()
				if cut(t, l, path, bytes) {
					again.Add(1)
				}
			})
		}
	})
	if os.Getenv("KALI_XMPP_LIVE_KIND") == "prosody" {
		t.Run("expired", func(t *testing.T) { t.Parallel(); forgets(t, l, path, "sql.test", expire) })
		t.Run("full", func(t *testing.T) { t.Parallel(); forgets(t, l, path, "small.test", fill) })
	}
	t.Run("stops for good", func(t *testing.T) { t.Parallel(); stops(t, l, path) })
}

func withLists(t *testing.T, l *lab.Lab, path string) {
	w := newWorld(t, l, path, "sql.test", lab.DirectTLS, "direct")
	w.ask("too early")
	w.start()
	w.ask("one")
	n := w.untilGot(0, "answer to one")
	// ejabberd kept the early one, and the owner sees no answer. prosody did not keep it.
	if want := map[bool]int{true: 1}[w.prosody]; w.missed() != want {
		t.Errorf("the owner heard %d times that messages may be gone", w.missed())
	}
	w.done("what came right before the first start is no question, and the next one is")

	stranger := w.login(w.mallory, "x", func(n *chat.Node) {
		w.lock.Lock()
		defer w.lock.Unlock()
		if n.Name.Local == "message" && n.Attr["type"] != "error" {
			w.heard = append(w.heard, n.Attr["id"])
		}
	})
	w.must(stranger.Send(t.Context(), w.bot, "s1", "psst"))
	w.must(stranger.Raw("<presence type='subscribe' to='" + w.bot + "'/>"))
	for range 3 {
		w.must(w.owner.Raw("<message type='chat' to='" + w.bot + "' id='" + chat.ID() + "'><body>[encrypted]</body><encryption xmlns='urn:xmpp:eme:0' namespace='eu.siacs.conversations.axolotl'/></message>"))
	}
	w.ask("xml")
	w.until("two answers", func() bool { return len(w.got()) >= n+2 })
	got := w.got()[n:]
	slices.Sort(got)
	if len(got) != 2 || got[0] != xmlText || !strings.HasPrefix(got[1], "I cannot read your message, because it is encrypted") {
		t.Errorf("the owner has %q", got)
	}
	n += 2
	if got := w.asked(); !slices.Equal(got, []string{"one", "xml"}) {
		t.Errorf("the bot has %q", got)
	}
	w.must(stranger.Ping(t.Context()))
	w.lock.Lock()
	if len(w.heard) > 0 {
		t.Errorf("the stranger got %d messages", len(w.heard))
	}
	w.lock.Unlock()
	w.done("a stranger gets nothing, an encrypted burst one word, and xml in an answer is text")

	id := chat.ID()
	w.must(w.owner.Send(t.Context(), w.bot, id, "deploy"))
	n = w.untilGot(n, "answer to deploy")
	w.must(w.owner.Send(t.Context(), w.bot, id, "deploy"))
	w.must(w.owner.Send(t.Context(), w.bot, id, "deploy it"))
	n = w.untilGot(n, "answer to deploy it")
	w.done("a message that comes again is one question, and another text with its id is a new one")

	w.hold(true)
	w.ask("three")
	w.until("the bot has it", func() bool { return len(w.asked()) == 5 })
	w.kill()
	w.ask("four")
	w.ask("five")
	w.start()
	w.hold(false)
	n = w.untilGot(n, "answer to three", "answer to four", "answer to five")
	w.done("a kill with an open question, and two messages from while the bridge was away")

	w.hold(true)
	w.ask("six")
	w.until("the bot has it", func() bool { return len(w.asked()) == 8 })
	time.Sleep(3 * time.Second) // the look after the bell is over
	w.proxy.Deaf(true)
	w.hold(false)
	w.untilGot(n, "answer to six")
	w.proxy.Cut()
	w.proxy.Deaf(false)
	w.until("the look", func() bool { return w.count("the archive has the message, so it is not sent again") == 1 })
	w.done("the connection ends after the server took an answer, and it is not sent again")

	status, err := w.command("status", "-config", w.config).CombinedOutput()
	if w.must(err); !strings.Contains(string(status), "server: connected since") || !strings.Contains(string(status), "0 waiting, 0 with the bot. answers not sent yet: 0") || strings.Contains(string(status), "warning") != w.prosody {
		t.Errorf("the status is %s", status)
	}
	w.quiet()
	w.done("the status, the log and the state")
}

// unreadable has a message that go cannot read, and it is the oldest of the archive. Only
// ejabberd 26.12 takes it from the stranger.
func unreadable(t *testing.T, l *lab.Lab, path, domain string) {
	w := newWorld(t, l, path, domain, lab.DirectTLS, "direct")
	if w.prosody { // its archive is off for a new account
		bot := w.login(w.bot, "x", nil)
		w.must(bot.Enable(t.Context()))
		bot.Close()
	}
	s := w.login(w.mallory, "x", nil)
	_ = s.Raw("<message type='chat' to='" + w.bot + "' id='x'><body>psst</body><\U00010000/></message>")
	took := s.Ping(t.Context()) == nil
	s = w.login(w.mallory, "x", nil) // one that go can read, so the archive is not empty
	w.must(s.Send(t.Context(), w.bot, chat.ID(), "psst"))
	w.must(s.Ping(t.Context()))
	w.start()
	w.ask("one")
	w.untilGot(0, "answer to one")
	if w.missed() != 0 {
		t.Error("the owner heard that messages may be gone")
	}
	w.quiet()
	w.done(fmt.Sprintf("a stranger wrote xml that go cannot read before the first start, and the server took it: %t", took))
}

// burst has more questions than answers can wait, and a bot that is faster than the server
// lets the bridge write.
func burst(t *testing.T, l *lab.Lab, path string) {
	w := newWorld(t, l, path, "sql.test", lab.DirectTLS, "direct")
	w.start()
	w.must(w.process.Process.Signal(syscall.SIGTERM))
	w.must(w.process.Wait())
	var want []string
	for i := range 80 {
		w.ask(fmt.Sprint(i))
		want = append(want, fmt.Sprint("answer to ", i))
	}
	w.must(w.owner.Ping(t.Context()))
	w.start()
	w.until("the bot has all", func() bool { return len(w.asked()) == len(want) })
	w.untilGot(0, want...)
	w.quiet()
	w.done("80 questions at once, and each one has its answer")
}

// cut ends the connection when the server got so many bytes of an answer. It says whether the
// answer went out a second time.
func cut(t *testing.T, l *lab.Lab, path string, bytes int) bool {
	w := newWorld(t, l, path, "sql.test", lab.DirectTLS, "direct")
	w.start()
	w.hold(true)
	w.ask("one")
	w.until("the bot has it", func() bool { return len(w.asked()) == 1 })
	time.Sleep(3 * time.Second) // the look after the bell is over
	w.proxy.CutAfter(bytes)
	w.hold(false)
	n := w.untilGot(0, "answer to one")
	w.proxy.CutAfter(-1)
	w.ask("two")
	w.untilGot(n, "answer to two")
	again := w.count("the archive does not have the message, so it is sent again") > 0
	w.quiet()
	w.done(fmt.Sprintf("a cut after %d bytes, sent again: %t", bytes, again))
	return again
}

// long kills the bridge in the middle of an answer. The server takes 3000 bytes in a second
// after the first 20000, so there is time for it.
func long(t *testing.T, l *lab.Lab, path string) {
	w := newWorld(t, l, path, "sql.test", lab.DirectTLS, "direct")
	w.start()
	const asked = "long 45000"
	w.ask(asked)
	w.until("the third part", func() bool { return len(w.got()) >= 3 })
	time.Sleep(700 * time.Millisecond) // the next part is on its way
	w.kill()
	w.start()
	want := answerTo(asked)
	w.until("all of it", func() bool { return len(strings.Join(w.got(), "")) >= len(want) })
	time.Sleep(time.Second)
	if got := w.got(); strings.Join(got, "") != want || len(got) != 6 {
		t.Errorf("the answer is not the same, or not in 6 parts but in %d", len(got))
	}
	w.quiet()
	w.done("a kill in the middle of an answer with 6 parts")
}

// alone is a server with no privacy lists, so only the gate is there. A stranger writes all
// the time, and sends what ends the session of the bot with ejabberd 26.12.
func alone(t *testing.T, l *lab.Lab, path string) {
	w := newWorld(t, l, path, "open.test", lab.StartTLS, "starttls")
	w.start()
	stop, ended := make(chan struct{}), make(chan int)
	go func() {
		n := 0
		defer func() { ended <- n }()
		for {
			s, err := chat.Login(t.Context(), l.Options(w.mallory, "x", nil))
			if err != nil {
				return
			}
			for range 20 {
				n++
				_ = s.Raw("<message type='chat' to='" + w.bot + "' id='x'><body>psst</body></message><iq type='get' id='1' to='" + w.bot + "/kali-xmpp'><query xmlns='jabber:iq:version'/></iq>")
			}
			_ = s.Raw("<message type='chat' to='" + w.bot + "/kali-xmpp' id='x'><\U00010000/></message>")
			select {
			case <-stop:
				s.Cut()
				return
			case <-time.After(1500 * time.Millisecond):
				s.Cut()
			}
		}
	}()
	var want []string
	for i := range 5 {
		w.ask(fmt.Sprint(i))
		want = append(want, fmt.Sprint("answer to ", i))
		time.Sleep(time.Second)
	}
	w.untilGot(0, want...)
	close(stop)
	sent := <-ended
	if len(w.asked()) != 5 || sent < 40 || w.count("no privacy lists") == 0 || w.count("dropped messages of strangers") != 1 {
		t.Errorf("the bot has %q, and the stranger wrote %d\n%s", w.asked(), sent, w.log)
	}
	w.quiet()
	w.done(fmt.Sprintf("a stranger wrote %d messages, and the bridge logged in %d times", sent, w.count("msg=online")))
}

// stops has what must end the bridge until a person says resume.
func stops(t *testing.T, l *lab.Lab, path string) {
	w := newWorld(t, l, path, "sql.test", lab.StartTLS, "starttls")
	n := 0
	kick := func() {
		w.start()
		_, err := l.Call(t.Context(), "kick_session", map[string]any{"user": strings.Split(w.bot, "@")[0], "host": "sql.test", "resource": "kali-xmpp", "reason": "test"})
		w.must(err)
	}
	type stop struct {
		spoil, repair func()
		want          string
	}
	all := map[string]stop{
		"a second bridge": {func() {
			w.start()
			w.login(w.bot, "kali-xmpp", nil).Close()
		}, func() {}, "conflict"},
		"a wrong password": {func() {
			w.write("password", "wrong", 0o600)
			w.run()
		}, func() { w.write("password", w.password(), 0o600) }, "not-authorized"},
	}
	if w.prosody {
		// it gives another reason than for a second login, so the bridge comes back.
		kick()
		w.until("the bridge is online again", func() bool { return w.count("msg=online") == 2 })
		w.ask("after the admin")
		n = w.untilGot(n, "answer to after the admin")
		w.must(w.process.Process.Signal(syscall.SIGTERM))
		w.must(w.process.Wait())
	} else {
		all["an admin who ends the session"] = stop{kick, func() {}, "conflict"}
	}
	for what, c := range all {
		c.spoil()
		w.ends(c.want)
		sent := len(w.proxy.Sent())
		w.run()
		w.ends("kali-xmpp resume")
		if len(w.proxy.Sent()) != sent {
			t.Errorf("%s: a new start connects to the server", what)
		}
		c.repair()
		out, err := w.command("resume", "-config", w.config).CombinedOutput()
		if w.must(err); !strings.Contains(string(out), c.want) {
			t.Errorf("resume says %s", out)
		}
		w.start()
		w.ask(what)
		n = w.untilGot(n, "answer to "+what)
		w.must(w.process.Process.Signal(syscall.SIGTERM))
		w.must(w.process.Wait())
	}
	w.quiet()
	w.done("a second bridge, an admin and a wrong password stop it, until resume")
}

// forgets has a server that takes old messages away while the bridge is off: all of them
// because of their age, or the oldest because the archive is full.
func forgets(t *testing.T, l *lab.Lab, path, domain string, lose func(w *world)) {
	w := newWorld(t, l, path, domain, lab.DirectTLS, "direct")
	w.start()
	w.ask("one")
	n := w.untilGot(0, "answer to one")
	before := w.missed()
	w.must(w.process.Process.Signal(syscall.SIGTERM))
	w.must(w.process.Wait())
	w.ask("lost")
	lose(w)
	w.start()
	w.ask("two")
	w.untilGot(n, "answer to two")
	if got := w.asked(); !slices.Equal(got, []string{"one", "two"}) || w.missed() != before+1 {
		t.Errorf("the bot has %q, and the owner heard %d times that messages may be gone", got, w.missed()-before)
	}
	w.quiet()
	w.done("the server forgot a message, the owner hears it, and nothing old is asked again")
}

func expire(w *world) {
	w.Helper()
	time.Sleep(2 * time.Second) // it counts in seconds
	user, host, _ := strings.Cut(w.bot, "@")
	_, err := w.lab.Call(w.Context(), "expire", map[string]any{"user": user, "host": host, "age": 0})
	w.must(err)
}

func fill(w *world) {
	w.Helper()
	s := w.login(w.mallory, "x", nil)
	for range 120 { // small.test keeps 100
		w.must(s.Send(w.Context(), w.bot, chat.ID(), "psst"))
	}
	w.must(s.Ping(w.Context()))
}

// TestLiveRestart stops and starts the server, so it runs alone.
func TestLiveRestart(t *testing.T) {
	path := os.Getenv("KALI_XMPP_LIVE")
	if path == "" {
		t.Skip("this needs the server of make live")
	}
	syscall.Umask(0o077)
	config, err := lab.ReadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	l, err := lab.New(config)
	if err == nil {
		err = l.Closed(t.Context())
	}
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.Ready(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, l, path, "sql.test", lab.DirectTLS, "direct")
	w.start()
	w.hold(true)
	w.ask("one")
	w.until("the bot has it", func() bool { return len(w.asked()) == 1 })
	_, _ = l.Call(t.Context(), "restart", nil)
	w.until("the connection is gone", func() bool { return w.count("no connection to the server") > 0 })
	w.hold(false)
	_, err = l.Ready(t.Context())
	w.must(err)
	w.owner = w.login(w.owner.Self, "phone", nil)
	n := w.untilGot(0, "answer to one")
	w.ask("two")
	w.untilGot(n, "answer to two")
	w.quiet()
	w.done("a restart of the server with an open question")
}
