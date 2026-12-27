package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const (
	testRepo = "example/tool"
	testLink = "https://github.com/example/tool/pull/7"
)

// keeper starts a bot again each time it ends, as a service does.
type keeper struct {
	r     peerRun
	name  string
	mu    sync.Mutex
	on    bool
	child *exec.Cmd
	kills int
}

func (r peerRun) keep(ctx context.Context, name string) *keeper {
	k := &keeper{r: r, name: name, on: true}
	go func() {
		for ctx.Err() == nil {
			k.once(ctx)
			_ = sleep(ctx, time.Second)
		}
	}()
	return k
}

func (k *keeper) once(ctx context.Context) {
	k.mu.Lock()
	if !k.on {
		k.mu.Unlock()
		return
	}
	// #nosec G204 G702 -- this program itself, with the choices of the operator
	cmd := exec.CommandContext(ctx, os.Args[0], "peer", "bot", "-dir", k.r.dir, "-core", k.r.binary, "-name", k.name)
	errs, err := os.OpenFile(filepath.Join(k.r.dir, k.name, "stderr.txt"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		cmd.Stderr = errs
		defer func() { _ = errs.Close() }()
	}
	if err := cmd.Start(); err != nil {
		k.mu.Unlock()
		return
	}
	k.child = cmd
	k.mu.Unlock()
	_ = cmd.Wait()
	k.mu.Lock()
	k.child = nil
	k.mu.Unlock()
}

// turn switches the bot on, or kills it and keeps it off.
func (k *keeper) turn(on bool) {
	k.mu.Lock()
	k.on = on
	k.mu.Unlock()
	if !on {
		k.kill()
		for busy := true; busy; time.Sleep(50 * time.Millisecond) {
			k.mu.Lock()
			busy = k.child != nil
			k.mu.Unlock()
		}
		time.Sleep(2 * time.Second) // core ends after its parent
	}
}

func (k *keeper) kill() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.child != nil && k.child.Process != nil {
		k.kills++
		_ = k.child.Process.Signal(syscall.SIGKILL)
	}
}

// place orders a job of the peer, as the owner of the bot.
func (r peerRun) place(name, job string, input any) (string, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(r.dir, name, "orders")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	id := newID()
	if err := writeFile(filepath.Join(dir, id+".tmp"), localOrder{job, raw}); err != nil {
		return "", err
	}
	return id, os.Rename(filepath.Join(dir, id+".tmp"), filepath.Join(dir, id+".json"))
}

type entry struct {
	At     time.Time  `json:"at"`
	Event  string     `json:"event"`
	ID     string     `json:"id"`
	Re     string     `json:"re"`
	Status string     `json:"status"`
	Person bool       `json:"person"`
	Line   *startLine `json:"line"`
}

// log returns what a bot wrote since a time.
func (r peerRun) log(name string, since time.Time, events ...string) []entry {
	raw, err := os.ReadFile(filepath.Join(r.dir, name, "log.jsonl")) // #nosec G304 -- own folder
	if err != nil {
		return nil
	}
	var found []entry
	for line := range strings.Lines(string(raw)) {
		var e entry
		if json.Unmarshal([]byte(line), &e) == nil && !e.At.Before(since.Truncate(time.Millisecond)) && slices.Contains(events, e.Event) {
			found = append(found, e)
		}
	}
	return found
}

func wait(ctx context.Context, limit time.Duration, what string, look func() bool) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for !look() {
		if err := sleep(ctx, 500*time.Millisecond); err != nil {
			return fmt.Errorf("waiting for %s: %w", what, err)
		}
	}
	return nil
}

func (r peerRun) group() (group, error) {
	var g group
	return g, readFile(filepath.Join(r.dir, "group.json"), &g)
}

// peerJobs runs the real jobs, from an order to the answer.
func peerJobs(ctx context.Context, r peerRun) error {
	var err error
	if r.model.Folder, err = runFolder(); err != nil {
		return err
	}
	for _, name := range []string{botA, botB} {
		err := r.configure(name, func(c *botConfig) {
			c.List = jobList{Repos: []string{r.repo}, Caps: map[string]int{releaseNotes: 100, checkPR: 100}}
			c.Model, c.Pages = r.model, ""
		})
		if err != nil {
			return err
		}
	}
	a, b := r.keep(ctx, botA), r.keep(ctx, botB)
	defer b.turn(false)
	defer a.turn(false)
	begin := time.Now()
	var ids []string
	if r.repo != "" {
		id, err := r.place(botA, releaseNotes, map[string]string{"repo": r.repo})
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	for _, link := range r.links {
		id, err := r.place(botA, checkPR, map[string]string{"link": link})
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	err = wait(ctx, time.Duration(len(ids)+1)*modelDeadline, "the answers", func() bool {
		return len(r.log(botA, begin, "answer")) >= len(ids)
	})
	for _, e := range r.log(botA, begin, "answer") {
		fmt.Printf("%5.0f s  %s  %s\n", e.At.Sub(begin).Seconds(), e.Status, filepath.Join(r.dir, botA, "answers", e.Re+".json"))
	}
	return err
}

// fakeModel answers as a local model does, and counts.
func fakeModel(count *atomic.Int64) (address string, stop func(), err error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	s := &http.Server{ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		time.Sleep(time.Second)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"a review of the fake model"}}]}`))
	})}
	go func() { _ = s.Serve(l) }()
	return "http://" + l.Addr().String() + "/v1/chat/completions", func() { _ = s.Close() }, nil
}

// rehearse gives both bots the pages, the fake model and wide limits.
func (r peerRun) rehearse(address string) error {
	path := filepath.Join(r.dir, "pages.json")
	err := writeFile(path, map[string]page{
		"https://api.github.com/repos/" + testRepo + "/releases/latest": {Status: 200, Type: "application/json; charset=utf-8", WaitMS: 1000,
			Body: `{"tag_name":"v1.2.3","name":"v1.2.3","published_at":"2026-01-02T03:04:05Z","body":"- a change\n- caf\u00e9 \ud83c\udf89 \u200b"}`},
		testLink + ".diff": {Status: 302, Location: "https://patch-diff.githubusercontent.com/raw/example/tool/pull/7.diff"},
		"https://patch-diff.githubusercontent.com/raw/example/tool/pull/7.diff": {Status: 200, Type: "text/plain; charset=utf-8", Body: "diff --git a/a b/a\n+x\n"},
	})
	if err != nil {
		return err
	}
	for _, name := range []string{botA, botB} {
		err := r.configure(name, func(c *botConfig) {
			c.List = jobList{Repos: []string{testRepo}, Caps: map[string]int{releaseNotes: 1000, checkPR: 1000}}
			c.Model, c.Pages = modelConfig{Kind: "local", Name: "fake", Address: address}, path
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (r peerRun) placeTest(name string, n int) error {
	var err error
	if n%2 == 0 {
		_, err = r.place(name, releaseNotes, map[string]string{"repo": testRepo})
	} else {
		_, err = r.place(name, checkPR, map[string]string{"link": testLink})
	}
	return err
}

// crashes are the places and the ways of the kills in load.
var crashes = []string{
	"self read", "self saved", "self ordered", "self running", "self ran", "self queued", "self checked",
	"self sending", "soon sending", "self sent", "both sent", "both read", "both running", "soon sending",
}

// peerLoad counts what arrives, with kills and with one side off.
func peerLoad(ctx context.Context, r peerRun) error {
	g, err := r.group()
	if err != nil {
		return err
	}
	var modelRuns atomic.Int64
	address, stop, err := fakeModel(&modelRuns)
	if err != nil {
		return err
	}
	defer stop()
	if err := r.rehearse(address); err != nil {
		return err
	}
	person, reader := r.party(personB), r.party(personA)
	defer person.stop()
	defer reader.stop()
	if err := errors.Join(person.start(ctx), reader.start(ctx)); err != nil {
		return err
	}
	if err := person.Accept(ctx, person.account, g.Chats[personB]); err != nil {
		return err
	}

	begin := time.Now()
	bots := map[string]*keeper{botA: r.keep(ctx, botA), botB: r.keep(ctx, botB)}
	placed := map[string]int{}
	next := 0
	// step places one order and arms one kill in one of the bots that are on.
	step := func(names []string) error {
		from := names[next%len(names)]
		if err := r.placeTest(from, next/2); err != nil {
			return err
		}
		placed[from]++
		victim := names[(next+rand.N(2))%len(names)] // #nosec G404 -- a test
		how := crashes[next%len(crashes)]
		if err := os.WriteFile(filepath.Join(r.dir, victim, "crash"), []byte(how), 0o600); err != nil {
			return err
		}
		next++
		if err := sleep(ctx, 6*time.Second+rand.N(8*time.Second)); err != nil { // #nosec G404
			return err
		}
		if next%5 == 0 {
			bots[victim].kill() // at any place
		}
		return nil
	}
	both := []string{botA, botB}
	first, middle := r.orders*4/10, r.orders*2/10
	for next < first {
		if err := step(both); err != nil {
			return err
		}
	}
	// An order of a person, in the right form, does nothing.
	stolen := envelope{Version: 1, ID: newID(), Kind: order, Sent: time.Now().UTC(), Job: releaseNotes, Input: json.RawMessage(`{"repo":"` + testRepo + `"}`)}
	text, err := encode(stolen)
	if err != nil {
		return err
	}
	if _, err := person.say(ctx, g.Chats[personB], text, 0); err != nil {
		return err
	}

	bots[botB].turn(false)
	offAt := time.Now()
	fmt.Println("bot-b is off, after", next, "orders")
	for next < first+middle {
		if err := step([]string{botA}); err != nil {
			return err
		}
	}
	if err := sleep(ctx, time.Until(offAt.Add(r.off))); err != nil {
		return err
	}
	early := len(r.log(botB, offAt, "online"))
	bots[botB].turn(true)
	fmt.Printf("bot-b is on again, after %s, with %d starts in this time\n", time.Since(offAt).Round(time.Second), early)
	for next < r.orders {
		if err := step(both); err != nil {
			return err
		}
	}
	for _, name := range both {
		_ = os.Remove(filepath.Join(r.dir, name, "crash"))
	}
	late := wait(ctx, 20*time.Minute, "all answers", func() bool {
		return len(r.log(botA, begin, "answer")) >= placed[botA] && len(r.log(botB, begin, "answer")) >= placed[botB]
	})
	if err := sleep(ctx, 30*time.Second); err != nil { // a second copy would come now
		return err
	}
	for _, name := range both {
		bots[name].turn(false)
	}
	person.stop()
	reader.stop()
	return errors.Join(late, r.count(ctx, g, begin, stolen.ID, modelRuns.Load()))
}

// count compares the logs of the bots with the messages in all four accounts.
func (r peerRun) count(ctx context.Context, g group, begin time.Time, stolen string, modelRuns int64) error {
	bad := 0
	check := func(ok bool, format string, args ...any) {
		mark := "ok   "
		if !ok {
			mark = "WRONG"
			bad++
		}
		fmt.Printf("%s %s\n", mark, fmt.Sprintf(format, args...))
	}
	each := func(entries []entry, id func(entry) string) map[string]int {
		n := map[string]int{}
		for _, e := range entries {
			n[id(e)]++
		}
		return n
	}
	byID, byRe := func(e entry) string { return e.ID }, func(e entry) string { return e.Re }
	ids := map[string]bool{} // of all messages that the bots gave to core
	for _, pair := range [][2]string{{botA, botB}, {botB, botA}} {
		asks, works := pair[0], pair[1]
		ordered := each(r.log(asks, begin, "ordered"), byID)
		accepted := each(r.log(works, begin, "accepted"), byID)
		ran, started := each(r.log(works, begin, "ran"), byID), each(r.log(works, begin, "run"), byID)
		answers := each(r.log(asks, begin, "answer"), byRe)
		var notOnce, repeated, noAnswer int
		for id := range ordered {
			ids[id] = true
			if accepted[id] != 1 {
				notOnce++
			}
			if started[id] > 1 || ran[id] > 1 {
				repeated++
			}
			if answers[id] != 1 {
				noAnswer++
			}
		}
		check(notOnce == 0 && len(accepted) == len(ordered), "%s ordered %d, %s accepted %d of them one time", asks, len(ordered), works, len(ordered)-notOnce)
		check(noAnswer == 0 && len(answers) == len(ordered), "%s has one answer for %d orders", asks, len(ordered)-noAnswer)
		fmt.Printf("      %s began %d runs for %d orders. %d were run again after a kill in the run, before the answer was saved\n",
			works, len(r.log(works, begin, "run")), len(started), repeated)
		for _, e := range r.log(asks, begin, "answer") {
			ids[e.ID] = true
		}
		check(started[stolen] == 0, "%s ran no order of a person", works)
		fmt.Printf("      %s: %d starts, %d kills at a named point, %d messages found in core after a crash, %d sent again, %d repeated ones dropped, %d of people ignored\n",
			works, len(r.log(works, begin, "start")), len(r.log(works, begin, "crash")), len(r.log(works, begin, "found")),
			len(r.log(works, begin, "resent")), len(r.log(works, begin, "repeated")), len(r.log(works, begin, "ignored")))
	}
	fmt.Println("      requests at the fake model:", modelRuns)
	for _, name := range fourNames {
		p := r.party(name)
		copies, err := p.copies(ctx, g.Chats[name])
		if err != nil {
			return err
		}
		if strings.HasPrefix(name, "bot") {
			other := map[string]string{botA: botB, botB: botA}[name]
			isBot, err := r.seesBot(ctx, p, g.Chats[name], g.Keys[other])
			check(err == nil && isBot, "%s sees %s as a bot", name, other)
		}
		p.stop()
		missing, more := 0, 0
		for id := range ids {
			switch n := copies[id]; {
			case n == 0:
				missing++
			case n > 1:
				more++
			}
		}
		check(missing == 0 && more == 0, "%s has %d messages of the bots in core: %d are missing, %d are there more than one time", name, len(ids), missing, more)
	}
	if bad > 0 {
		return fmt.Errorf("%d checks are wrong", bad)
	}
	return nil
}

// copies opens the account offline and counts the messages of the bridge by id.
func (p *party) copies(ctx context.Context, chat uint32) (map[string]int, error) {
	if err := p.open(ctx); err != nil {
		return nil, err
	}
	ids, err := p.MessageIDs(ctx, p.account, chat)
	if err != nil {
		return nil, err
	}
	copies := map[string]int{}
	for _, id := range ids {
		m, err := p.Message(ctx, p.account, id)
		if err != nil {
			return nil, err
		}
		if in, err := decode(m.Text); err == nil {
			copies[in.ID]++
		}
	}
	return copies, nil
}

func (r peerRun) seesBot(ctx context.Context, p *party, chat uint32, key string) (bool, error) {
	members, err := p.Members(ctx, p.account, chat)
	if err != nil {
		return false, err
	}
	for _, m := range members {
		if m == deltachat.SelfID {
			continue
		}
		pair, err := p.Fingerprints(ctx, p.account, m)
		if err != nil {
			return false, err
		}
		if slices.Contains(pair[:], key) {
			return p.IsBot(ctx, p.account, m)
		}
	}
	return false, errors.New("the contact is not there")
}

// peerGuest adds a fifth member while the bots work, and reads what this one got.
func peerGuest(ctx context.Context, r peerRun) error {
	g, err := r.group()
	if err != nil {
		return err
	}
	var modelRuns atomic.Int64
	address, stop, err := fakeModel(&modelRuns)
	if err != nil {
		return err
	}
	defer stop()
	if err := r.rehearse(address); err != nil {
		return err
	}
	host, guest := r.party(personA), r.party(guestName)
	defer host.stop()
	defer guest.stop()
	if err := errors.Join(host.start(ctx), guest.start(ctx)); err != nil {
		return err
	}
	bots := map[string]*keeper{botA: r.keep(ctx, botA), botB: r.keep(ctx, botB)}
	defer bots[botA].turn(false)
	defer bots[botB].turn(false)
	both := []string{botA, botB}
	var guestChat uint32
	known := map[string]bool{} // what the guest has from earlier rounds

	// goOn is the yes of the person. All open orders get their answer then.
	goOn := func() error {
		again := time.Now()
		var stopped []string
		for _, name := range both {
			err := peerYes(ctx, r.named(name))
			if err == nil {
				stopped = append(stopped, name)
			} else if !errors.Is(err, errNotStopped) {
				return err
			}
		}
		return wait(ctx, 10*time.Minute, "the rest of the work", func() bool {
			for _, name := range both {
				left, _ := filepath.Glob(filepath.Join(r.dir, name, "orders", "*.json"))
				if len(left) > 0 || slices.Contains(stopped, name) && len(r.log(name, again, "yes")) == 0 ||
					len(r.log(name, time.Time{}, "ordered")) != len(r.log(name, time.Time{}, "answer")) {
					return false
				}
			}
			return true
		})
	}
	// An earlier run can have stopped in the middle.
	members, err := host.Members(ctx, host.account, g.Chats[personA])
	if err != nil {
		return err
	}
	if slices.Contains(members, g.Guest) {
		if err := host.RemoveMember(ctx, host.account, g.Chats[personA], g.Guest); err != nil {
			return err
		}
	}
	if err := errors.Join(sleep(ctx, 2*quiet), goOn()); err != nil {
		return err
	}

	for trial := 1; trial <= r.trials+3; trial++ {
		kind := "while the bots work"
		if trial == r.trials+1 {
			kind = "in the 20 s that both bots wait between the look and the send"
		} else if trial == r.trials+2 {
			kind = "and removed while bot-b is off"
		} else if trial == r.trials+3 {
			kind = "and removed in the 20 s that both bots are in a job"
		}
		hold := map[int]string{r.trials + 1: "hold checked", r.trials + 3: "hold running"}[trial]
		takenBack := trial > r.trials+1
		begin := time.Now()
		for n := range 4 {
			if err := errors.Join(r.placeTest(botA, n), r.placeTest(botB, n)); err != nil {
				return err
			}
		}
		if err := wait(ctx, arrival, "the work", func() bool {
			return len(r.log(botA, begin, "gave")) > 0 && len(r.log(botB, begin, "gave")) > 0
		}); err != nil {
			return err
		}
		switch trial {
		case r.trials + 1, r.trials + 3:
			for _, name := range both {
				if err := os.WriteFile(filepath.Join(r.dir, name, "crash"), []byte(hold), 0o600); err != nil {
					return err
				}
			}
			if err := wait(ctx, 2*arrival, "the pause", func() bool {
				return len(r.log(botA, begin, "crash")) > 0 && len(r.log(botB, begin, "crash")) > 0
			}); err != nil {
				return err
			}
		case r.trials + 2:
			bots[botB].turn(false)
		default:
			if err := sleep(ctx, rand.N(6*time.Second)); err != nil { // #nosec G404 -- a test
				return err
			}
		}

		added := time.Now()
		if err := host.AddMember(ctx, host.account, g.Chats[personA], g.Guest); err != nil {
			return err
		}
		if takenBack {
			if err := sleep(ctx, quiet); err != nil {
				return err
			}
			if err := host.RemoveMember(ctx, host.account, g.Chats[personA], g.Guest); err != nil {
				return err
			}
			if trial == r.trials+2 {
				if err := sleep(ctx, quiet); err != nil {
					return err
				}
				bots[botB].turn(true)
			}
		}
		if err := wait(ctx, 2*arrival, "the stop of both bots", func() bool {
			return len(r.log(botA, added, "stopped")) > 0 && len(r.log(botB, added, "stopped")) > 0
		}); err != nil {
			return err
		}
		// There is work for both, and nothing may go out.
		if err := errors.Join(r.placeTest(botA, 0), r.placeTest(botB, 0), sleep(ctx, 30*time.Second)); err != nil {
			return err
		}
		fmt.Printf("%d. the guest is added %s\n", trial, kind)
		if !takenBack {
			control := "the guest can read this " + newID()
			if _, err := host.say(ctx, g.Chats[personA], control, 0); err != nil {
				return err
			}
			// It gave no event at the guest, so all chats are looked at.
			err := until(ctx, "the control message at the guest", func() (_ bool, err error) {
				guestChat, err = guest.chatWith(ctx, control)
				return guestChat != 0, err
			})
			if err != nil {
				return err
			}
		}
		gave := map[string]time.Time{}
		for _, name := range both {
			stopped := r.log(name, added, "stopped")[0].At
			after := 0
			for _, e := range r.log(name, time.Time{}, "gave", "found") {
				gave[e.ID] = e.At
				if e.At.After(stopped) && e.At.After(added) {
					after++
				}
			}
			fmt.Printf("   %s stopped %.1f s after the call. it sent %d messages after its stop\n", name, stopped.Sub(added).Seconds(), after)
			if after > 0 {
				return errors.New("a stopped bot sent a message")
			}
			if n := len(r.log(name, added, "gave", "found")); hold == "hold running" && n > 0 {
				return fmt.Errorf("%s sent %d messages after a change that was taken back", name, n)
			}
		}
		old, inGap := 0, 0
		if guestChat != 0 {
			ids, err := guest.MessageIDs(ctx, guest.account, guestChat)
			if err != nil {
				return err
			}
			for _, id := range ids {
				m, err := guest.Message(ctx, guest.account, id)
				if err != nil {
					return err
				}
				in, err := decode(m.Text)
				if err != nil || known[in.ID] {
					continue
				}
				known[in.ID] = true
				if gave[in.ID].Before(added) {
					old++
				} else {
					inGap++
				}
			}
		}
		fmt.Printf("   the guest can read %d messages of the bots from the gap, and %d from before\n", inGap, old)

		if !takenBack {
			// A yes with the guest still there must not count.
			begin := time.Now()
			if err := peerYes(ctx, r.named(botA)); err != nil {
				return err
			}
			if err := wait(ctx, arrival, "the refused yes", func() bool { return len(r.log(botA, begin, "yes-refused")) > 0 }); err != nil {
				return err
			}
			if err := host.RemoveMember(ctx, host.account, g.Chats[personA], g.Guest); err != nil {
				return err
			}
		}
		if err := sleep(ctx, 2*quiet); err != nil {
			return err
		}
		if n := len(r.log(botA, added, "yes")) + len(r.log(botB, added, "yes")); n > 0 {
			return errors.New("a bot went on by itself")
		}
		if err := goOn(); err != nil {
			return err
		}
		fmt.Println("   the guest was removed, a person said yes, and all orders have their answer")
	}
	return nil
}

// chatWith returns the chat that has a text, or 0. Core numbers its chats from 10.
func (p *party) chatWith(ctx context.Context, text string) (uint32, error) {
	for chat := uint32(10); chat < 30; chat++ {
		found, err := p.find(ctx, chat, 0, text)
		if err != nil || len(found) > 0 {
			return chat, err
		}
	}
	return 0, nil
}

func (r peerRun) named(name string) peerRun {
	r.name = name
	return r
}
