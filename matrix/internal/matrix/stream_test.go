package matrix

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"maunium.net/go/mautrix/id"
)

func skimmed(t *testing.T, in string) string {
	t.Helper()
	whole, err := io.ReadAll(&skim{from: strings.NewReader(in)})
	if err != nil {
		t.Fatal(err)
	}
	// it must not matter where the parts of an answer end.
	parts := iotest.OneByteReader(strings.NewReader(in))
	if len(in) > 10_000 {
		parts = iotest.HalfReader(strings.NewReader(in))
	}
	if got, err := io.ReadAll(&skim{from: parts}); err != nil || string(got) != string(whole) {
		t.Errorf("in parts it is another one: %v", err)
	}
	return string(whole)
}

func TestSkim(t *testing.T) {
	long := strings.Repeat("x", maxText)
	deep := strings.Repeat("[", maxDepth)
	flat := strings.Repeat("]", maxDepth)
	for _, one := range []struct{ what, in, want string }{
		{"nothing to do", `{"a":"[[[{\"","b":[1,{"c":"\\"}], "d":"\u00e9 \n"}`, `{"a":"[[[{\"","b":[1,{"c":"\\"}], "d":"\u00e9 \n"}`},
		{"spaces", "[ \n\t 1,\r\n\r\n2]", "[ 1, 2]"},
		{"too deep", deep + `["]",{"a":"\""}],2` + flat, deep + `null,2` + flat},
		{"a text as long as it can be", `["` + long + `"]`, `["` + long + `"]`},
		{"a text that is too long", `["` + long + `yy\"y\\",1]`, `["` + long + `",1]`},
		{"it is cut before a sign", `["` + long[1:] + `\u00e9\"y",1]`, `["` + long[1:] + `\u00e9",1]`},
		{"many texts", `["` + long + `","` + long + `"]`, `["` + long + `","` + long + `"]`},
		{"many digits", "[" + strings.Repeat("7", 5000) + ",8]", "[" + strings.Repeat("7", maxDigits) + ",8]"},
		{"many numbers", strings.Repeat("123,", 5000), strings.Repeat("123,", 5000)},
	} {
		if got := skimmed(t, one.in); got != one.want {
			t.Errorf("%s: %d bytes and not %d", one.what, len(got), len(one.want))
		}
	}
}

func TestValue(t *testing.T) {
	for _, in := range []string{`1`, `"a\u00e9"`, `null`, `[]`, `{}`, `[1,"2",[3,{"a":1,"b":[],"a":{"c":null}}],true]`, `{"a":{"b":{"c":[[],[]]}},"d":-1.50e+3}`} {
		s := newStream(strings.NewReader("["+in+",7]"), maxKept)
		s.token()
		if got := string(s.value(len(in))); got != in || s.err != nil {
			t.Errorf("%s is %s now, %v", in, got, s.err)
		}
		if next := string(s.value(9)); next != "7" {
			t.Errorf("after %s comes %q", in, next)
		}
		s = newStream(strings.NewReader("["+in+",7]"), maxKept)
		s.token()
		if got := s.value(len(in) - 1); got != nil {
			t.Errorf("%s is too big", in)
		}
		if next := string(s.value(9)); next != "7" {
			t.Errorf("after %s, which is too big, comes %q", in, next)
		}
	}
}

// The real limit is for the live proof. With the race detector so much takes minutes
// on a slow computer. testUsed is what the bot can use for an answer, and each flood
// is bigger than the two.
const (
	testKept = 8 << 20
	testUsed = 6 << 20
)

// floods counts the servers of flood, so that each has a name of its own.
var floods atomic.Int64

// flood is a homeserver whose answer is made while it is read: head, n parts, tail.
// There is no network, because the bot would go on to read what is on its way while
// the memory is measured, and what it throws away in that time would count as used.
// How much that is depends on the computer. Here the bot waits in Read, so used is
// what it really holds.
func flood(t *testing.T, head string, n int, part func(i int) string, tail string) (c *Client, used func() int) {
	scheme := fmt.Sprint("flood", floods.Add(1))
	c = openTest(t, "https://example.org")
	c.http.HomeserverURL.Scheme = scheme
	c.pairing = &Pairing{Room: testRoom}
	c.http.Client.Transport = mended{owner: c.owner.String(), bot: c.http.UserID.String(), room: testRoom, most: testKept}
	heap := func() int {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int(m.HeapAlloc) // #nosec G115 -- a test
	}
	most, begin := 0, heap()
	http.DefaultTransport.(*http.Transport).RegisterProtocol(scheme, answers(func() io.Reader {
		return &parts{n: n + 2, part: func(i int) string {
			if i%(n/10+1) == 0 || i == n+1 {
				most = max(most, heap()-begin)
			}
			switch i {
			case 0:
				return head
			case n + 1:
				return tail
			}
			return part(i - 1)
		}}
	}))
	return c, func() int { return most }
}

// answers is a homeserver with no network.
type answers func() io.Reader

func (a answers) RoundTrip(ask *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(a()), Request: ask}, nil
}

// parts makes each part when the one before it is read.
type parts struct {
	n, next int
	part    func(i int) string
	rest    string
}

func (p *parts) Read(b []byte) (int, error) {
	for p.rest == "" {
		if p.next == p.n {
			return 0, io.EOF
		}
		p.rest = p.part(p.next)
		p.next++
	}
	n := copy(b, p.rest)
	p.rest = p.rest[n:]
	return n, nil
}

const (
	keyOfOwner  = `{"type":"m.room.encrypted","sender":"@owner:example.org","content":{"n":%d}}`
	textOfOwner = `"rooms":{"join":{"` + testRoom + `":{"timeline":{"events":[` + good + `]}}}}`
)

// However much a stranger sends, the answer is read to its end, and takes no memory.
func TestFlood(t *testing.T) {
	big := strings.Repeat("x", 60_000)
	tiny := strings.Repeat(`{"type":"m.room.encrypted","sender":"@stranger:example.org"},{},"x",`, 500)
	for what, one := range map[string]struct {
		n    int
		part string
		left int
	}{
		"messages":  {200, `{"type":"m.room.encrypted","sender":"@stranger:example.org","content":{"a":"` + big + `"}},`, 200},
		"tiny ones": {60, tiny, 3 * 500 * 60},
	} {
		c, used := flood(t, `{"next_batch":"next",`+textOfOwner+`,"to_device":{"events":[`+fmt.Sprintf(keyOfOwner, 1)+",", one.n,
			func(int) string { return one.part }, fmt.Sprintf(keyOfOwner, 2)+`]}}`)
		resp, err := c.http.SyncRequest(t.Context(), 0, "", "", false, "")
		if err != nil {
			t.Fatal(what, err)
		}
		if got := resp.ToDevice.Events; len(got) != 3 || got[0].Content.Raw["n"] != 1.0 || got[1].Content.Raw["n"] != 2.0 {
			t.Errorf("%s: %d messages to the device stay", what, len(got))
		}
		b, err := c.read(t.Context(), resp, true)
		if err != nil || b.LeftOut != one.left || len(b.Refused) != 1 || b.Refused[0].Event != "$good" {
			t.Errorf("%s: %+v, %v", what, b, err)
		}
		if used() > testUsed {
			t.Errorf("%s: the bot used %d MB", what, used()>>20)
		}
	}
	// one message with no end.
	c, used := flood(t, `{"next_batch":"next",`+textOfOwner+`,"to_device":{"events":[{"type":"m.room.encrypted","sender":"@owner:example.org","content":{"a":"`,
		250, func(int) string { return big }, `"}},`+fmt.Sprintf(keyOfOwner, 2)+`]}}`)
	if b, err := c.takes(t); err != nil || b.LeftOut != 1 || len(b.Refused) != 1 {
		t.Errorf("one with no end: %+v, %v", b, err)
	}
	if used() > testUsed {
		t.Errorf("one with no end: the bot used %d MB", used()>>20)
	}
}

// What stays of the messages to the device: all that can be a key of the owner.
func TestWhatStays(t *testing.T) {
	c, answer := badClient(t)
	event := func(kind, sender string, size int) string {
		return fmt.Sprintf(`{"type":%q,"sender":%q,"content":{"a":%q}}`, kind, sender, strings.Repeat("x", size))
	}
	for what, one := range map[string]struct {
		event string
		stays bool
	}{
		"a key of the owner":       {event("m.room.encrypted", "@owner:example.org", 9), true},
		"a big one":                {event("m.room.encrypted", "@owner:example.org", maxValue-200), true},
		"one that is too big":      {event("m.room.encrypted", "@owner:example.org", maxValue), false},
		"of a stranger":            {event("m.room.encrypted", "@stranger:example.org", 9), false},
		"of the bot":               {event("m.room.encrypted", "@bot:example.org", 9), false},
		"of nobody":                {`{"type":"m.room.encrypted","content":{}}`, false},
		"a key that is not sealed": {event("m.room_key", "@owner:example.org", 9), false},
		"with a fault":             {`{"type":"m.room.encrypted","sender":"@owner:example.org","content":5}`, false},
		"a stand-in":               {event(unreadable, "@owner:example.org", 9), false},
	} {
		*answer = `{"next_batch":"next","to_device":{"events":[` + one.event + `]}}`
		resp, err := c.http.SyncRequest(t.Context(), 0, "", "", false, "")
		if err != nil {
			t.Fatal(what, err)
		}
		if got := resp.ToDevice.Events; len(got) != 1 || (got[0].Type.Type != unreadable || got[0].Content.Raw["left_out"] == nil) != one.stays {
			t.Errorf("%s: %d stay", what, len(got))
		}
	}
	// a bot whose owner is not known keeps nothing.
	c.owner = ""
	*answer = `{"next_batch":"next","to_device":{"events":[{"type":"m.room.encrypted","content":{}}]}}`
	if resp, err := c.http.SyncRequest(t.Context(), 0, "", "", false, ""); err != nil || resp.ToDevice.Events[0].Type.Type != unreadable {
		t.Error("with no owner a message stays", err)
	}
}

// Anybody can invite the bot into many rooms, with as much state as they like.
func TestFloodOfInvites(t *testing.T) {
	big := strings.Repeat("x", 30_000)
	invite := func(room, sender string) string {
		return fmt.Sprintf(`%q:{"invite_state":{"events":[{"type":"m.room.topic","state_key":"","sender":"@x:example.org","content":{"topic":%q}},`+
			`{"type":"m.room.member","state_key":"@x:example.org","sender":"@owner:example.org","content":{}},`+
			`{"type":"m.room.member","state_key":"@bot:example.org","sender":%q,"content":{"membership":"invite","displayname":%[2]q}}]}},`, room, big, sender)
	}
	c, used := flood(t, `{"next_batch":"next","rooms":{"invite":{`, maxInvites+10, func(i int) string { return invite(fmt.Sprint("!", i), "@stranger:example.org") },
		invite("!wanted", "@stranger:example.org")+invite("!own", "@owner:example.org")+`"!last":{}}}}`)
	ctx := context.WithValue(t.Context(), wanted{}, "!wanted")
	resp, err := c.http.SyncRequest(ctx, 0, "", "", false, "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.read(t.Context(), resp, true)
	if err != nil || len(b.Invites) != maxInvites+2 || b.LeftOut != 10+1 {
		t.Fatalf("%d invites, %d left out, %v", len(b.Invites), b.LeftOut, err)
	}
	for _, want := range []Invite{{"!own", "@owner:example.org"}, {"!wanted", "@stranger:example.org"}, {"!0", "@stranger:example.org"}} {
		if !slices.Contains(b.Invites, want) {
			t.Errorf("%v is not there", want)
		}
	}
	if used() > testUsed {
		t.Errorf("the bot used %d MB", used()>>20)
	}
	// and as many that say that they are of the owner.
	c, _ = flood(t, `{"next_batch":"next","rooms":{"invite":{`, maxInvites+20, func(i int) string { return invite(fmt.Sprint("!", i), "@owner:example.org") }, `"!last":{}}}}`)
	if b, err = c.takes(t); err != nil || len(b.Invites) != maxInvites+1 {
		t.Errorf("%d invites of the owner, %v", len(b.Invites), err)
	}
}

// Anybody can sign the keys of the owner.
func TestFloodOfSignatures(t *testing.T) {
	big := strings.Repeat("x", 2000)
	signatures := func(user string) string { return fmt.Sprintf(`%q:{"ed25519:A":%q},`, user, big) }
	key := `{"user_id":"@owner:example.org","usage":["master"],"keys":{"ed25519:k":"k"},"signatures":{` + signatures("@owner:example.org")
	c, used := flood(t, `{"master_keys":{"@owner:example.org":`+key, 6000, func(i int) string { return signatures(fmt.Sprintf("@%d:example.org", i)) },
		signatures("@bot:example.org")+`"@last:example.org":{}}},"@x:example.org":`+key+`"@last:example.org":{}}}},"device_keys":{"@x:example.org":{},"@owner:example.org":{}}}`)
	got, err := c.query(t.Context(), c.owner)
	if err != nil {
		t.Fatal(err)
	}
	mine := got.MasterKeys[c.owner]
	if len(mine.Signatures) != 2 || mine.Signatures[c.owner][id.NewKeyID(id.KeyAlgorithmEd25519, "A")] != big || mine.Signatures[c.http.UserID] == nil || mine.Keys["ed25519:k"] != "k" {
		t.Errorf("the key is another one: %d signatures", len(mine.Signatures))
	}
	if len(got.MasterKeys) != 1 || len(got.DeviceKeys) != 1 {
		t.Error("there are keys of somebody else")
	}
	if used() > testUsed {
		t.Errorf("the bot used %d MB", used()>>20)
	}
}

// What only the homeserver can make too big ends with an error and not with all of
// the memory.
func TestTooBig(t *testing.T) {
	big := strings.Repeat("x", 500_000)
	c, used := flood(t, `{"next_batch":"next","to_device":{"events":[`, 24, func(int) string {
		return `{"type":"m.room.encrypted","sender":"@owner:example.org","content":{"a":"` + big + `"}},`
	}, `{}]}}`)
	_, err := c.takes(t)
	if !errors.Is(err, ErrBig) || Why(err) != ErrBig.Error() {
		t.Errorf("%v, %s", err, Why(err))
	}
	c, _ = flood(t, `{"joined_rooms":["`, 24, func(int) string { return big }, `"]}`)
	if _, err = c.http.JoinedRooms(t.Context()); !errors.Is(err, ErrBig) {
		t.Error("the rooms:", err)
	}
	if used() > 3*testKept {
		t.Errorf("the bot used %d MB", used()>>20)
	}
}

// The log says that an answer could not be read, and not that it had the status 200.
func TestBrokenAnswer(t *testing.T) {
	c, answer := badClient(t)
	for _, *answer = range []string{"", "x", "5", "[]", `{"next_batch":"next"`, `{"next_batch":"next"}{`, `{"next_batch":"next","to_device":{"events":[{]}}`} {
		if _, err := c.http.SyncRequest(t.Context(), 0, "", "", false, ""); !errors.Is(err, ErrAnswer) || Why(err) != ErrAnswer.Error() {
			t.Errorf("%s: %v", *answer, err)
		}
		if *answer == "[]" || strings.HasPrefix(*answer, "{") {
			continue
		}
		if _, err := c.http.JoinedRooms(t.Context()); err == nil || Why(err) != ErrAnswer.Error() {
			t.Errorf("the rooms, %s: %v", *answer, Why(err))
		}
	}
	*answer = "{}"
	if _, err := c.http.State(t.Context(), testRoom); !errors.Is(err, ErrAnswer) {
		t.Error("the state:", err)
	}
	*answer = "[]"
	if _, err := c.http.Messages(t.Context(), testRoom, "a", "", 'b', nil, 1); !errors.Is(err, ErrAnswer) {
		t.Error("a gap:", err)
	}
	if _, err := c.query(t.Context(), c.owner); !errors.Is(err, ErrAnswer) {
		t.Error("the keys:", err)
	}
}

// A slow answer is read to its end, and one that stands still is not waited for.
func TestStandsStill(t *testing.T) {
	const still = 300 * time.Millisecond
	var kind atomic.Value
	kind.Store("")
	done := make(chan bool)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		how := kind.Load()
		wait := func(d time.Duration) {
			w.(http.Flusher).Flush()
			select {
			case <-time.After(d):
			case <-done:
			case <-r.Context().Done():
			}
		}
		switch how {
		case "no answer":
			<-r.Context().Done()
			return
		case "asked to wait":
			select {
			case <-time.After(2 * still):
			case <-r.Context().Done():
			}
		}
		_, _ = io.WriteString(w, `{"next_batch":"next"`)
		if how == "stops" {
			wait(time.Minute)
		}
		for range 8 {
			if how == "slow" {
				wait(still / 3)
			}
			_, _ = io.WriteString(w, " ")
		}
		_, _ = io.WriteString(w, `}`)
	}))
	defer server.Close()
	defer close(done)
	c := openTest(t, server.URL)
	if c.http.Client.Timeout != 0 {
		t.Error("the library ends an answer that takes long")
	}
	c.http.Client.Transport = mended{owner: "@owner:example.org", still: still}
	for name, good := range map[string]bool{"": true, "slow": true, "asked to wait": true, "stops": false, "no answer": false} {
		kind.Store(name)
		wait := 0
		if name == "asked to wait" {
			wait = int((3 * still).Milliseconds())
		}
		begin := time.Now()
		_, err := c.http.SyncRequest(t.Context(), wait, "", "", false, "")
		if (err == nil) != good || time.Since(begin) > 10*still {
			t.Errorf("%s: %v after %v", name, err, time.Since(begin))
		}
		if !good && (!errors.Is(err, context.DeadlineExceeded) || Why(err) != "the homeserver gave no answer in time") {
			t.Errorf("%s: %v", name, Why(err))
		}
	}
	// a stop of the program is not that.
	kind.Store("no answer")
	ctx, cancel := context.WithTimeoutCause(t.Context(), still/3, errors.New("stop"))
	defer cancel()
	if _, err := c.http.SyncRequest(ctx, 0, "", "", false, ""); err == nil || errors.Is(err, errStill) {
		t.Error("a stop:", err)
	}
}

// A line that breaks is no fault of the answer.
func TestCutLine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, `{"next_batch":"next"`)
	}))
	defer server.Close()
	c := openTest(t, server.URL)
	if _, err := c.http.SyncRequest(t.Context(), 0, "", "", false, ""); !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, ErrAnswer) {
		t.Error(err)
	}
	// not each kind of line gives the cause of its end.
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errStill)
	if err := why(ctx, context.Canceled); !errors.Is(err, errStill) {
		t.Error(err)
	}
}

// The bot must not take a room for left, only because there are so many invites.
func TestLeaveAmongMany(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/leave"):
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"errcode":"M_FORBIDDEN"}`)
		case strings.HasSuffix(r.URL.Path, "/joined_rooms"):
			_, _ = io.WriteString(w, `{"joined_rooms":[]}`)
		default:
			var all []string
			for i := range 2 * maxInvites {
				all = append(all, fmt.Sprintf(`"!%d":{}`, i))
			}
			_, _ = io.WriteString(w, `{"next_batch":"next","rooms":{"invite":{`+strings.Join(all, ",")+`}}}`)
		}
	}))
	defer server.Close()
	c := openTest(t, server.URL)
	if err := c.Leave(t.Context(), fmt.Sprint("!", 2*maxInvites-1)); err == nil {
		t.Error("the last invite counts as left")
	}
	if err := c.Leave(t.Context(), "!nowhere"); err != nil {
		t.Error("a room that is not there:", err)
	}
}

// The library refuses a key that has one field two times, so it does not get in.
func TestTwiceInAKey(t *testing.T) {
	c, answer := badClient(t)
	*answer = `{"device_keys":{"@owner:example.org":{"A":{"device_id":"A","device_id":"A"},"B":{"device_id":"B","signatures":{},"signatures":{}},"C":{"device_id":"C","signatures":{}}}}}`
	got, err := c.query(t.Context(), c.owner)
	if err != nil || len(got.DeviceKeys[c.owner]) != 1 || got.DeviceKeys[c.owner]["C"].DeviceID != "C" {
		t.Errorf("%+v, %v", got, err)
	}
}
