package chat

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"

	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
	"github.com/cortexobscura/orca-bridges/irc/internal/split"
)

func pieces(texts ...string) (all []split.Piece) {
	for _, t := range texts {
		all = append(all, split.Piece{Text: t})
	}
	return all
}

func TestConnects(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(strings.Join(f.sent(""), "\n"))
		}
	})
	u := f.client(t)
	if got, want := u.online(), (Info{Start: started, History: OnDisk, AlwaysOn: true, Closed: true}); got != want {
		t.Errorf("%+v", got)
	}
	for _, line := range []string{"PERSISTENCE SET ON", "MODE kali +R", "MODE kali", "PERSISTENCE GET", "MONITOR + alice,bob"} {
		if len(f.sent(line)) == 0 {
			t.Errorf("no %q", line)
		}
	}
	l, err := u.Limits(owner)
	is(t, err, nil)
	if l.Bytes != 4096 || l.Lines != 100 || l.Line < 300 || l.Line > 512 {
		t.Errorf("%+v", l)
	}
	u.stop()
	is(t, u.end(), nil)
	if len(f.sent("QUIT")) != 1 {
		t.Error("no goodbye")
	}
	_, err = u.Limits(owner)
	is(t, err, ErrOffline)
	is(t, u.send("x"), ErrOffline)
}

func TestStopsWhenACapabilityIsMissing(t *testing.T) {
	for _, name := range mail.Needed {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.lacks = []string{name}
			err := f.client(t).end()
			is(t, err, ErrMissing)
			if !strings.Contains(err.Error(), name) {
				t.Error(err)
			}
		})
	}
}

func TestStopsWhenTheLoginFails(t *testing.T) {
	for _, code := range []string{"902", "904", "905", "906", "908"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.login = ":irc.test " + code + " kali " + password + " :" + password
			err := f.client(t).end()
			is(t, err, ErrLogin)
			if strings.Contains(err.Error(), password) || !strings.Contains(err.Error(), code) {
				t.Error(err)
			}
			if f.logins() != 1 {
				t.Errorf("%d logins", f.logins())
			}
		})
	}
}

// Another certificate gets no password. It is no reason to stop, because it can be
// the wrong network.
func TestAnotherCertificate(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	u := f.client(t, func(c *Client) { c.cfg.Roots = x509.NewCertPool() })
	e := u.next("a failure", func(e Event) bool { return e.Offline != nil })
	if !strings.Contains(e.Offline.Error(), "not trusted") {
		t.Error(e.Offline)
	}
	u.next("another try", func(e Event) bool { return e.Offline != nil })
	if len(f.sent("")) != 0 {
		t.Errorf("the server got %q", f.sent(""))
	}
}

func TestComesBack(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	u := f.client(t)
	u.online()
	f.drop()
	u.next("the end", func(e Event) bool { return e.Offline != nil })
	u.online()
	f.last().say(":irc.test CAP kali DEL :account-tag")
	u.next("the end", func(e Event) bool { return e.Offline != nil && strings.Contains(e.Offline.Error(), "account-tag") })
	u.online()
	f.last().say(":kali!b@h NICK :kali2")
	u.next("the end", func(e Event) bool { return e.Offline != nil })
	u.online()
	f.last().say("ERROR :bye " + password)
	u.next("the end", func(e Event) bool { return e.Offline != nil })
	u.online()
}

func TestOnlyOwnersCount(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	// a message can come before the bridge has checked the server
	f.on = func(p *peer, m ircmsg.Message) bool {
		if m.Command == "MODE" && len(m.Params) == 1 {
			p.say(from("alice", "alice", "e", time.Now(), "early"))
		}
		return false
	}
	u := f.client(t)
	u.online()
	u.mail("early")
	p, now := f.last(), time.Now()
	p.say(from("mallory", "mallory", "1", now, "stranger-text"), from("alice", "mallory", "2", now, "stranger-text"), from("alice_", "alice", "3", now, "stranger-text"),
		"@msgid=4;time="+stamp(now)+" :alice!u@h PRIVMSG kali :stranger-text", "@account;msgid=5;time="+stamp(now)+" :alice!u@h PRIVMSG kali :stranger-text",
		"@account=alice;time="+stamp(now)+" :alice!u@h PRIVMSG kali :stranger-text", strings.Replace(from("alice", "alice", "6", now, "stranger-text"), "PRIVMSG kali", "PRIVMSG #room", 1),
		strings.Replace(from("alice", "alice", "7", now, "stranger-text"), "PRIVMSG", "NOTICE", 1),
		// the account is on the batch. on a line in it, it counts for nothing.
		"@msgid=8;time="+stamp(now)+" :alice!u@h BATCH +q draft/multiline kali", tag(from("alice", "alice", "9", now, "stranger-text"), "batch=q"), ":irc.test BATCH -q",
		"@account=Alice;msgid=10;time="+stamp(now)+" :ALICE!u@h BATCH +w draft/multiline kali", "@batch=w :ALICE!u@h PRIVMSG kali :one", "@batch=w :ALICE!u@h PRIVMSG kali :two", ":irc.test BATCH -w")
	if m := u.mail("one\ntwo"); m.Account != owner || m.ID != "10" {
		t.Errorf("%+v", m)
	}
	if text := u.log.String(); strings.Contains(text, "stranger-text") || strings.Contains(text, "mallory") || strings.Count(text, "a message is dropped") != 8 {
		t.Errorf("the log is\n%s", text)
	}
	for i := range 50 {
		p.say(from("mallory", "mallory", fmt.Sprint("s", i), now, "stranger-text"))
	}
	p.say(from("alice", "alice", "11", now, "last"))
	u.mail("last")
	if n := strings.Count(u.log.String(), "a message is dropped"); n != quietLines {
		t.Errorf("%d lines about strangers", n)
	}
}

func TestABadLine(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	u := f.client(t)
	u.online()
	f.last().say("@account=alice", from("alice", "alice", "1", time.Now(), "after"))
	u.next("a note about the line", func(e Event) bool { return e.Lost })
	u.mail("after")
}

func TestBack(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	u := f.client(t)
	u.online()
	f.last().say(":irc.test 731 kali :alice", ":irc.test 730 kali :eve!u@h,Bob!u@h")
	if e := u.next("an owner", func(e Event) bool { return e.Back != "" }); e.Back != "bob" {
		t.Errorf("%+v", e)
	}
}

func TestSend(t *testing.T) {
	for name, c := range map[string]struct {
		texts []string
		on    func(p *peer, m ircmsg.Message) bool
		want  error
		ends  bool
	}{
		"one line":  {texts: []string{"hi"}},
		"two lines": {texts: []string{"a", "b"}},
		"no echo": {texts: []string{"hi"}, want: ErrUnknown, on: func(*peer, ircmsg.Message) bool {
			return true
		}},
		"the end comes before the echo": {texts: []string{"hi"}, want: ErrUnknown, ends: true, on: func(p *peer, _ ircmsg.Message) bool {
			_ = p.conn.Close()
			return true
		}},
		"the end comes in a batch": {texts: []string{"a", "b"}, want: ErrUnknown, ends: true, on: func(p *peer, _ ircmsg.Message) bool {
			_ = p.conn.Close()
			return true
		}},
		"an echo with no id": {texts: []string{"hi"}, want: ErrUnknown, on: func(p *peer, m ircmsg.Message) bool {
			p.answer(m, own("", "ref1", owner, "hi"))
			return true
		}},
		"the echo of another": {texts: []string{"hi"}, want: ErrUnknown, on: func(p *peer, m ircmsg.Message) bool {
			p.answer(m, own("id", "ref2", owner, "hi"))
			return true
		}},
		"an echo to another": {texts: []string{"hi"}, want: ErrUnknown, on: func(p *peer, m ircmsg.Message) bool {
			p.answer(m, own("id", "ref1", "mallory", "hi"))
			return true
		}},
		"an echo with no label": {texts: []string{"hi"}, want: ErrUnknown, on: func(p *peer, _ ircmsg.Message) bool {
			p.say(own("id", "ref1", owner, "hi"))
			return true
		}},
		"an empty answer": {texts: []string{"hi"}, want: ErrUnknown, on: func(p *peer, m ircmsg.Message) bool {
			p.answer(m)
			return true
		}},
		"away": {texts: []string{"hi"}, want: ErrAway, on: func(p *peer, m ircmsg.Message) bool {
			p.answer(m, ":irc.test 401 kali alice :No such nick")
			return true
		}},
		"refused": {texts: []string{"hi"}, want: ErrRefused, on: func(p *peer, m ircmsg.Message) bool {
			p.answer(m, ":irc.test 404 kali alice :no")
			return true
		}},
		"a refused batch": {texts: []string{"a", "b"}, want: ErrRefused, ends: true, on: func(p *peer, m ircmsg.Message) bool {
			if m.Command == "BATCH" && m.Params[0][0] == '-' {
				p.say(":irc.test FAIL BATCH MULTILINE_INVALID :no")
			}
			return true
		}},
		"a line end": {texts: []string{"hi\r\nQUIT"}, want: ErrRefused},
		"a zero":     {texts: []string{"hi\x00"}, want: ErrRefused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.on = func(p *peer, m ircmsg.Message) bool {
				return c.on != nil && (m.Command == "PRIVMSG" || m.Command == "BATCH") && c.on(p, m)
			}
			u := f.client(t)
			u.online()
			s := u.session()
			u.patience = 300 * time.Millisecond
			is(t, u.send(c.texts...), c.want)
			if c.ends {
				select {
				case <-s.gone:
				case <-time.After(5 * time.Second):
					t.Error("the connection goes on")
				}
			}
			if strings.Contains(fmt.Sprint(f.sent("")), "QUIT") {
				t.Error("a text made a command")
			}
		})
	}
}

func TestHistory(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	t0 := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	var all []string
	for i := range 5 {
		all = append(all, from("alice", "alice", fmt.Sprint("m", i), t0.Add(time.Duration(i)*time.Second), fmt.Sprint(i)))
	}
	all = append(all, from("mallory", "mallory", "m5", t0.Add(5*time.Second), "x"), tag(strings.Replace(own("m6", "ref9", owner, "x"), "time=", "time="+stamp(t0.Add(6*time.Second))+";old=", 1), "z=1"))
	f.on = func(p *peer, m ircmsg.Message) bool {
		if m.Command != "CHATHISTORY" {
			return false
		}
		at, _ := time.Parse("timestamp="+mail.TimeForm, m.Params[2])
		var page []string
		for _, l := range all {
			one, _ := ircmsg.ParseLine(l)
			_, text := one.GetTag("time")
			when, _ := time.Parse(mail.TimeForm, text)
			if when.After(at) && len(page) < 3 {
				page = append(page, l)
			}
		}
		p.history(m, page...)
		return true
	}
	u := f.client(t, func(c *Client) { c.page = 3 })
	u.online()
	ctx := context.Background()
	var texts []string
	pages := 0
	for at := mail.Timestamp(t0.Add(-time.Second)); at != ""; pages++ {
		p, err := u.After(ctx, owner, at)
		if err != nil || pages > 9 {
			t.Fatal(pages, err)
		}
		for _, m := range p.Mails {
			texts = append(texts, m.Text)
		}
		at = p.Next
	}
	// each page starts with the last message of the one before
	if got := strings.Join(texts, ""); got != "0122344" || pages < 3 {
		t.Errorf("%d pages: %s", pages, got)
	}
	for ref, want := range map[string]bool{"ref9": true, "ref8": false} {
		if got, err := u.Find(ctx, owner, ref, t0); got != want || err != nil {
			t.Error(ref, got, err)
		}
	}
	f.mu.Lock()
	f.on = func(p *peer, m ircmsg.Message) bool {
		if m.Command != "CHATHISTORY" {
			return false
		}
		p.answer(m, ":irc.test FAIL CHATHISTORY MESSAGE_ERROR AFTER :no")
		return true
	}
	f.mu.Unlock()
	_, err := u.After(ctx, owner, mail.Timestamp(t0))
	is(t, err, ErrRefused)
}

// What came before the end of a page can be taken when the page is there. The bridge needs
// that for the order of the questions.
func TestEventsComeBeforeThePage(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	now := time.Now()
	f.on = func(p *peer, m ircmsg.Message) bool {
		if m.Command == "CHATHISTORY" {
			p.say("@account=alice", from("alice", "alice", "1", now, "live"))
			p.history(m, from("alice", "alice", "0", now, "old"))
			return true
		}
		return false
	}
	u := f.client(t)
	u.online()
	u.Take()
	for range 200 {
		if p, err := u.After(context.Background(), owner, mail.Timestamp(now)); err != nil || len(p.Mails) != 1 {
			t.Fatal(p, err)
		}
		if all := u.Take(); len(all) != 2 || !all[0].Lost || all[1].Mail == nil {
			t.Fatalf("%+v", all)
		}
	}
}

func TestNextPage(t *testing.T) {
	t0 := time.Now()
	list := func(at ...time.Duration) string {
		var items []*ircevent.Batch
		for i, d := range at {
			m, err := ircmsg.ParseLine(from("alice", "alice", fmt.Sprint("m", i), t0.Add(d), "x"))
			if err != nil {
				t.Fatal(err)
			}
			items = append(items, &ircevent.Batch{Message: m})
		}
		return next(items)
	}
	if got, want := list(0, time.Second), mail.Timestamp(t0.Add(time.Second-time.Millisecond)); got != want {
		t.Error(got, want)
	}
	if got := list(0, 0, 0); got != "msgid=m2" {
		t.Error(got)
	}
}

func TestLimitsOf(t *testing.T) {
	for value, want := range map[string]split.Limits{
		"max-bytes=4096,max-lines=100": {Bytes: 4096, Lines: 100}, "max-bytes=900": {Bytes: 900, Lines: 100},
		"max-bytes=99999,max-lines=999": {Bytes: 4096, Lines: 100}, "max-lines=5,x,max-bytes=50": {Bytes: 50, Lines: 5},
	} {
		if got, err := limitsOf(value); err != nil || got != want {
			t.Errorf("%q: %+v %v", value, got, err)
		}
	}
	for _, value := range []string{"", "max-lines=5", "max-bytes=0", "max-bytes=x", "max-bytes=-4"} {
		_, err := limitsOf(value)
		is(t, err, ErrMissing)
	}
}

func TestBackoff(t *testing.T) {
	c := New(Config{}, nil)
	for fails, most := range map[int]time.Duration{0: time.Second, 1: 2 * time.Second, 5: 32 * time.Second, 7: retryMax, 100: retryMax} {
		seen := map[time.Duration]bool{}
		for range 50 {
			d := c.backoff(fails)
			seen[d] = true
			if d < most/2 || d > most {
				t.Fatalf("%d: %v", fails, d)
			}
		}
		if len(seen) < 2 {
			t.Errorf("%d: nothing is by chance", fails)
		}
	}
}

func TestJumped(t *testing.T) {
	for _, c := range []struct {
		wall, running time.Duration
		want          bool
	}{{time.Hour, time.Second, true}, {time.Hour, time.Hour, false}, {5 * time.Second, 5 * time.Second, false}, {-time.Hour, time.Second, false}} {
		if jumped(c.wall, c.running, slept) != c.want {
			t.Errorf("%+v", c)
		}
	}
}

func TestWords(t *testing.T) {
	c := New(Config{Password: password}, nil)
	got := c.words("a\r\nb\x1b[31m " + password + strings.Repeat("é", 300))
	if strings.Contains(got, password) || strings.ContainsAny(got, "\r\n\x1b") || len(got) > 203 {
		t.Errorf("%q", got)
	}
}

// The next connection reads all from the history. A message of the old one that comes
// after that would count two times.
func TestNothingComesAfterTheEnd(t *testing.T) {
	t.Parallel()
	u := newFake(t).client(t)
	u.online()
	s := u.session()
	s.end(errSlept)
	u.online()
	s.got(Event{Lost: true})
	if all := u.Take(); len(all) != 0 {
		t.Errorf("%+v", all)
	}
}

// A server that logs the bot out must get no answer before the next login. What it
// writes about it is not for the log.
func TestLoggedOut(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	u := f.client(t, func(c *Client) { c.retryMin, c.retryMax = 200*time.Millisecond, 200*time.Millisecond })
	u.online()
	old := f.last()
	old.say(":irc.test 901 kali kali!b@h :" + password + " secret-of-the-server")
	e := u.next("the end", func(e Event) bool { return e.Offline != nil })
	is(t, u.send("no login"), ErrOffline)
	u.online()
	is(t, u.send("with a login"), nil)
	if len(f.sent("PRIVMSG alice no login")) != 0 || f.logins() != 2 {
		t.Errorf("%d logins, and the server got %q", f.logins(), f.sent("PRIVMSG"))
	}
	if strings.Contains(u.log.String()+e.Offline.Error(), "secret") {
		t.Errorf("%v\n%s", e.Offline, u.log)
	}
}

// With an end that nobody handled yet, there is no connection any more.
func TestNoSendAfterTheEnd(t *testing.T) {
	c := New(Config{}, nil)
	s := &session{client: c, gone: make(chan struct{})}
	c.use(s)
	s.end(errSlept)
	is(t, c.Send(context.Background(), owner, "r", pieces("x")), ErrOffline)
}

// A history can have new pages for ever. Then nobody knows if the message is there.
func TestFindHasALimit(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	t0 := time.Now().Add(-time.Hour)
	n := 0
	f.on = func(p *peer, m ircmsg.Message) bool {
		if m.Command != "CHATHISTORY" {
			return false
		}
		n++
		time.Sleep(time.Millisecond)
		p.history(m, from("alice", "alice", fmt.Sprint("m", n), t0.Add(time.Duration(n)*time.Second), "x"), from("alice", "alice", fmt.Sprint("n", n), t0.Add(time.Duration(n+1)*time.Second), "x"))
		return true
	}
	u := f.client(t, func(c *Client) { c.page, c.search = 2, 200*time.Millisecond })
	u.online()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	found, err := u.Find(ctx, owner, "ref", t0)
	is(t, err, ErrRefused)
	if found || ctx.Err() != nil || len(f.sent("CHATHISTORY")) < 3 {
		t.Errorf("%v after %d pages", found, len(f.sent("CHATHISTORY")))
	}
	// The end of the bridge is no clear no.
	ended, end := context.WithCancel(context.Background())
	end()
	if _, err = u.Find(ended, owner, "ref", t0); err == nil || errors.Is(err, ErrRefused) {
		t.Error(err)
	}
}

// All messages of one millisecond arrive, also when a page ends between them.
func TestPagesInOneMillisecond(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	t0 := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	var all []string
	for i, ms := range []int{0, 1, 1, 1, 1, 1, 1, 1, 2, 2} {
		all = append(all, from("alice", "alice", fmt.Sprint("m", i), t0.Add(time.Duration(ms)*time.Millisecond), fmt.Sprint(i)))
	}
	f.on = func(p *peer, m ircmsg.Message) bool {
		if m.Command != "CHATHISTORY" {
			return false
		}
		p.history(m, pageOf(all, m.Params[2], 3)...)
		return true
	}
	u := f.client(t, func(c *Client) { c.page = 3 })
	u.online()
	var ids []string
	n := 0
	for at := mail.Timestamp(t0.Add(-time.Second)); at != ""; n++ {
		p, err := u.After(context.Background(), owner, at)
		if err != nil || n > 20 {
			t.Fatal(n, err)
		}
		for _, m := range p.Mails {
			if !slices.Contains(ids, m.ID) {
				ids = append(ids, m.ID)
			}
		}
		at = p.Next
	}
	if got := strings.Join(ids, " "); got != "m0 m1 m2 m3 m4 m5 m6 m7 m8 m9" {
		t.Error(got)
	}
}

// pageOf is what a server gives after a time or an id.
func pageOf(all []string, from string, most int) (page []string) {
	id, byID := strings.CutPrefix(from, "msgid=")
	at, _ := time.Parse("timestamp="+mail.TimeForm, from)
	passed := false
	for _, l := range all {
		m, _ := ircmsg.ParseLine(l)
		_, own := m.GetTag("msgid")
		_, text := m.GetTag("time")
		when, _ := time.Parse(mail.TimeForm, text)
		if (byID && passed || !byID && when.After(at)) && len(page) < most {
			page = append(page, l)
		}
		passed = passed || own == id
	}
	return page
}

// A server can give the same pages again and again. That is not "not found", because
// then the answer would go out again.
func TestFindEnds(t *testing.T) {
	t0 := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	page := func(first int) (lines []string) {
		for i := range 2 {
			lines = append(lines, from("alice", "alice", fmt.Sprint("m", first+i), t0.Add(time.Duration(first+i)*time.Second), "x"))
		}
		return lines
	}
	for name, pages := range map[string][][]string{"one page": {page(0)}, "two pages in turn": {page(0), page(5)}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			n := 0
			f.on = func(p *peer, m ircmsg.Message) bool {
				if m.Command != "CHATHISTORY" {
					return false
				}
				p.history(m, pages[n%len(pages)]...)
				n++
				return true
			}
			u := f.client(t, func(c *Client) { c.page = 2 })
			u.online()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			found, err := u.Find(ctx, owner, "ref", t0)
			is(t, err, ErrRefused)
			if found || ctx.Err() != nil {
				t.Error("it did not end by itself")
			}
		})
	}
}
