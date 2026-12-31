package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/fediverse/internal/lab"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/text"
)

// The test binary is also the orca program of the bridge.
func TestMain(m *testing.M) {
	if dir := os.Getenv("KALI_FEDI_LIVE_ORCA"); dir != "" {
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

// names has people of the lab in many forms.
const names = "hi @carol, @carol@one.test, @mallory@two.test, `@carol`, https://one.test/@carol and <b>\\@carol</b>"

// answerTo gives a text of so many characters for "long <n>".
func answerTo(asked string) string {
	if asked == "names" {
		return names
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

// A proxy is the network between the bridge and its server. It can hold back what the
// server sends, and it can end all connections.
type proxy struct {
	listen net.Listener
	down   sync.RWMutex // Locked, nothing of the server arrives.
	mu     sync.Mutex
	open   []net.Conn
}

func newProxy(t *testing.T) *proxy {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{listen: l}
	t.Cleanup(func() { _ = l.Close(); p.cut() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go p.pass(c)
		}
	}()
	return p
}

func (p *proxy) pass(a net.Conn) {
	in := bufio.NewReader(a)
	r, err := http.ReadRequest(in)
	if err != nil || r.Method != http.MethodConnect {
		_ = a.Close()
		return
	}
	b, err := net.Dial("tcp", r.Host) // #nosec G704 -- the server of the lab
	if err != nil {
		_ = a.Close()
		return
	}
	p.mu.Lock()
	p.open = append(p.open, a, b)
	p.mu.Unlock()
	_, _ = io.WriteString(a, "HTTP/1.1 200 OK\r\n\r\n")
	go func() { _, _ = io.Copy(b, in); _ = b.Close() }()
	buf := make([]byte, 32<<10)
	for {
		n, err := b.Read(buf)
		p.down.RLock()
		_, bad := a.Write(buf[:n])
		p.down.RUnlock()
		if err != nil || bad != nil {
			_ = a.Close()
			return
		}
	}
}

// cut ends all connections. What was held back is lost.
func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.open {
		_ = c.Close()
	}
	p.open = nil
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

// person is an account of the lab.
type person struct {
	*masto.Client
	address string
	id      string
	mark    string // the notifications from before the test
}

// world is a bridge whose bot is on the first server.
type world struct {
	*testing.T
	lab     *lab.Lab
	network *proxy
	dir     string
	config  string
	log     *output
	program string
	process *exec.Cmd
	grant   *lab.Grant
	bot     *person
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

func (w *world) person(server int, name string) (*person, *lab.Grant) {
	w.Helper()
	s := w.lab.Servers[server]
	var c *masto.Client
	var g *lab.Grant
	w.until("the server is ready", func() bool {
		_, err := masto.New(s.URL, "", w.lab.HTTP()).Instance(w.Context())
		return err == nil
	})
	c, g, err := w.lab.Client(w.Context(), s, name, lab.Scopes)
	w.must(err)
	self, err := c.Self(w.Context())
	w.must(err)
	about, err := c.Instance(w.Context())
	w.must(err)
	mark, err := c.Newest(w.Context(), 80)
	w.must(err)
	return &person{Client: c, address: masto.Address(self, about.Domain), id: self.ID, mark: mark}, g
}

func (w *world) start() {
	w.Helper()
	n := strings.Count(w.log.String(), "bridge started")
	cmd := exec.Command(w.program, "-config", w.config, "-v")
	cmd.Env = append(os.Environ(), "HTTPS_PROXY=http://"+w.network.listen.Addr().String())
	cmd.Stdout, cmd.Stderr = w.log, w.log
	w.must(cmd.Start())
	w.process = cmd
	w.until("the bridge is ready", func() bool { return strings.Count(w.log.String(), "bridge started") > n })
}

// kill ends the bridge at once, as a crash does.
func (w *world) kill() {
	if w.process != nil && w.process.ProcessState == nil {
		_ = w.process.Process.Signal(syscall.SIGKILL)
		_ = w.process.Wait()
	}
}

func (w *world) until(what string, ok func() bool) {
	w.Helper()
	for end := time.Now().Add(60 * time.Second); !ok(); time.Sleep(400 * time.Millisecond) {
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

func (w *world) ask(from *person, words string) masto.Status {
	return w.post(from, words, masto.Direct)
}

func (w *world) post(from *person, words, visibility string) masto.Status {
	w.Helper()
	s, err := from.Post(w.Context(), masto.Post{Text: "@" + w.bot.address + " " + words, Visibility: visibility})
	w.must(err)
	return s
}

// got gives what the bot wrote to a person, sorted, because parts can come in any order.
func (w *world) got(p *person) (all []string) {
	w.Helper()
	found, err := p.After(w.Context(), p.mark, 80)
	w.must(err)
	for _, n := range found {
		if n.Type != "mention" || n.Status == nil {
			continue
		}
		if n.Status.Visibility != masto.Direct || len(n.Status.Mentions) != 1 || n.Status.Mentions[0].ID != p.id {
			w.Errorf("%s got a post that is %s and names %+v", p.address, n.Status.Visibility, n.Status.Mentions)
		}
		words, err := text.Plain(n.Status.Content, "", "")
		w.must(err)
		_, words, _ = strings.Cut(words, " ") // the name of the reader
		all = append(all, words)
	}
	slices.Sort(all)
	return all
}

func (w *world) untilGot(p *person, want ...string) {
	w.Helper()
	slices.Sort(want)
	var got []string
	defer func() {
		if w.Failed() {
			w.Logf("%s has %.300q", p.address, got)
		}
	}()
	w.until(fmt.Sprintf("%s has %.300q", p.address, want), func() bool { got = w.got(p); return slices.Equal(got, want) })
}

// TestLive runs the built program against two real gotosocial servers, with an owner on
// each one and with a fake orca. lab/live.sh starts it in the container of the lab.
func TestLive(t *testing.T) {
	path := os.Getenv("KALI_FEDI_LIVE")
	if path == "" {
		t.Skip("this needs the servers of make live")
	}
	syscall.Umask(0o077)
	config, err := lab.ReadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{T: t, dir: t.TempDir(), log: &output{}, program: filepath.Join(filepath.Dir(path), "kali-fedi"), network: newProxy(t)}
	w.lab, err = lab.New(config, w.dir)
	w.must(err)
	w.must(w.lab.Closed(t.Context()))
	t.Cleanup(w.kill)

	w.bot, w.grant = w.person(0, "bot")
	near, _ := w.person(0, "owner")
	far, _ := w.person(1, "owner")
	mallory, _ := w.person(0, "mallory")
	stranger, _ := w.person(1, "mallory")
	carol, _ := w.person(0, "carol")
	self, err := os.Executable()
	w.must(err)
	w.must(os.Mkdir(filepath.Join(w.dir, "orca"), 0o700))
	b, err := json.Marshal(map[string]any{
		"server": config.Servers[0].URL, "certificate_file": config.CA, "account": w.bot.address, "owner_accounts": []string{near.address, far.address},
		"token_file": w.grant.File, "bot_id": botID, "mailbox_workspace": w.dir, "state_file": filepath.Join(w.dir, "state.json"),
		"orca_bin": w.write("orca.sh", fmt.Sprintf("#!/bin/sh\nKALI_FEDI_LIVE_ORCA='%s/orca' exec '%s' \"$@\"\n", w.dir, self), 0o700),
	})
	w.must(err)
	w.config = w.write("config.json", string(b), 0o600)
	step := time.Now()
	done := func(what string) {
		t.Logf("ok %5.1fs %s", time.Since(step).Seconds(), what)
		step = time.Now()
	}

	// the first post between two servers can be late, so it is one that must not count.
	for _, p := range []*person{far, stranger} {
		word := "early from " + p.address
		w.ask(p, word)
		w.until("the first post of "+p.address, func() bool {
			all, err := w.bot.After(t.Context(), w.bot.mark, 80)
			w.must(err)
			return slices.ContainsFunc(all, func(n masto.Notification) bool {
				return n.Status != nil && strings.Contains(n.Status.Content, "early from") && n.Account.Username == map[bool]string{true: "owner", false: "mallory"}[p == far]
			})
		})
	}
	w.start()
	w.ask(near, "one")
	w.untilGot(near, "answer to one")
	w.ask(far, "two\nlines")
	w.untilGot(far, "answer to two\nlines")
	done("an owner on each server gets an answer, and what came before the first start is no question")

	w.ask(mallory, "stranger")
	w.ask(stranger, "stranger")
	for _, v := range []string{"public", "unlisted", "private"} {
		w.post(near, "open "+v, v)
		w.post(far, "open "+v, v)
	}
	w.ask(near, "names")
	w.ask(far, "names")
	shown := strings.ReplaceAll(names, "https://one.test/@carol", "https://one.test/%40carol")
	w.untilGot(near, "answer to one", shown)
	w.untilGot(far, "answer to two\nlines", shown)
	w.until("8 posts are dropped", func() bool {
		n := 0
		for line := range strings.Lines(w.log.String()) {
			if _, count, ok := strings.Cut(line, "dropped what is no direct post of an owner\" count="); ok {
				var one int
				_, _ = fmt.Sscan(count, &one)
				n += one
			}
		}
		return n == 8
	})
	for _, p := range []*person{mallory, stranger, carol} {
		if got := w.got(p); len(got) > 0 {
			t.Errorf("%s got %q", p.address, got)
		}
	}
	if got := w.asked(); len(got) != 4 {
		t.Errorf("the bot has %q", got)
	}
	done("strangers, open posts and names in an answer reach nobody")

	near.mark, err = near.Newest(t.Context(), 80)
	w.must(err)
	far.mark, err = far.Newest(t.Context(), 80)
	w.must(err)
	long := answerTo("long 12000")
	w.ask(far, "long 12000")
	w.until("3 parts", func() bool { return len(w.got(far)) == 3 })
	var whole []string
	for i, part := range w.got(far) {
		words, ok := strings.CutPrefix(part, fmt.Sprintf("(%d/3)\n", i+1))
		if !ok {
			t.Errorf("part %d is %.40q", i+1, part)
		}
		whole = append(whole, words)
	}
	if strings.Join(whole, " ") != long {
		t.Error("the long answer is not the same")
	}
	done("a long answer comes in 3 parts to the other server")

	w.hold(true)
	w.ask(near, "three")
	w.until("the bot has it", func() bool { return len(w.asked()) == 6 })
	w.kill()
	w.ask(near, "four")
	w.ask(near, "five")
	w.until("all are there", func() bool {
		all, err := w.bot.After(t.Context(), w.bot.mark, 80)
		w.must(err)
		return slices.ContainsFunc(all, func(n masto.Notification) bool { return n.Status != nil && strings.Contains(n.Status.Content, "five") })
	})
	w.start()
	w.hold(false)
	w.untilGot(near, "answer to three", "answer to four", "answer to five")
	done("a kill with an open question, and two posts from while the bridge was away")

	w.hold(true)
	asked := w.ask(near, "six")
	w.until("the bot has it", func() bool { return len(w.asked()) == 9 })
	w.network.down.Lock()
	w.hold(false)
	w.untilGot(near, "answer to three", "answer to four", "answer to five", "answer to six")
	w.network.cut()
	w.network.down.Unlock()
	w.until("the look", func() bool { return strings.Contains(w.log.String(), "the post is there, so it is not sent again") })
	w.ask(near, "seven")
	w.untilGot(near, "answer to three", "answer to four", "answer to five", "answer to six", "answer to seven")
	under, err := near.Replies(t.Context(), asked.ID)
	if w.must(err); len(under) != 1 {
		t.Errorf("%d answers under the post", len(under))
	}
	done("the connection ends after the server took a post, and it is not sent again")

	status, err := exec.Command(w.program, "status", "-config", w.config).CombinedOutput() // #nosec G204 -- the program of this test
	if w.must(err); !strings.Contains(string(status), "server: answers since") || !strings.Contains(string(status), "0 waiting, 0 with the bot. answers not sent yet: 0") {
		t.Errorf("the status is %s", status)
	}
	w.must(w.grant.Revoke(t.Context()))
	ended := make(chan error, 1)
	go func() { ended <- w.process.Wait() }()
	select {
	case err = <-ended:
	case <-time.After(30 * time.Second):
		t.Fatalf("the bridge goes on with no token\n%s", w.log)
	}
	if err == nil || !strings.Contains(w.log.String(), "the server does not accept the token") {
		t.Errorf("the end is %v\n%s", err, w.log)
	}
	done("a revoked token stops the bridge")

	state, err := os.ReadFile(filepath.Join(w.dir, "state.json"))
	w.must(err)
	if w.lab.Told(w.log.String()+string(state)+string(status)) || strings.Contains(w.log.String(), "answer to") || strings.Contains(w.log.String(), "mallory") {
		t.Error("the log or the state says too much")
	}
}
