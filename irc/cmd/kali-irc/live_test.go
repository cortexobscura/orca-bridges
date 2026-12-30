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
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/irc/internal/bridge"
	"github.com/cortexobscura/orca-bridges/irc/internal/lab"
	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
	"github.com/cortexobscura/orca-bridges/irc/internal/split"
)

// The test binary is also the orca program of the bridge.
func TestMain(m *testing.M) {
	if dir := os.Getenv("KALI_IRC_LIVE_ORCA"); dir != "" {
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

// answerTo gives a text of so many characters for "long <n>".
func answerTo(text string) string {
	var n int
	if _, err := fmt.Sscanf(strings.TrimPrefix(text, "kali: "), "long %d", &n); err != nil {
		return "answer to " + text
	}
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "word%d ", i)
	}
	return b.String()[:n-1] + "."
}

// A proxy is the network between the bridge and the server. It can hold back what one
// side sends, and it can end.
type proxy struct {
	listen net.Listener
	server string
	up     sync.RWMutex // Locked, nothing of the bridge arrives.
	down   sync.RWMutex // Locked, nothing of the server arrives.
	mu     sync.Mutex
	shut   bool
	open   []net.Conn
}

func newProxy(t *testing.T, server string) *proxy {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{listen: l, server: server}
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
			} else {
				p.open = append(p.open, a, b)
				go p.copy(b, a, &p.up)
				go p.copy(a, b, &p.down)
			}
			p.mu.Unlock()
		}
	}()
	return p
}

func (p *proxy) copy(to, from net.Conn, gate *sync.RWMutex) {
	defer func() { _ = to.Close(); _ = from.Close() }()
	b := make([]byte, 32<<10)
	for {
		n, err := from.Read(b)
		gate.RLock()
		_, bad := to.Write(b[:n])
		gate.RUnlock()
		if err != nil || bad != nil {
			return
		}
	}
}

// cut ends all connections. What was held back is lost.
func (p *proxy) cut(shut bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.shut = shut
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

// world is one server, one bridge and its owner alice.
type world struct {
	*testing.T
	lab     *lab.Lab
	server  *lab.Server
	network *proxy
	alice   *lab.Client
	dir     string
	config  string
	log     *output
	process *exec.Cmd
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

// newWorld makes the server and the accounts, and does not start the bridge.
func newWorld(t *testing.T, ergo, program string, settings ...string) *world {
	t.Helper()
	w := &world{T: t, dir: t.TempDir(), log: &output{}}
	w.lab = lab.New(t.Context(), ergo, w.dir)
	// The lab ends its servers after the function that it runs.
	begun, end, ended := make(chan error, 1), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		_ = w.lab.Run(func() error { begun <- nil; <-end; return nil })
	}()
	<-begun
	t.Cleanup(func() { w.kill(); close(end); <-ended })
	var err error
	w.server, err = w.lab.Start(t.Context(), settings...)
	w.must(err)
	w.network = newProxy(t, w.server.Address)
	bot, err := w.lab.Register(w.server, "kali")
	w.must(err)
	w.must(bot.Leave(t.Context()))
	w.alice, err = w.lab.Register(w.server, "alice")
	w.must(err)
	self, err := os.Executable()
	w.must(err)
	w.must(os.Mkdir(filepath.Join(w.dir, "orca"), 0o700))
	b, err := json.Marshal(map[string]any{
		"server": w.network.listen.Addr().String(), "certificate_file": w.server.Certificate(), "account": "kali", "owner_accounts": []string{"alice"},
		"password_file": w.write("password", lab.Password+"\n", 0o600), "bot_id": botID, "mailbox_workspace": w.dir, "state_file": filepath.Join(w.dir, "state.json"),
		"orca_bin": w.write("orca.sh", fmt.Sprintf("#!/bin/sh\nGORACE=atexit_sleep_ms=0 KALI_IRC_LIVE_ORCA='%s/orca' exec '%s' \"$@\"\n", w.dir, self), 0o700),
	})
	w.must(err)
	w.config = w.write("config.json", string(b), 0o600)
	w.process = exec.Command(program) // only its path is used
	return w
}

// start runs the bridge, and waits until it has read the history.
func (w *world) start() {
	w.Helper()
	w.run()
	n := strings.Count(w.log.String(), "the history was read")
	w.until("the bridge is ready", func() bool { return strings.Count(w.log.String(), "the history was read") > n })
}

func (w *world) run() {
	w.Helper()
	cmd := exec.Command(w.process.Path, "-config", w.config, "-v")
	cmd.Stdout, cmd.Stderr = w.log, w.log
	w.must(cmd.Start())
	w.process = cmd
}

// kill ends the bridge at once, as a crash does.
func (w *world) kill() { w.end(syscall.SIGKILL) }

func (w *world) end(how syscall.Signal) {
	if w.process != nil && w.process.Process != nil && w.process.ProcessState == nil {
		_ = w.process.Process.Signal(how)
		_ = w.process.Wait()
	}
}

func (w *world) until(what string, ok func() bool) {
	w.Helper()
	for end := time.Now().Add(40 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			w.Fatalf("this did not happen: %s\nthe bot has %q\nalice has %q\nthe log:\n%s", what, w.asked(), w.answers(), w.log)
		}
	}
}

func (w *world) untilLog(text string) {
	w.Helper()
	w.until("the log has "+text, func() bool { return strings.Contains(w.log.String(), text) })
}

func (w *world) asked() []string { return questions(filepath.Join(w.dir, "orca")) }

func (w *world) answers() (all []string) {
	for _, m := range w.alice.Inbox() {
		if m.Nick != "kali" || !mail.Same(m.Account, "kali") {
			w.Errorf("a message of somebody else: %v", m)
		}
		all = append(all, m.Text)
	}
	return all
}

// hold keeps the answers of the bot back.
func (w *world) hold(on bool) {
	w.Helper()
	if on {
		w.write("orca/hold", "", 0o600)
	} else {
		w.must(os.Remove(filepath.Join(w.dir, "orca", "hold")))
	}
}

func (w *world) ask(text string) { w.Helper(); w.must(w.alice.Tell("kali", text)) }

// same waits until the bot has these questions and alice their answers, and then a
// little longer, in case that one comes two times.
func (w *world) same(texts ...string) {
	w.Helper()
	var want []string
	for _, t := range texts {
		want = append(want, answerTo(t))
	}
	w.until("all answers", func() bool { return len(w.answers()) >= len(want) })
	time.Sleep(time.Second)
	if got := w.asked(); !slices.Equal(got, texts) {
		w.Errorf("the bot has %q, and not %q\n%s", got, texts, w.log)
	}
	if got := w.answers(); !slices.Equal(got, want) {
		w.Errorf("alice has %q, and not %q\n%s", got, want, w.log)
	}
}

const (
	onDisk1, onDisk2 = "DATASTORE__SQLITE__ENABLED=true", "HISTORY__PERSISTENT__ENABLED=true"
	noLimit          = "FAKELAG__ENABLED=false"
)

// TestLive runs the built program on a real ergo of this computer. Each part has its
// own server.
func TestLive(t *testing.T) {
	ergo := os.Getenv("KALI_IRC_ERGO")
	if ergo == "" {
		t.Skip("KALI_IRC_ERGO has no path of an ergo")
	}
	program := filepath.Join(t.TempDir(), "kali-irc")
	if text, err := exec.Command("go", "build", "-race", "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	for name, part := range map[string]struct {
		settings []string
		run      func(w *world)
	}{
		"who counts": {[]string{"ACCOUNTS__NICK_RESERVATION__FORCE_NICK_EQUALS_ACCOUNT=false", "ACCOUNTS__NICK_RESERVATION__ENABLED=false", noLimit}, whoCounts},
		// the default speed limit, as for a real bot
		"4000 characters":                        {nil, func(w *world) { long(w, 4000) }},
		"12000 characters":                       {nil, func(w *world) { long(w, 12000) }},
		"away and back":                          {[]string{noLimit}, awayAndBack},
		"kill before the answer":                 {[]string{onDisk1, onDisk2}, killBeforeTheAnswer},
		"kill before the echo, one line":         {nil, func(w *world) { killBeforeTheEcho(w, "short", true) }},
		"kill before the echo, many lines":       {nil, func(w *world) { killBeforeTheEcho(w, "long 3000", true) }},
		"kill before the server, many lines":     {nil, func(w *world) { killBeforeTheEcho(w, "long 3000", false) }},
		"the echo is lost, and the kill of ergo": {[]string{onDisk1, onDisk2}, lostEchoAndRestart},
		"restart of ergo with sqlite":            {[]string{onDisk1, onDisk2}, restartOnDisk},
		"restart of ergo with memory":            {nil, restartInMemory},
		"owner away":                             {nil, ownerAway},
		"what stops it":                          {nil, whatStopsIt},
		"a channel":                              {[]string{"ACCOUNTS__NICK_RESERVATION__FORCE_NICK_EQUALS_ACCOUNT=false", "ACCOUNTS__NICK_RESERVATION__ENABLED=false", noLimit}, inAChannel},
		"a channel says no":                      {[]string{noLimit}, channelSaysNo},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			part.run(newWorld(t, ergo, program, part.settings...))
		})
	}
}

// whoCounts has settings where each nick is free. All of it happens two times: live,
// and while the bridge is away.
func whoCounts(w *world) {
	w.start()
	mallory, err := w.lab.Register(w.server, "mallory")
	w.must(err)
	guest, err := w.lab.Join(w.server, "a1ice", lab.Options{})
	w.must(err)
	phone, err := w.lab.Join(w.server, "phone", lab.Options{Account: "alice"})
	w.must(err)
	attack := func(when string) {
		w.must(w.alice.Leave(w.Context()))
		w.must(mallory.SeesGone(w.Context(), "alice"))
		for _, nick := range []string{"alice_", "alice"} {
			_, err := mallory.Ask("NICK", nick)
			w.must(err)
			w.must(mallory.Tell("kali", "bad "+when+" as "+nick))
			w.must(mallory.SendRaw("@account=alice;+account=alice;msgid=x PRIVMSG kali :bad " + when + " forged"))
			w.must(mallory.SendRaw("@account=alice :alice!~u@127.0.0.1 PRIVMSG kali :bad " + when + " forged source"))
			w.must(mallory.TellLines("kali", []split.Piece{{Text: "bad " + when}, {Text: "lines"}}))
		}
		_, err := mallory.Ask("NICK", "mallory")
		w.must(err)
		// the bridge has set +R, so this one is refused by the server
		if answer, err := guest.Say("kali", "bad guest"); err != nil || !strings.Contains(answer, "477") {
			w.Errorf("a guest gets %q, %v", answer, err)
		}
		w.must(phone.Tell("kali", "bad "+when+" with another nick"))
		w.alice, err = w.lab.Join(w.server, "alice", lab.Options{Account: "alice"})
		w.must(err)
	}
	attack("live")
	w.ask("one")
	w.until("the first answer", func() bool { return len(w.answers()) == 1 })
	if n := strings.Count(w.log.String(), "a message is dropped"); n != 9 {
		w.Errorf("%d messages were dropped:\n%s", n, w.log)
	}
	w.kill()
	before := w.alice.Inbox()
	attack("away")
	w.ask("two")
	w.start()
	w.until("the second answer", func() bool { return len(w.answers()) == 1 })
	w.alice.Mu.Lock()
	w.alice.Box = append(before, w.alice.Box...)
	w.alice.Mu.Unlock()
	w.same("one", "two")
	for _, c := range []*lab.Client{mallory, guest, phone} {
		for _, m := range c.Inbox() {
			// the phone is a second session of alice, so it gets a copy.
			if mail.Same(m.Account, "kali") && c != phone {
				w.Errorf("a stranger got %v", m)
			}
		}
	}
	if text := w.log.String(); strings.Contains(text, "bad ") || strings.Contains(text, "mallory") {
		w.Errorf("the log has words of a stranger:\n%s", text)
	}
}

func long(w *world, n int) {
	w.start()
	question := fmt.Sprint("long ", n)
	w.ask(question)
	want := answerTo(question)
	// The parts were cut at spaces, so nothing is between them.
	w.until("all of it", func() bool { return len(strings.Join(w.answers(), "")) >= len(want) })
	time.Sleep(time.Second)
	if got := strings.Join(w.answers(), ""); got != want {
		w.Errorf("%d characters came, and they are not the %d of the bot", len(got), len(want))
	}
	w.Logf("%d messages", len(w.answers()))
}

// awayAndBack loses the network two times, while the owner goes on writing.
func awayAndBack(w *world) {
	w.start()
	var all []string
	say := func(n int) {
		for range n {
			all = append(all, fmt.Sprint("question ", len(all)))
			w.ask(all[len(all)-1])
		}
	}
	say(3)
	for range 2 {
		w.network.cut(true)
		say(26) // two pages together
		w.network.cut(false)
		say(3)
	}
	w.same(all...)
}

func killBeforeTheAnswer(w *world) {
	w.start()
	w.hold(true)
	w.ask("one")
	w.ask("two")
	w.untilLog("question sent")
	w.untilLog("message=2")
	w.kill()
	w.ask("three")
	w.start()
	w.kill() // a second time, with the old question open
	w.hold(false)
	w.start()
	w.same("one", "two", "three")
}

// killBeforeTheEcho kills the bridge while an answer is on its way. The server has it,
// or not.
func killBeforeTheEcho(w *world, question string, arrived bool) {
	w.start()
	w.hold(true)
	w.ask(question)
	w.until("the question is with the bot", func() bool { return len(w.asked()) == 1 })
	gate, want := &w.network.up, "so it is sent again"
	if arrived {
		gate, want = &w.network.down, "so it is not sent again"
	}
	gate.Lock()
	w.hold(false)
	w.until("the answer is on its way", func() bool {
		b, _ := os.ReadFile(filepath.Join(w.dir, "state.json")) // #nosec G304 -- the folder of the test
		return strings.Contains(string(b), `"going"`) && (!arrived || len(w.answers()) == 1)
	})
	if !arrived {
		time.Sleep(300 * time.Millisecond)
	}
	w.kill()
	w.network.cut(false)
	gate.Unlock()
	w.start()
	w.untilLog(want)
	w.same(question)
}

// lostEchoAndRestart does not kill the bridge. The connection ends between the send and
// the echo, and so does the server.
func lostEchoAndRestart(w *world) {
	w.start()
	w.hold(true)
	w.ask("long 3000")
	w.until("the question is with the bot", func() bool { return len(w.asked()) == 1 })
	w.network.down.Lock()
	w.hold(false)
	w.until("the answer", func() bool { return len(w.answers()) == 1 })
	before := w.alice.Inbox()
	time.Sleep(time.Second) // for sqlite
	w.must(w.server.Restart(w.Context(), syscall.SIGKILL))
	w.network.cut(false)
	w.network.down.Unlock()
	w.rejoin(before)
	w.untilLog("so it is not sent again")
	w.same("long 3000")
}

// rejoin connects the owner again after a restart of the server.
func (w *world) rejoin(before []mail.Mail) {
	w.Helper()
	var err error
	w.alice, err = w.lab.Join(w.server, "alice", lab.Options{Account: "alice"})
	w.must(err)
	w.alice.Mu.Lock()
	defer w.alice.Mu.Unlock()
	w.alice.Box = append(before, w.alice.Box...)
}

func restartOnDisk(w *world) {
	w.start()
	w.ask("one")
	w.until("the first answer", func() bool { return len(w.answers()) == 1 })
	w.kill()
	w.ask("two")
	before := w.alice.Inbox()
	time.Sleep(time.Second)
	w.must(w.server.Restart(w.Context(), syscall.SIGKILL))
	w.rejoin(before)
	w.start()
	w.ask("three")
	w.same("one", "two", "three")
	w.untilLog("the server started again")
	r, err := bridge.Look(w.settings())
	if err != nil || !r.Online || len(r.Warnings) != 0 {
		w.Errorf("%+v %v", r, err)
	}
}

func (w *world) settings() bridge.Config {
	w.Helper()
	c, err := bridge.LoadConfig(w.config)
	w.must(err)
	return c
}

func restartInMemory(w *world) {
	w.start()
	w.ask("one")
	w.until("the first answer", func() bool { return len(w.answers()) == 1 })
	if r, err := bridge.Look(w.settings()); err != nil || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "only in memory") {
		w.Errorf("%+v %v", r, err)
	}
	w.kill()
	w.ask("lost")
	before := w.alice.Inbox()
	w.must(w.server.Restart(w.Context(), syscall.SIGTERM))
	w.rejoin(before)
	w.start()
	holes := func() (n int) {
		for _, a := range w.answers() {
			if strings.HasPrefix(a, "The server lost a part of its history.") {
				n++
			}
		}
		return n
	}
	w.until("a word about the hole", func() bool { return holes() == 1 })
	w.end(syscall.SIGTERM)
	w.start()
	w.ask("two")
	w.until("the second answer", func() bool { return slices.Contains(w.answers(), "answer to two") })
	if got := w.asked(); holes() != 1 || !slices.Equal(got, []string{"one", "two"}) {
		w.Errorf("%d words about the hole, and the bot has %q", holes(), got)
	}
}

func ownerAway(w *world) {
	w.start()
	guest, err := w.lab.Join(w.server, "guest", lab.Options{})
	w.must(err)
	w.hold(true)
	w.ask("one")
	w.until("the question is with the bot", func() bool { return len(w.asked()) == 1 })
	w.must(w.alice.Leave(w.Context()))
	w.must(guest.SeesGone(w.Context(), "alice"))
	w.hold(false)
	w.untilLog("the owner is away")
	w.kill() // it is still there after a crash
	w.start()
	w.until("the owner is still away", func() bool { return strings.Count(w.log.String(), "the owner is away") == 2 })
	began := time.Now()
	w.rejoin(nil)
	w.until("the answer", func() bool { return len(w.answers()) == 1 })
	if d := time.Since(began); d > 5*time.Second {
		w.Errorf("it took %v", d)
	}
	w.same("one")
}

func whatStopsIt(w *world) {
	w.start()
	// a second copy
	again := func(config string) (string, error) {
		cmd := exec.Command(w.process.Path, "-config", config)
		out := &output{}
		cmd.Stdout, cmd.Stderr = out, out
		w.must(cmd.Start())
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			return out.String(), err
		case <-time.After(8 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			return out.String(), nil
		}
	}
	if text, err := again(w.config); err == nil || !strings.Contains(text, "another bridge uses it") {
		w.Errorf("a second copy: %v %s", err, text)
	}
	w.end(syscall.SIGTERM)
	if code := w.process.ProcessState.ExitCode(); code != 0 {
		w.Errorf("a normal stop has the exit code %d", code)
	}
	b, err := os.ReadFile(w.config)
	w.must(err)
	change := func(name, from, to string) string {
		text := strings.Replace(string(b), from, to, 1)
		if text == string(b) {
			w.Fatal("nothing changed for", name)
		}
		return w.write(name, text, 0o600)
	}
	// a certificate that nobody named. it tries again, and sends no password.
	text, err := again(change("untrusted.json", w.server.Certificate(), w.other()))
	if err != nil || !strings.Contains(text, "is not trusted") || strings.Contains(text, "msg=connected") {
		w.Errorf("another certificate: %v %s", err, text)
	}
	w.write("wrong", "wrong-password-9\n", 0o600)
	text, err = again(change("wrong.json", filepath.Join(w.dir, "password"), filepath.Join(w.dir, "wrong")))
	if err == nil || !strings.Contains(text, "refused the login") || strings.Contains(text, "wrong-password-9") {
		w.Errorf("a wrong password: %v %s", err, text)
	}
	if strings.Contains(w.log.String(), lab.Password) {
		w.Error("the log has the password")
	}
}

// other is a certificate of another server.
func (w *world) other() string {
	w.Helper()
	s, err := w.lab.Start(w.Context())
	w.must(err)
	return s.Certificate()
}

// channels puts these channels into the configuration.
func (w *world) channels(names ...string) {
	w.Helper()
	b, err := os.ReadFile(w.config)
	w.must(err)
	var all map[string]any
	w.must(json.Unmarshal(b, &all))
	all["channels"] = names
	b, err = json.Marshal(all)
	w.must(err)
	w.write("config.json", string(b), 0o600)
}

// enter brings a client into a channel.
func (w *world) enter(c *lab.Client, channel string) {
	w.Helper()
	answer, err := c.Ask("JOIN", channel)
	w.must(err)
	if !strings.Contains(answer, "JOIN "+channel) {
		w.Fatalf("no way into %s: %s", channel, answer)
	}
}

// heard is what the bot said to a target, as this client got it.
func heard(c *lab.Client, to string) (all []string) {
	for _, m := range c.Inbox() {
		if mail.Same(m.Account, "kali") && mail.Same(m.To, to) {
			all = append(all, m.Text)
		}
	}
	return all
}

// logged counts the lines of the log with this text.
func (w *world) logged(text string) int { return strings.Count(w.log.String(), text) }

const inside = "the bot is in a channel"

// inAChannel has settings where each nick is free. alice is an owner, mallory has an
// account and the guest has none. All three are in the channel and see all of it.
func inAChannel(w *world) {
	const room = "#lab"
	w.channels(room)
	w.enter(w.alice, room)
	mallory, err := w.lab.Register(w.server, "mallory")
	w.must(err)
	w.enter(mallory, room)
	guest, err := w.lab.Join(w.server, "guest", lab.Options{})
	w.must(err)
	w.enter(guest, room)
	say := func(c *lab.Client, text string) { w.Helper(); w.must(c.Tell(room, text)) }
	// the answers that all in the channel have, by what mallory sees
	answers := func(n int) []string {
		w.Helper()
		w.until(fmt.Sprint(n, " answers in the channel"), func() bool { return len(heard(mallory, room)) >= n })
		return heard(mallory, room)
	}
	say(w.alice, "kali: badtext from before the bot came")
	w.start()
	w.untilLog(inside)

	say(w.alice, "badtext that is not for the bot")
	say(w.alice, "I told kali: badtext")
	say(mallory, "kali: badtext of mallory")
	say(guest, "kali: badtext of a guest")
	w.must(mallory.SendRaw("@account=alice;+account=alice;msgid=x PRIVMSG " + room + " :kali: badtext forged"))
	w.must(mallory.SendRaw("@account=alice :alice!~u@127.0.0.1 PRIVMSG " + room + " :kali: badtext forged source"))
	_, err = w.alice.Ask("NOTICE", room, "kali: badtext in a notice")
	w.must(err)
	w.must(mallory.TellLines(room, []split.Piece{{Text: "kali: badtext"}, {Text: "lines"}}))
	say(w.alice, "kali: one")
	if got := answers(1); got[0] != "alice: answer to kali: one" {
		w.Errorf("the channel has %q", got)
	}

	// alone, and both at the same time
	w.ask("two")
	w.until("the answer alone", func() bool { return len(heard(w.alice, "alice")) == 1 })
	w.hold(true)
	say(w.alice, "kali: three")
	w.ask("four")
	w.until("the question is with the bot", func() bool { return len(w.asked()) == 3 })
	w.hold(false)
	w.until("the second answer alone", func() bool { return len(heard(w.alice, "alice")) == 2 })
	if got, alone := answers(2), heard(w.alice, "alice"); got[1] != "alice: answer to kali: three" || !slices.Equal(alone, []string{"answer to two", "answer to four"}) {
		w.Errorf("the channel has %q, and alice alone has %q", got, alone)
	}

	// a long answer is cut
	say(w.alice, "kali: long 5000")
	if long := answers(3)[2]; !strings.HasPrefix(long, "alice: word0 word1 ") || !strings.HasSuffix(long, "is cut here.") || len(long) > 2000 || len(long) < 1900 {
		w.Errorf("%d bytes: %q", len(long), long)
	}

	// a kick. the bot comes back, but not at once.
	if answer, err := w.alice.Ask("KICK", room, "kali", "badtext"); err != nil || !strings.Contains(answer, "KICK") {
		w.Fatalf("no kick: %v %s", err, answer)
	}
	kicked := time.Now()
	w.untilLog("the bot was kicked out of a channel")
	say(w.alice, "kali: badtext while the bot was out")
	w.ask("five")
	w.until("an answer alone after the kick", func() bool { return len(heard(w.alice, "alice")) == 3 })
	for w.logged(inside) < 2 {
		if time.Since(kicked) > 100*time.Second {
			w.Fatalf("the bot did not come back\n%s", w.log)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if d := time.Since(kicked); d < 55*time.Second {
		w.Errorf("the bot came back after %v", d)
	}
	say(w.alice, "kali: six")
	answers(4)

	// a new connection, and a new bridge. the bot stayed in the channel on the server.
	w.network.cut(false)
	w.until("the bot is back", func() bool { return w.logged(inside) == 3 })
	say(w.alice, "kali: seven")
	answers(5)
	w.kill()
	say(w.alice, "kali: badtext while the bridge was away")
	w.start()
	w.until("the bot is back", func() bool { return w.logged(inside) == 4 })
	say(w.alice, "kali: eight")
	answers(6)

	// the nick of the owner, with another account or with none, and the owner with
	// another nick
	w.must(w.alice.Leave(w.Context()))
	w.must(mallory.SeesGone(w.Context(), "alice"))
	_, err = mallory.Ask("NICK", "alice")
	w.must(err)
	say(mallory, "kali: badtext as alice")
	_, err = mallory.Ask("NICK", "mallory")
	w.must(err)
	_, err = guest.Ask("NICK", "alice")
	w.must(err)
	say(guest, "kali: badtext as alice with no account")
	_, err = guest.Ask("NICK", "guest")
	w.must(err)
	phone, err := w.lab.Join(w.server, "phone", lab.Options{Account: "alice"})
	w.must(err)
	w.enter(phone, room)
	say(phone, "kali: badtext with another nick")
	w.alice, err = w.lab.Join(w.server, "alice", lab.Options{Account: "alice"})
	w.must(err)
	w.enter(w.alice, room)
	say(w.alice, "kali: nine")
	answers(7)
	time.Sleep(time.Second) // in case that one more comes

	want := []string{"kali: one", "two", "kali: three", "four", "kali: long 5000", "five", "kali: six", "kali: seven", "kali: eight", "kali: nine"}
	if got := w.asked(); !slices.Equal(got, want) {
		w.Errorf("the bot has %q, and not %q", got, want)
	}
	if got := heard(mallory, room); len(got) != 7 || got[6] != "alice: answer to kali: nine" {
		w.Errorf("the channel has %q", got)
	}
	for _, c := range []*lab.Client{mallory, guest, phone} {
		for _, m := range c.Inbox() {
			// the phone is a second session of alice, so it gets her copies.
			if mail.Same(m.Account, "kali") && !mail.Same(m.To, room) && c != phone {
				w.Errorf("a stranger got %v", m)
			}
		}
	}
	for _, text := range heard(mallory, room) {
		if strings.Contains(text, "answer to two") || strings.Contains(text, "answer to four") || strings.Contains(text, "answer to five") {
			w.Errorf("the channel has an answer for alice alone: %q", text)
		}
	}
	b, err := os.ReadFile(filepath.Join(w.dir, "state.json")) // #nosec G304 -- the folder of the test
	w.must(err)
	if text := w.log.String() + string(b); strings.Contains(text, "badtext") || strings.Contains(text, "mallory") || strings.Contains(text, "guest") {
		w.Errorf("the log or the state has words of the channel:\n%s", text)
	}
}

// channelSaysNo has two channels that do not let the bot in, and one that does.
func channelSaysNo(w *world) {
	w.channels("#lab", "#closed", "#open")
	w.enter(w.alice, "#lab")
	w.enter(w.alice, "#closed")
	for _, mode := range [][]string{{"#lab", "+b", "kali!*@*"}, {"#closed", "+i"}} {
		if answer, err := w.alice.Ask("MODE", mode...); err != nil || !strings.Contains(answer, "MODE") {
			w.Fatalf("no mode %q: %v %s", mode, err, answer)
		}
	}
	w.start()
	w.until("two joins that failed", func() bool { return w.logged("a channel was not joined") == 2 })
	w.untilLog(inside)
	for _, want := range []string{`why="the bot is banned from the channel" code=474`, `why="the channel is only for invited people" code=473`, inside + `" channel=#open`} {
		if !strings.Contains(w.log.String(), want) {
			w.Errorf("the log has no %s:\n%s", want, w.log)
		}
	}
	// the direct messages go on, and a new connection does not ask the two again
	w.ask("one")
	w.until("the first answer", func() bool { return len(w.answers()) == 1 })
	w.network.cut(false)
	w.until("a new connection", func() bool { return w.logged("msg=connected") == 2 })
	w.ask("two")
	w.same("one", "two")
	time.Sleep(2 * time.Second)
	if n := w.logged("a channel was not joined"); n != 2 {
		w.Errorf("%d joins failed:\n%s", n, w.log)
	}
	// the bot is always-on, so it is still in a channel that the configuration has no more
	w.end(syscall.SIGTERM)
	w.channels("#lab")
	w.enter(w.alice, "#open") // only who is in a channel sees all who are
	names := func() string {
		answer, err := w.alice.Ask("NAMES", "#open")
		w.must(err)
		return answer
	}
	if !strings.Contains(names(), "kali") {
		w.Errorf("the bot did not stay in the channel: %s", names())
	}
	w.start()
	w.untilLog("the bot left a channel that the configuration does not have")
	if strings.Contains(names(), "kali") {
		w.Errorf("the bot is still in the channel: %s", names())
	}
}
