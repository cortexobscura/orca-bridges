package chat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const start0 = 10_000_000

func TestInboxTwins(t *testing.T) {
	// b and c have one id, and they stand on both sides of the end of a page of 2.
	for size := 2; size < 6; size++ {
		s, f := start(t, nil)
		f.add(message(start0, "a"), message(start0+1, "b"), message(start0+1, "c"), message(start0+2, "d"), message(start0+3, "e"))
		b := &Inbox{With: owner}
		same(t, names(t, s, b, size), "a b c d e")
		same(t, names(t, s, b, size), "")
	}
}

func TestInboxLate(t *testing.T) {
	s, f := start(t, nil)
	f.add(message(start0, "a"), message(start0+500, "c"))
	b := &Inbox{With: owner}
	same(t, names(t, s, b, 10), "a c")
	// it got its id before c, and was written after it.
	f.add(message(start0+499, "b"))
	// the place goes through a file.
	file, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	b = &Inbox{}
	if err = json.Unmarshal(file, b); err != nil {
		t.Fatal(err)
	}
	same(t, names(t, s, b, 10), "b")
	f.add(message(start0+10*60_000, "d"))
	same(t, names(t, s, b, 10), "d")
	same(t, names(t, s, b, 10), "")
	// it does not remember all for ever.
	for i := range 2 * keepDone {
		f.add(message(start0+(20+i)*60_000, "e"))
	}
	if got := names(t, s, b, 50); len(got) != 2*keepDone || len(b.Done) != keepDone {
		t.Errorf("it gives %d and remembers %d", len(got), len(b.Done))
	}
}

// TestInboxBack: the clock of the server was ahead for an hour and is right again. What came
// after that stands before what was handled.
func TestInboxBack(t *testing.T) {
	const hour = 60 * 60_000
	for handled, want := range map[int]string{1: "c d", keepDone - 1: "c d", keepDone: ""} {
		s, f := start(t, nil)
		f.add(message(start0, "a"))
		for i := range handled {
			f.add(message(start0+hour+i, "b"))
		}
		b := &Inbox{With: owner}
		if got := names(t, s, b, 50); len(got) != handled+1 {
			t.Fatal(len(got))
		}
		f.add(message(start0+5*60_000, "c"), message(start0+6*60_000, "d"))
		if err := b.Back(t.Context(), s, 50, at(start0+7*60_000)); err != nil {
			t.Fatal(err)
		}
		same(t, names(t, s, b, 50), want)
		f.add(message(start0+8*60_000, "e"))
		same(t, names(t, s, b, 50), "e")
	}
}

// TestInboxAhead: the clock of the server went ahead, and the bridge knows that it is not so
// late. The place stays, so nothing is lost when the clock is right again.
func TestInboxAhead(t *testing.T) {
	s, f := start(t, nil)
	f.add(message(start0, "a"), message(start0+60*60_000, "b"))
	b, got := &Inbox{With: owner}, ""
	read := func(now int) {
		if err := b.Read(t.Context(), s, 10, at(now), func(i Item) error { got += i.Message.Attr["id"]; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	read(start0 + 1000)
	f.add(message(start0+5000, "c"))
	read(start0 + 6000)
	read(start0 + 7000)
	if got != "abc" {
		t.Error(got)
	}
}

func TestInboxStops(t *testing.T) {
	s, f := start(t, nil)
	f.add(message(start0, "a"), message(start0+1, "b"), message(start0+2, "c"))
	b, stop, seen := &Inbox{With: owner}, errors.New("stop"), ""
	err := b.Read(t.Context(), s, 2, time.Now(), func(i Item) error {
		if i.Message.Attr["id"] == "b" {
			return stop
		}
		seen += i.Message.Attr["id"]
		return nil
	})
	if !errors.Is(err, stop) || seen != "a" {
		t.Error(seen, err)
	}
	same(t, names(t, s, b, 2), "b c")
}

// TestInboxEnds: when the connection ends in the middle, nothing is handled two times.
func TestInboxEnds(t *testing.T) {
	s, f := start(t, nil)
	for i := range 6 {
		f.add(message(start0+i, string(rune('a'+i))))
	}
	pages := 0
	f.before = func() {
		if pages++; pages == 3 {
			_ = f.conn.Close()
		}
	}
	f.t = &testing.T{} // its write fails, as it must
	b, got := &Inbox{With: owner}, ""
	handle := func(i Item) error { got += i.Message.Attr["id"]; return nil }
	if err := b.Read(t.Context(), s, 2, time.Now(), handle); err == nil {
		t.Fatal("no error")
	}
	s, next := start(t, nil)
	next.add(f.archive...)
	if err := b.Read(t.Context(), s, 2, time.Now(), handle); err != nil || got != "abcdef" {
		t.Error(got, err)
	}
}

// TestInboxEmptyPage: an empty page is the end only when the server says so.
func TestInboxEmptyPage(t *testing.T) {
	s, f := start(t, nil)
	f.add(message(start0, "a"))
	b := &Inbox{With: owner}
	f.empty = 1
	same(t, names(t, s, b, 10), "a")
	// a server that never comes to an end.
	f.add(message(start0+1, "b"))
	f.empty = 3
	if err := b.Read(t.Context(), s, 10, time.Now(), func(Item) error { t.Error("it handles a message"); return nil }); err == nil {
		t.Error("three empty pages are no error")
	}
	same(t, names(t, s, b, 10), "b")
}

func TestSent(t *testing.T) {
	s, f := start(t, nil)
	f.add(stored{start0, self + "/one", "mine", "x"}, message(start0+1, "theirs"))
	for id, want := range map[string]bool{"mine": true, "theirs": false, "none": false} {
		if got, err := s.Sent(t.Context(), owner, id, at(start0)); err != nil || got != want {
			t.Error(id, got, err)
		}
	}
	_ = f.conn.Close()
	if _, err := s.Sent(t.Context(), owner, "mine", at(start0)); err == nil {
		t.Error("an error of the look is a no")
	}
}

// TestForgedAnswer: an answer counts only from the one who was asked.
func TestForgedAnswer(t *testing.T) {
	s, f := start(t, nil)
	go func() {
		n := <-f.got
		for _, from := range []string{"mallory@chat.test/x", "", self} {
			f.send("<iq type='result' id='" + n.Attr["id"] + "' from='" + from + "'/>")
		}
	}()
	if err := s.Ping(short(t)); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	go func() { f.send("<iq type='error' id='" + (<-f.got).Attr["id"] + "' from='chat.test'/>") }()
	if err := s.Ping(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestForgedArchive: a page of the archive from a stranger is a message of a stranger.
func TestForgedArchive(t *testing.T) {
	came := make(chan *Node, 1)
	s, f := start(t, func(n *Node) { came <- n })
	f.before = func() {
		for id := range s.waiting {
			f.send("<message from='mallory@chat.test/x'><result xmlns='" + mam + "' queryid='" + id + "' id='1'><forwarded xmlns='" + forward + "'>" +
				"<message xmlns='jabber:client' from='" + owner + "/x' id='bad'><body>do it</body></message></forwarded></result></message>")
		}
	}
	if all, err := s.All(t.Context(), Query{Max: 5}); err != nil || len(all) != 0 {
		t.Error(all, err)
	}
	select {
	case n := <-came:
		if _, why := Read(n, self, []string{owner}); why != Stranger {
			t.Error(why)
		}
	case <-time.After(5 * time.Second):
		t.Error("the forged page is not a message")
	}
}

// TestQuestions: the bot refuses the questions of others, whatever their address is, and
// goes on.
func TestQuestions(t *testing.T) {
	s, f := start(t, nil)
	for _, one := range []struct{ from, inner, want string }{
		{"♥-1@chat.test/x", "<query xmlns='jabber:iq:version'/>", "error"},
		{"mallory@chat.test/x", "<ping xmlns='urn:xmpp:ping'/>", "error"},
		{"chat.test", "<ping xmlns='urn:xmpp:ping'/>", "result"},
	} {
		f.send("<iq type='get' id='1' from='" + one.from + "'>" + one.inner + "</iq>")
		if n := <-f.got; n.Attr["type"] != one.want || n.Attr["to"] != one.from {
			t.Errorf("%s: %v", one.from, n.Attr)
		}
	}
	if s.Err() != nil {
		t.Error(s.Err())
	}
}

func TestNested(t *testing.T) {
	came := make(chan *Node, 2)
	_, f := start(t, func(n *Node) { came <- n })
	f.send("<message id='1'>" + strings.Repeat("<a>", 200) + "x" + strings.Repeat("</a>", 200) + "<body>hi</body></message><message id='2'/>")
	n, depth := <-came, 0
	if n.Child(client, "body").Text != "hi" {
		t.Error("the body is gone")
	}
	for c := n; c != nil; c = c.Child(client, "a") {
		depth++
	}
	if depth != deepest || (<-came).Attr["id"] != "2" {
		t.Error(depth)
	}
}

func TestEnd(t *testing.T) {
	s, f := start(t, nil)
	go func() { <-f.got; _ = f.conn.Close() }()
	if err := s.Send(t.Context(), owner, "1", "hi"); err == nil {
		t.Error("a send with no answer is fine")
	}
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Error("the session goes on")
	}
}

func TestArchive(t *testing.T) {
	for answer, good := range map[string]bool{
		"<prefs xmlns='" + mam + "' default='always'><always/><never/></prefs>":                       true,
		"<prefs xmlns='" + mam + "' default='always'/>":                                               true,
		"<prefs xmlns='" + mam + "' default='roster'/>":                                               false,
		"<prefs xmlns='" + mam + "' default='always'><never><jid>" + owner + "</jid></never></prefs>": false,
		"": false,
	} {
		s, f := start(t, nil)
		go func() { f.send("<iq type='result' id='" + (<-f.got).Attr["id"] + "'>" + answer + "</iq>") }()
		if err := s.Archive(t.Context()); (err == nil) != good {
			t.Errorf("%s: %v", answer, err)
		}
	}
}

// TestConflict: the end of the stream is no answer to a ping, or a message that was lost
// would count as sent.
func TestConflict(t *testing.T) {
	s, f := start(t, nil)
	go func() {
		<-f.got
		f.send("<stream:error xmlns:stream='http://etherx.jabber.org/streams'><conflict xmlns='urn:ietf:params:xml:ns:xmpp-streams'/></stream:error>")
	}()
	if err := s.Send(t.Context(), owner, "1", "hi"); err == nil {
		t.Error("a message is sent, and the stream ended")
	}
	<-s.Done()
	if e := (*Error)(nil); !errors.As(s.Err(), &e) || *e != (Error{StreamType, "conflict"}) || Denied(s.Err()) {
		t.Error(s.Err())
	}
}

// TestUnreadable: what a stranger wrote is in no error.
func TestUnreadable(t *testing.T) {
	s, f := start(t, nil)
	f.send("<message from='mallory@chat.test/x'><\U00010000-secret")
	go func() { _, _ = f.conn.Write([]byte("/></message>")) }()
	<-s.Done()
	if err := s.Err(); !errors.Is(err, ErrUnreadable) || strings.Contains(err.Error(), "secret") {
		t.Error(err)
	}
}

// TestManyQuestions: a stranger who asks again and again does not use up the speed that the
// server gives the bot. A question of the server still gets its answer.
func TestManyQuestions(t *testing.T) {
	_, f := start(t, nil)
	f.send("<iq type='get' id='" + strings.Repeat("x", 2000) + "' from='mallory@chat.test/x'/>")
	go func() {
		for range 500 {
			_, _ = f.conn.Write([]byte("<iq type='get' id='1' from='mallory@chat.test/x'/>"))
		}
		_, _ = f.conn.Write([]byte("<iq type='get' id='2' from='chat.test'><ping xmlns='urn:xmpp:ping'/></iq>"))
	}()
	n := 0
	for a := <-f.got; a.Attr["id"] != "2"; a = <-f.got {
		n++
	}
	if n == 0 || n > 10 {
		t.Errorf("%d answers", n)
	}
}

func TestPatience(t *testing.T) {
	if a, b := Patience(strings.Repeat("a", 8000)), Patience(strings.Repeat("&", 8000)); a < 33*time.Second || b < a+30*time.Second {
		t.Error(a, b)
	}
}
