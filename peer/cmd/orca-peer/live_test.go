//go:build live

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
)

// These tests use real accounts over their relay, and the built program with only its own
// commands. ORCA_PEER_LIVE is a folder with a/ and b/, the data folders of the two
// programs, and person-a/, person-b/ and guest/, the accounts folders of three people. It
// has private keys, so it must be outside of a repository. TestLivePaste
// and TestLivePair come first.
//
// All of them send 9 own orders of a. The limit is 10 a day, also after a new pairing, so for a
// second run on the same day, move both state.json away before the first test.
//
// A person here is a second core and no app. They run on macos, because of script.

const waitLive = 90 * time.Second

type live struct {
	t      *testing.T
	dir    string
	bin    string
	core   string
	shared struct {
		Group map[string]uint32 `json:"group"`
		Guest uint32            `json:"guest"`
	}
}

func openLive(t *testing.T) *live {
	t.Helper()
	l := &live{t: t, dir: os.Getenv("ORCA_PEER_LIVE")}
	if l.dir == "" {
		t.Fatal("ORCA_PEER_LIVE does not name the folder")
	}
	syscall.Umask(0o077)
	l.bin = filepath.Join(t.TempDir(), "orca-peer")
	if out, err := exec.Command("go", "build", "-o", l.bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	coreDir := filepath.Join(l.dir, "core")
	var err error
	if err = os.MkdirAll(coreDir, 0o700); err == nil {
		l.core, err = deltachat.Fetch(t.Context(), coreDir)
	}
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(l.dir, "live.json")); err == nil {
		if err := json.Unmarshal(raw, &l.shared); err != nil {
			t.Fatal(err)
		}
	}
	if l.shared.Group == nil {
		l.shared.Group = map[string]uint32{}
	}
	return l
}

func (l *live) save() {
	raw, _ := json.Marshal(l.shared)
	if err := os.WriteFile(filepath.Join(l.dir, "live.json"), raw, 0o600); err != nil {
		l.t.Fatal(err)
	}
}

func (l *live) check(err error) {
	l.t.Helper()
	if err != nil {
		l.t.Fatal(err)
	}
}

// person is somebody with an app.
type person struct {
	*deltachat.Client
	l       *live
	name    string
	account uint32
	mu      sync.Mutex
	seen    map[uint32]bool // chats with a change
}

func (l *live) person(name string) *person {
	l.t.Helper()
	c, err := deltachat.Start(l.core, filepath.Join(l.dir, name))
	l.check(err)
	l.t.Cleanup(c.Stop)
	ids, err := c.AccountIDs(l.t.Context())
	l.check(err)
	p := &person{Client: c, l: l, name: name, account: ids[0], seen: map[uint32]bool{}}
	idle := make(chan struct{})
	go func() {
		ready := sync.OnceFunc(func() { close(idle) })
		for {
			events, err := c.Events(context.Background(), p.account)
			if err != nil {
				return
			}
			for _, e := range events {
				if e.Kind == deltachat.ImapInboxIdle {
					ready()
				}
				p.mu.Lock()
				p.seen[e.ChatID] = true
				p.mu.Unlock()
			}
		}
	}()
	l.check(c.StartIO(l.t.Context(), p.account))
	select {
	case <-idle:
	case <-time.After(waitLive):
		l.t.Fatal(name, "has no connection")
	}
	return p
}

func (l *live) until(what string, look func() bool) {
	l.t.Helper()
	for begin := time.Now(); !look(); time.Sleep(300 * time.Millisecond) {
		if time.Since(begin) > waitLive {
			l.t.Fatal("waiting for ", what)
		}
	}
}

// findGroup finds the new group of four, and accepts it as a person must in the app.
func (p *person) findGroup(old uint32) {
	p.l.t.Helper()
	p.l.until("the group of "+p.name, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		for chat := range p.seen {
			if members, err := p.Members(p.l.t.Context(), p.account, chat); err == nil && len(members) == 4 && chat != old {
				p.l.shared.Group[p.name] = chat
				return true
			}
		}
		return false
	})
	p.l.check(p.Accept(p.l.t.Context(), p.account, p.l.shared.Group[p.name]))
}

// texts counts the texts of the group that begin with one, for a person.
func (p *person) texts(begin string) (n int) {
	p.l.t.Helper()
	ids, err := p.MessageIDs(p.l.t.Context(), p.account, p.l.shared.Group[p.name])
	p.l.check(err)
	for _, id := range ids {
		if m, err := p.Message(p.l.t.Context(), p.account, id); err == nil && strings.HasPrefix(m.Text, begin) {
			n++
		}
	}
	return n
}

// raw makes calls that the client does not have, with a core of its own.
func (l *live) raw(name string, online bool, method string, params ...any) {
	l.t.Helper()
	cmd := exec.Command(l.core)
	cmd.Env = []string{"DC_ACCOUNTS_PATH=" + filepath.Join(l.dir, name)}
	in, err := cmd.StdinPipe()
	l.check(err)
	out, err := cmd.StdoutPipe()
	l.check(err)
	l.check(cmd.Start())
	answers := bufio.NewReader(out)
	call := func(id int, method string, params []any) {
		line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		_, err := in.Write(append(line, '\n'))
		l.check(err)
		answer, err := answers.ReadString('\n')
		if err != nil || strings.Contains(answer, `"error"`) {
			l.t.Fatalf("%s: %v, %s", method, err, answer)
		}
	}
	if online {
		call(1, "start_io", params[:1])
	}
	call(2, method, params)
	time.Sleep(5 * time.Second) // it goes out
	l.check(in.Close())
	_ = cmd.Wait()
}

// program is orca-peer in a terminal of its own.
type program struct {
	l       *live
	name    string
	cmd     *exec.Cmd
	in      io.WriteCloser
	pidFile string
	mu      sync.Mutex
	out     string
	done    chan error
}

func (l *live) start(name string, args ...string) *program {
	l.t.Helper()
	p := &program{l: l, name: name, pidFile: filepath.Join(l.t.TempDir(), "pid"), done: make(chan error, 1)}
	words := append([]string{args[0], "-dir", filepath.Join(l.dir, name)}, args[1:]...)
	p.cmd = exec.Command("script", append([]string{"-q", "/dev/null", "sh", "-c", `echo $$ > "$0"; exec "$@"`, p.pidFile, l.bin}, words...)...)
	var err error
	p.in, err = p.cmd.StdinPipe()
	l.check(err)
	out, err := p.cmd.StdoutPipe()
	l.check(err)
	l.check(p.cmd.Start())
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := out.Read(buf)
			p.mu.Lock()
			p.out += string(buf[:n])
			p.mu.Unlock()
			if err != nil {
				p.done <- p.cmd.Wait()
				return
			}
		}
	}()
	l.t.Cleanup(p.kill)
	return p
}

func (p *program) text() string { p.mu.Lock(); defer p.mu.Unlock(); return p.out }

// find waits for a text, and returns its first group. The error has no output, because
// that has links.
func (p *program) find(pattern string) string {
	p.l.t.Helper()
	form := regexp.MustCompile(pattern)
	var found []string
	p.l.until(p.name+" to say "+pattern, func() bool { found = form.FindStringSubmatch(p.text()); return found != nil })
	return found[len(found)-1]
}

func (p *program) write(line string) {
	p.l.t.Helper()
	time.Sleep(200 * time.Millisecond) // a person is not faster
	_, err := io.WriteString(p.in, line+"\n")
	p.l.check(err)
}

// confirm writes the group of the code that is asked for, as the other owner reads it out.
func (p *program) confirm(code string) {
	p.l.t.Helper()
	number, err := strconv.Atoi(p.find(`write group ([1-6]) of the 6,`))
	p.l.check(err)
	p.find("when it is not, write no: ")
	p.write(strings.Fields(code)[number-1])
	p.find("paired. next")
	p.end()
}

// kill is a SIGKILL to the program itself.
func (p *program) kill() {
	raw, err := os.ReadFile(p.pidFile)
	if err != nil {
		return
	}
	if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 1 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	p.end()
	_ = os.Remove(p.pidFile)
}

// end waits until it has ended.
func (p *program) end() {
	p.l.t.Helper()
	select {
	case err := <-p.done:
		p.done <- err
	case <-time.After(waitLive):
		p.l.t.Error(p.name, "does not end")
	}
}

// call runs a command that needs no terminal.
func (l *live) call(name string, args ...string) (string, error) {
	out, err := exec.Command(l.bin, append([]string{args[0], "-dir", filepath.Join(l.dir, name)}, args[1:]...)...).CombinedOutput()
	return string(out), err
}

// ask orders release notes, and returns what looks for the answer.
func (l *live) ask(name string) func() bool {
	l.t.Helper()
	out, err := l.call(name, "ask", "release-notes", "cli/cli")
	if err != nil {
		l.t.Fatalf("%v: %s", err, out)
	}
	path := regexp.MustCompile(`\S+\.json`).FindString(out)
	id := strings.TrimSuffix(filepath.Base(path), ".json")
	return func() bool {
		if l.logged(name, `"over the own limit" id=`+id) > 0 {
			l.t.Fatal("the own limit of the day is used up. see the top of this file")
		}
		raw, err := os.ReadFile(path)
		return err == nil && strings.Contains(string(raw), `"status":"done"`) && strings.Contains(string(raw), "cli/cli v")
	}
}

func (l *live) logged(name, text string) int {
	raw, err := os.ReadFile(filepath.Join(l.dir, name, "log", "orca-peer.log"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		l.t.Fatal(err)
	}
	return strings.Count(string(raw), text)
}

const (
	groupLink = `invite link of the group:\s+(https://\S+)`
	codeLine  = `(\d{5}(?: \d{5}){5})`
)

// begin forgets the pairing that is there, and begins a new one.
func (l *live) begin(name string, args ...string) *program {
	l.t.Helper()
	p := l.start(name, append([]string{"pair", "-new"}, args...)...)
	if strings.HasPrefix(p.find(`(this forgets the peer|connecting to the relay)`), "this") {
		p.write("yes")
	}
	return p
}

// TestLivePaste: the owner copies a whole message with the link in it, and the lines under
// the link confirm nothing, also the last one with no line end. A yes after the code does
// not either.
func TestLivePaste(t *testing.T) {
	l := openLive(t)
	people := []*person{l.person("person-a"), l.person("person-b")}
	a := l.begin("a")
	link := a.find(groupLink)
	b := l.begin("b", "-join")
	b.find("paste the invite link")
	_, err := io.WriteString(b.in, link+"\nyes\nyes\nyes\n\n999")
	l.check(err)
	code := b.find(codeLine)
	b.find("when it is not, write no: ")
	time.Sleep(5 * time.Second)
	if strings.Contains(b.text(), "paired. next") || strings.Contains(b.text(), "nothing was changed") {
		t.Fatal("a line under the link was an answer to the question about the code")
	}
	b.confirm(code)
	a.find("when it is not, write no: ")
	a.write("yes")
	a.find("not this group of the code")
	a.end()
	if out, err := l.call("a", "ask", "release-notes", "cli/cli"); err == nil || !strings.Contains(out, "not paired") {
		t.Errorf("a yes was enough: %v, %s", err, out)
	}
	a = l.start("a", "pair")
	if a.find(codeLine) != code {
		t.Fatal("the codes are not the same")
	}
	a.confirm(code)
	for _, p := range people {
		p.findGroup(l.shared.Group[p.name])
	}
	l.save()
}

// TestLivePair pairs two bots with the commands of the README, with four kills on the way.
func TestLivePair(t *testing.T) {
	l := openLive(t)
	begin := time.Now()
	step := func(text string) { t.Logf("%3.0f s: %s", time.Since(begin).Seconds(), text) }
	people := map[string]*person{"a": l.person("person-a"), "b": l.person("person-b")}
	step("two people are online")
	for _, name := range []string{"a", "b"} {
		p := l.start(name, "setup")
		if again := p.find(`(the bot knows you already|code: [A-Z2-7]{8})`); strings.HasPrefix(again, "code") {
			link := p.find(`invite link of your bot:\s+(https://\S+)`)
			chat, err := people[name].Join(t.Context(), people[name].account, link)
			l.check(err)
			l.until("the handshake", func() bool {
				_, err := people[name].Send(t.Context(), people[name].account, chat, strings.TrimPrefix(again, "code: "), 0)
				return err == nil
			})
			p.find("the bot knows you now")
		}
		p.end()
		l.check(os.WriteFile(filepath.Join(l.dir, name, "jobs.json"), []byte(`{"jobs":{"release-notes":{"repos":["cli/cli"],"a_day":50}}}`), 0o600))
	}
	step("both bots know their owner")

	a := l.begin("a")
	first := a.find(groupLink)
	a.kill()
	step("a was killed while it showed the link")
	a = l.start("a", "pair")
	link := a.find(groupLink)

	b := l.begin("b", "-join")
	b.find("paste the invite link")
	b.write(link)
	b.find("paste the invite link[^\n]*https") // the echo
	time.Sleep(700 * time.Millisecond)
	b.kill()
	step("b was killed while it joined")
	b = l.start("b", "pair", "-join")
	if strings.HasPrefix(b.find(`(paste the invite link|the bot is in the group)`), "paste") {
		b.write(link)
	}
	a.find("a bot joined with the link")
	a.kill()
	step("a was killed after the join")
	a = l.start("a", "pair")
	one := a.find(codeLine)
	if two := b.find(codeLine); one != two {
		t.Fatal("the codes are not the same")
	}
	step("both show the same code")
	b.kill()
	b = l.start("b", "pair", "-join")
	if two := b.find(codeLine); one != two {
		t.Fatal("the code is another one after a kill")
	}
	for _, name := range []string{"a", "b"} {
		if out, err := l.call(name, "ask", "release-notes", "cli/cli"); err == nil || !strings.Contains(out, "not paired") {
			t.Errorf("ask before the yes: %v, %s", err, out)
		}
	}
	a.confirm(one)
	b.confirm(one)
	step("both confirmed it")
	for _, p := range people {
		p.findGroup(l.shared.Group[p.name])
	}

	// The links do not work any more.
	guest := l.person("guest")
	var chats []uint32
	for _, old := range []string{first, link} {
		chat, err := guest.Join(t.Context(), guest.account, old)
		l.check(err)
		chats = append(chats, chat)
	}
	run := l.start("a", "run") // only a bot that is online could let somebody in
	time.Sleep(15 * time.Second)
	for _, chat := range chats {
		if members, err := guest.Members(t.Context(), guest.account, chat); err != nil || slices.Contains(members, deltachat.SelfID) {
			t.Errorf("a guest came in with an old link: %d, %v", members, err)
		}
	}
	run.kill()
	step("a guest could not join with the old links")
	l.save()
}

// workers starts both programs.
func (l *live) workers() (a, b *program) {
	a, b = l.start("a", "run"), l.start("b", "run")
	a.find("msg=connected")
	b.find("msg=connected")
	return a, b
}

// TestLiveJobs: an order in both directions, one with a kill in the job, and one while the
// other side is off.
func TestLiveJobs(t *testing.T) {
	l := openLive(t)
	p := l.person("person-b")
	orders, answers := p.texts("order "), p.texts("answer ")
	a, b := l.workers()
	one, two := l.ask("a"), l.ask("b")
	l.until("an answer for a", one)
	l.until("an answer for b", two)

	runs := l.logged("b", "msg=run ")
	three := l.ask("a")
	for begin := time.Now(); l.logged("b", "msg=run ") == runs; time.Sleep(time.Millisecond) {
		if time.Since(begin) > waitLive {
			t.Fatal("no job began")
		}
	}
	b.kill()
	if three() {
		t.Error("the kill came too late")
	}
	four := l.ask("a")
	time.Sleep(10 * time.Second)
	if four() {
		t.Error("an answer of a program that is off")
	}
	b = l.start("b", "run")
	l.until("an answer after a kill in the job", three)
	l.until("an answer for an order while b was off", four)
	if l.logged("b", "try=2") == 0 {
		t.Error("the job did not run again")
	}
	time.Sleep(5 * time.Second) // a second copy would come
	orders, answers = p.texts("order ")-orders, p.texts("answer ")-answers
	if orders != 4 || answers != 4 {
		t.Errorf("a person sees %d orders and %d answers, and not 4 of each", orders, answers)
	}
	a.kill()
	b.kill()
}

// allow waits until both are stopped and know of all changes, and says yes.
func (l *live) allow(stops map[string]int) {
	l.t.Helper()
	time.Sleep(8 * time.Second)
	for _, name := range []string{"a", "b"} {
		l.until("a stop of "+name, func() bool { return l.logged(name, "msg=stopped") > stops[name] })
		out, _ := l.call(name, "status")
		stop := regexp.MustCompile(`orca-peer allow .* (\S+)`).FindStringSubmatch(out)
		if stop == nil {
			l.t.Fatalf("no stop in the status of %s: %s", name, out)
		}
		if out, err := l.call(name, "allow", stop[1]); err != nil {
			l.t.Fatalf("%v: %s", err, out)
		}
	}
}

// TestLiveGuest: a guest who was there for a moment, and whose notes were deleted for
// everyone while b was off, stops both. So does one who stays.
func TestLiveGuest(t *testing.T) {
	l := openLive(t)
	host := l.person("person-a")
	group := l.shared.Group[host.name]
	if l.shared.Guest == 0 {
		chat, err := host.Join(t.Context(), host.account, func() string {
			g := l.person("guest")
			link, err := g.InviteLink(t.Context(), g.account)
			l.check(err)
			return link
		}())
		l.check(err)
		time.Sleep(10 * time.Second)
		with, err := host.Members(t.Context(), host.account, chat)
		l.check(err)
		l.shared.Guest = with[0]
		l.save()
	}
	stops := map[string]int{"a": l.logged("a", "msg=stopped"), "b": l.logged("b", "msg=stopped")}
	const former = `why="somebody was in the group for some time"`
	old := l.logged("b", former)

	a := l.start("a", "run")
	a.find("msg=connected")
	before, err := host.MessageIDs(t.Context(), host.account, group)
	l.check(err)
	l.check(host.AddMember(t.Context(), host.account, group, l.shared.Guest))
	l.check(host.RemoveMember(t.Context(), host.account, group, l.shared.Guest))
	time.Sleep(3 * time.Second)
	after, err := host.MessageIDs(t.Context(), host.account, group)
	l.check(err)
	notes := slices.DeleteFunc(after, func(id uint32) bool { return slices.Contains(before, id) })
	host.Stop()
	if len(notes) != 2 {
		t.Fatalf("%d notes", len(notes))
	}
	l.raw(host.name, true, "delete_messages_for_all", host.account, notes)
	b := l.start("b", "run")
	b.find("msg=connected")
	one, two := l.ask("a"), l.ask("b")
	l.allow(stops)
	reason := l.logged("b", former) - old
	t.Logf("b saw no note, only the former member: %d", reason)
	if reason == 0 {
		t.Error("b did not stop for the former member")
	}
	l.until("an answer for a", one)
	l.until("an answer for b", two)

	host = l.person("person-a")
	stops = map[string]int{"a": l.logged("a", "msg=stopped"), "b": l.logged("b", "msg=stopped")}
	l.check(host.AddMember(t.Context(), host.account, group, l.shared.Guest))
	l.until("both to stop", func() bool {
		return l.logged("a", "msg=stopped") > stops["a"] && l.logged("b", "msg=stopped") > stops["b"]
	})
	sent := host.texts("order ") + host.texts("answer ")
	one, two = l.ask("a"), l.ask("b")
	time.Sleep(10 * time.Second)
	if now := host.texts("order ") + host.texts("answer "); now != sent || one() || two() {
		t.Error("something went out with a guest in the group")
	}
	l.check(host.RemoveMember(t.Context(), host.account, group, l.shared.Guest))
	l.allow(stops)
	l.until("an answer for a", one)
	l.until("an answer for b", two)
	a.kill()
	b.kill()
}

// TestLiveBlock: a block ends the running program, and the way back is the code.
func TestLiveBlock(t *testing.T) {
	l := openLive(t)
	a, b := l.workers()
	begin := time.Now()
	if out, err := l.call("b", "block"); err != nil || !strings.Contains(out, "blocked.") {
		t.Fatalf("%v: %s", err, out)
	}
	t.Logf("the block took %s", time.Since(begin).Round(time.Millisecond))
	b.end()
	during := l.ask("a")
	for _, args := range [][]string{{"run"}, {"ask", "release-notes", "cli/cli"}} {
		if out, err := l.call("b", args...); err == nil || !strings.Contains(out, "blocked") {
			t.Errorf("%s: %v, %s", args[0], err, out)
		}
	}
	time.Sleep(5 * time.Second)
	b = l.start("b", "pair")
	code := b.find(codeLine)
	if out, _ := l.call("a", "status"); !strings.Contains(out, code) {
		t.Error("a has another code")
	}
	b.confirm(code)
	b = l.start("b", "run")
	b.find("msg=connected")
	one, two := l.ask("a"), l.ask("b")
	l.until("an answer for a", one)
	l.until("an answer for b", two)
	if during() {
		t.Error("an order from the time of the block was done")
	}
	a.kill()
	b.kill()
}

// TestLiveLong: a message of 17 MB, which core takes and the client refuses, is one stop
// for each bot while they run. After a block it does not close the way back.
func TestLiveLong(t *testing.T) {
	l := openLive(t)
	p := l.person("person-a")
	long := func() {
		_, err := p.Send(t.Context(), p.account, l.shared.Group[p.name], strings.Repeat("a", 17<<20), 0)
		l.check(err)
	}
	count := func(text string) map[string]int {
		return map[string]int{"a": l.logged("a", text), "b": l.logged("b", text)}
	}
	stops, again := count("msg=stopped"), count("begins again")
	a, b := l.workers()
	l.until("a good status", func() bool { _, err := l.call("b", "status"); return err == nil })
	long()
	l.until("both to stop", func() bool {
		now := count("msg=stopped")
		return now["a"] > stops["a"] && now["b"] > stops["b"]
	})
	if out, err := l.call("b", "status"); err == nil || !strings.Contains(out, "cannot be loaded") {
		t.Errorf("status in the stop: %v, %s", err, out)
	}
	l.allow(stops)
	one, two := l.ask("a"), l.ask("b")
	l.until("an answer for a", one)
	l.until("an answer for b", two)
	for name, n := range count("msg=stopped") {
		if n != stops[name]+1 || count("begins again")[name] != again[name] {
			t.Errorf("%s: %d stops, and %d new starts", name, n-stops[name], count("begins again")[name]-again[name])
		}
	}

	if out, err := l.call("b", "block"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	b.end()
	stops = count("msg=stopped")
	long()
	l.until("a to stop", func() bool { return l.logged("a", "msg=stopped") > stops["a"] })
	begin := time.Now()
	b = l.start("b", "pair")
	b.confirm(b.find(codeLine))
	t.Logf("the way back took %s", time.Since(begin).Round(time.Second))
	b = l.start("b", "run")
	b.find("msg=connected")
	time.Sleep(5 * time.Second)
	for name, n := range count("msg=stopped") {
		if n == stops[name] {
			continue // b had it before the owner confirmed
		}
		out, _ := l.call(name, "status")
		stop := regexp.MustCompile(`orca-peer allow .* (\S+)`).FindStringSubmatch(out)
		if stop == nil {
			t.Fatalf("no stop in the status of %s: %s", name, out)
		}
		if out, err := l.call(name, "allow", stop[1]); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	one, two = l.ask("a"), l.ask("b")
	l.until("an answer for a", one)
	l.until("an answer for b", two)
	a.kill()
	b.kill()
}
