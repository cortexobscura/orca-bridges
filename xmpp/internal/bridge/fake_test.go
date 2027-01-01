package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

const (
	botID  = "00000000-0000-4000-8000-000000000001"
	chatID = "00000000-0000-4000-8000-000000000002"
	boxID  = "term_00000000-0000-4000-8000-000000000003"

	password = "fake-password-1"

	kali    = "kali@chat.test"
	alice   = "alice@chat.test"
	bob     = "bob@chat.test"
	mallory = "mallory@chat.test"
)

func offline() error { return &orca.Error{Code: "runtime_unavailable", Unsent: true} }

// an el is an element of xml.
type el struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Nodes   []el       `xml:",any"`
	Text    string     `xml:",chardata"`
}

func (e *el) attr(name string) string {
	for _, a := range e.Attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// find gives the first element with this name, on any level, or nil.
func (e *el) find(name string) *el {
	for i := range e.Nodes {
		n := &e.Nodes[i]
		if n.XMLName.Local == name {
			return n
		}
		if n = n.find(name); n != nil {
			return n
		}
	}
	return nil
}

// stored is one message in the archive of the bot. id is the time in microseconds.
type stored struct {
	id                    int64
	from, to, name, inner string
}

// fakeServer is a server with the account of the bot, after the login. It stays when a
// bridge ends. Its clock is skew before the one of the bridge.
type fakeServer struct {
	t    *testing.T
	skew time.Duration

	mu      sync.Mutex
	archive []stored
	conn    *serverConn // the session of the bot
	logins  int
	tries   int             // also those that fail
	wire    strings.Builder // all that the bot sent
	lists   map[string]string
	def     string // the default privacy list
	// refuse is an error for a login, and deny the condition for an iq with this namespace.
	refuse error
	deny   map[string]string
	prefs  string // of the archive. it keeps nothing when this is not "always"
	never  string // who is left out
	stuck  bool   // the archive takes an order to turn it on, and does nothing
	quiet  bool   // no live messages come
	stored string // what comes each time when the bot goes online
	rate   int    // of bytes in a second, see slowly
	early  string // alice writes it right before the bot is online, and it never comes live
	// noAfter makes the archive refuse each look that starts later than this, with noWhy.
	noAfter time.Time
	noWhy   string
	sent    int // messages of the bot to others, also the lost ones
	pings   int
	// fault says what happens to a message of the bot: "" is nothing, "lost" keeps it and ends
	// the connection, "cut" ends it before, and "mute" keeps it and says nothing more.
	fault func(n int) string
	// onEnable runs when the bot turned the archive on.
	onEnable func()
	// onSend runs when a message of the bot comes.
	onSend func()
}

// serverConn is the side of the server of one connection.
type serverConn struct {
	net.Conn
	out    chan string
	online bool
	mute   bool
	once   sync.Once
}

func (c *serverConn) send(text string) {
	if !c.mute {
		c.out <- text
	}
}

func (c *serverConn) end() { c.once.Do(func() { close(c.out) }) }

func newServer(t *testing.T) *fakeServer {
	return &fakeServer{t: t, lists: map[string]string{}, deny: map[string]string{}, prefs: "always", skew: 3 * time.Hour}
}

func (f *fakeServer) set(change func()) { f.mu.Lock(); defer f.mu.Unlock(); change() }

func (f *fakeServer) now() time.Time { return time.Now().Add(f.skew) }

// keep puts a message into the archive.
func (f *fakeServer) keep(at time.Time, from, to, name, inner string) stored {
	s := stored{id: at.UnixMicro(), from: from, to: to, name: name, inner: inner}
	if f.prefs != "always" {
		return s
	}
	for at == f.now() && slices.ContainsFunc(f.archive, func(o stored) bool { return o.id == s.id }) {
		s.id++ // the clock of the test can stand still
	}
	f.archive = append(f.archive, s)
	slices.SortStableFunc(f.archive, func(a, b stored) int { return int(a.id - b.id) })
	return s
}

// login is the place of chat.Login.
func (f *fakeServer) login(_ context.Context, on func(*chat.Node)) (*chat.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tries++
	if f.refuse != nil {
		return nil, f.refuse
	}
	f.logins++
	f.drop("<stream:error xmlns:stream='http://etherx.jabber.org/streams'><conflict xmlns='urn:ietf:params:xml:ns:xmpp-streams'/></stream:error>")
	a, b := net.Pipe()
	c := &serverConn{Conn: b, out: make(chan string, 100000)}
	f.conn = c
	go func() {
		for text := range c.out {
			if f.slowly(b, text) != nil {
				break
			}
		}
		_ = b.Close()
	}()
	go f.serve(c)
	return chat.Open(a, kali, resource, on), nil
}

// drop ends the present connection, with a last word.
func (f *fakeServer) drop(word string) {
	if f.conn != nil {
		if word != "" {
			f.conn.send(word)
		}
		f.conn.end()
		f.conn = nil
	}
}

func (f *fakeServer) serve(c *serverConn) {
	d := xml.NewDecoder(c)
	d.DefaultSpace = "jabber:client"
	for {
		var n el
		if err := d.Decode(&n); err != nil {
			break
		}
		f.mu.Lock()
		if f.conn == c {
			f.handle(c, &n)
		}
		f.mu.Unlock()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conn == c {
		f.conn = nil
		c.end()
	}
	_ = c.Close()
}

func (f *fakeServer) handle(c *serverConn, n *el) {
	raw, _ := xml.Marshal(n)
	f.wire.Write(raw)
	f.wire.WriteByte('\n')
	switch n.XMLName.Local {
	case "presence":
		if n.attr("type") == "" {
			if f.early != "" {
				f.keep(f.now(), alice+"/phone", kali, chat.ID(), "<body>"+f.early+"</body>")
				f.early = ""
			}
			c.online = true
			if f.stored != "" {
				c.send(f.stored)
			}
		}
	case "message":
		to, name := n.attr("to"), n.attr("id")
		inner := ""
		if body := n.find("body"); body != nil {
			inner = "<body>" + chat.Escape(body.Text) + "</body>"
		}
		if to == kali {
			f.keep(f.now(), kali+"/"+resource, to, name, inner)
			return
		}
		f.sent++
		if f.onSend != nil {
			f.onSend()
		}
		fault := ""
		if f.fault != nil {
			fault = f.fault(f.sent)
		}
		if fault != "cut" {
			f.keep(f.now(), kali+"/"+resource, to, name, inner)
		}
		switch fault {
		case "cut", "lost":
			f.drop("")
		case "mute":
			c.mute = true
		}
	case "iq":
		f.iq(c, n)
	}
}

func (f *fakeServer) iq(c *serverConn, n *el) {
	if len(n.Nodes) == 0 {
		return
	}
	q := &n.Nodes[0]
	space, answer := q.XMLName.Space, ""
	if space == "urn:xmpp:ping" {
		f.pings++
	}
	key := space + " " + q.XMLName.Local
	if no := f.deny[key]; no != "" {
		c.send(fmt.Sprintf("<iq type='error' id='%s'><error type='cancel'><%s xmlns='urn:ietf:params:xml:ns:xmpp-stanzas'/></error></iq>", n.attr("id"), no))
		return
	}
	switch key {
	case "urn:xmpp:mam:2 prefs":
		if n.attr("type") == "set" {
			if no := f.deny["set prefs"]; no != "" {
				c.send(fmt.Sprintf("<iq type='error' id='%s'><error type='cancel'><%s xmlns='urn:ietf:params:xml:ns:xmpp-stanzas'/></error></iq>", n.attr("id"), no))
				return
			}
			if !f.stuck {
				f.prefs = q.attr("default")
			}
			if f.onEnable != nil {
				f.onEnable()
			}
		}
		answer = "<prefs xmlns='urn:xmpp:mam:2' default='" + f.prefs + "'><always/><never>" + f.never + "</never></prefs>"
	case "urn:xmpp:mam:2 query":
		if answer = f.page(c, q); answer == "" {
			c.send(fmt.Sprintf("<iq type='error' id='%s'><error type='cancel'><%s xmlns='urn:ietf:params:xml:ns:xmpp-stanzas'/></error></iq>", n.attr("id"), f.noWhy))
			return
		}
	case "jabber:iq:privacy query":
		answer = f.privacy(n.attr("type"), q)
	}
	c.send(fmt.Sprintf("<iq type='result' id='%s' from='%s'>%s</iq>", n.attr("id"), n.attr("to"), answer))
}

func (f *fakeServer) privacy(kind string, q *el) string {
	const open = "<query xmlns='jabber:iq:privacy'>"
	switch list := q.find("list"); {
	case kind == "get" && list == nil:
		all := ""
		if f.def != "" {
			all = "<default name='" + f.def + "'/>"
		}
		for name := range f.lists {
			all += "<list name='" + name + "'/>"
		}
		return open + all + "</query>"
	case kind == "get":
		return open + "<list name='" + list.attr("name") + "'>" + f.lists[list.attr("name")] + "</list></query>"
	case list != nil:
		items := ""
		for _, i := range list.Nodes {
			items += fmt.Sprintf("<item type='%s' value='%s' action='%s' order='%s'/>", i.attr("type"), i.attr("value"), i.attr("action"), i.attr("order"))
		}
		f.lists[list.attr("name")] = strings.ReplaceAll(items, "type='' value='' ", "")
	case q.find("default") != nil:
		f.def = q.find("default").attr("name")
	}
	return ""
}

func (f *fakeServer) page(c *serverConn, q *el) string {
	fields := map[string]string{}
	for _, v := range q.Nodes[0].Nodes {
		fields[v.attr("var")] = v.Nodes[0].Text
	}
	start, _ := time.Parse(time.RFC3339, fields["start"])
	if !f.noAfter.IsZero() && start.After(f.noAfter) {
		return ""
	}
	most, _ := strconv.Atoi(q.find("max").Text)
	after := int64(-1)
	if a := q.find("after"); a != nil {
		after, _ = strconv.ParseInt(a.Text, 10, 64)
	}
	bare := func(s string) string { s, _, _ = strings.Cut(s, "/"); return s }
	var found []stored
	for _, s := range f.archive {
		other := bare(s.from)
		if other == kali {
			other = bare(s.to)
		}
		if (other == fields["with"] || fields["with"] == "") && s.id > after && !time.UnixMicro(s.id).Before(start) {
			found = append(found, s)
		}
	}
	complete := len(found) <= most
	if q.find("before") != nil {
		found = found[max(0, len(found)-most):]
	}
	for _, s := range found[:min(most, len(found))] {
		c.send(fmt.Sprintf("<message from='%s' to='%s/%s'><result xmlns='urn:xmpp:mam:2' queryid='%s' id='%d'><forwarded xmlns='urn:xmpp:forward:0'><delay xmlns='urn:xmpp:delay' stamp='%s'/>"+
			"<message xmlns='jabber:client' type='chat' from='%s' to='%s' id='%s'>%s</message></forwarded></result></message>",
			kali, kali, resource, q.attr("queryid"), s.id, time.UnixMicro(s.id).UTC().Format(time.RFC3339Nano), s.from, s.to, chat.Escape(s.name), s.inner))
	}
	count := 0
	if fields["with"] == "" {
		count = len(f.archive)
	}
	return fmt.Sprintf("<fin xmlns='urn:xmpp:mam:2' complete='%v'><set xmlns='http://jabber.org/protocol/rsm'><count>%d</count></set></fin>", complete, count)
}

// write is a message to the bot from now.
func (f *fakeServer) write(from, text string) {
	f.stanza(from, "<body>"+chat.Escape(text)+"</body>")
}

func (f *fakeServer) stanza(from, inner string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lists[f.def] != "" && !strings.Contains(f.lists[f.def], "'"+from+"'") {
		return
	}
	s := f.keep(f.now(), from+"/phone", kali, chat.ID(), inner)
	if f.conn != nil && f.conn.online && !f.quiet {
		f.conn.send(fmt.Sprintf("<message type='chat' from='%s' to='%s' id='%s'>%s</message>", s.from, kali, s.name, inner))
	}
}

// old is a message from some time ago.
func (f *fakeServer) old(from, text string, ago time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keep(f.now().Add(-ago), from+"/phone", kali, chat.ID(), "<body>"+chat.Escape(text)+"</body>")
}

// expire takes away what is older than this, as the server does each day.
func (f *fakeServer) expire(age time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	end := f.now().Add(-age).UnixMicro()
	f.archive = slices.DeleteFunc(f.archive, func(s stored) bool { return s.id < end })
}

// live sends xml to the session of the bot, if there is one.
func (f *fakeServer) live(text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conn != nil {
		f.conn.send(text)
	}
}

// got has what the owners have from the bot, in order, such as "alice: hi".
func (f *fakeServer) got() (all []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.archive {
		if strings.HasPrefix(s.from, kali) && s.to != kali {
			var b el
			if err := xml.Unmarshal([]byte(s.inner), &b); err != nil {
				f.t.Error(err)
			}
			name, _, _ := strings.Cut(s.to, "@chat.test")
			all = append(all, name+": "+b.Text)
		}
	}
	return all
}

func (f *fakeServer) count(n *int) int { f.mu.Lock(); defer f.mu.Unlock(); return *n }

// fakeOrca has one bot, whose answer is reply. It keeps all when a bridge ends.
type fakeOrca struct {
	mu     sync.Mutex
	bodies []string
	mail   []orca.Message
	read   int
	news   chan struct{}
	gone   bool // the mailbox
	made   int
	looks  int // for the mailbox
	turn   orca.Turn
	// find and send are errors, and hang makes a send wait for the end of the test.
	find, send error
	hang       chan struct{}
	reply      func(n int) string
	notice     string // in place of an answer
	onSend     func()
	turnsErr   error
}

func newOrca() *fakeOrca { return &fakeOrca{news: make(chan struct{}, 1000), gone: true} }

func (o *fakeOrca) set(f func()) { o.mu.Lock(); defer o.mu.Unlock(); f() }

func (o *fakeOrca) CheckTerminal(context.Context, string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.looks++
	if o.find == nil && o.gone {
		return orca.ErrClosed
	}
	return o.find
}

func (o *fakeOrca) CreateTerminal(context.Context, string, string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.looks++
	if o.find != nil {
		return "", o.find
	}
	o.gone = false
	o.made++
	return boxID[:len(boxID)-1] + strconv.Itoa(2+o.made), nil
}

func (o *fakeOrca) Chats(context.Context, string) ([]orca.Chat, error) {
	return []orca.Chat{{ID: chatID}}, nil
}

func (o *fakeOrca) Send(ctx context.Context, _, bot, to, _, body string) (orca.Sent, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if bot != botID || to != chatID && to != orca.NewChat {
		return orca.Sent{}, errors.New("wrong place")
	}
	o.bodies = append(o.bodies, body)
	if o.onSend != nil {
		o.onSend()
	}
	if o.hang != nil {
		<-o.hang
		return orca.Sent{}, ctx.Err()
	}
	if o.send != nil {
		return orca.Sent{}, o.send
	}
	n := len(o.bodies)
	id := "msg_" + strconv.Itoa(n)
	if o.reply != nil {
		o.write(id, o.reply(n))
	} else if o.notice != "" {
		o.note(id, o.notice)
	}
	return orca.Sent{ID: id, Chat: chatID}, nil
}

func (o *fakeOrca) note(question, body string) {
	p, _ := json.Marshal(map[string]string{"botRequestNotice": question})
	o.add(orca.Message{ID: "msg_n" + question, From: "orca_session_id:" + chatID, ThreadID: question, Body: body, Payload: string(p)})
}

func (o *fakeOrca) write(question, body string) {
	o.add(orca.Message{ID: "msg_a" + strconv.Itoa(len(o.mail)), From: "orca_session_id:" + chatID, ThreadID: question, Body: body,
		Payload: `{"requestId":"` + question + `","botAnswer":{}}`})
}

func (o *fakeOrca) add(m orca.Message) {
	o.mail = append(o.mail, m)
	o.news <- struct{}{}
}

func (o *fakeOrca) answer(question, body string) { o.set(func() { o.write(question, body) }) }

func (o *fakeOrca) Wait(ctx context.Context, _ string, d time.Duration) ([]orca.Message, error) {
	for end := time.After(d); ; {
		o.mu.Lock()
		fresh := o.mail[o.read:]
		o.read = len(o.mail)
		o.mu.Unlock()
		if len(fresh) > 0 {
			return fresh, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-end:
			return nil, nil
		case <-o.news:
		}
	}
}

func (o *fakeOrca) All(context.Context, string) ([]orca.Message, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.read = len(o.mail)
	return slices.Clone(o.mail), nil
}

func (o *fakeOrca) Turns(_ context.Context, _ string, ids ...string) (map[string]orca.Turn, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.turnsErr != nil {
		return nil, o.turnsErr
	}
	turns := map[string]orca.Turn{}
	for _, id := range ids {
		turns[id] = o.turn
	}
	return turns, nil
}

// texts are what the bot was asked, in order.
func (o *fakeOrca) texts() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var all []string
	for _, b := range o.bodies {
		lines := strings.Split(strings.TrimSpace(b), "\n")
		var d struct{ Text string }
		_ = json.Unmarshal([]byte(lines[len(lines)-1]), &d)
		all = append(all, d.Text)
	}
	return strings.Join(all, " / ")
}

type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
	on  func(line string) // at the moment of the line
}

func (l *logs) Write(p []byte) (int, error) {
	if l.on != nil {
		l.on(string(p))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// end is the last part of the log.
func (l *logs) end() string { s := l.String(); return s[max(0, len(s)-4000):] }

func (l *logs) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }

// slowly writes to the bot, and not more than rate bytes in a second when there is a rate.
func (f *fakeServer) slowly(to net.Conn, text string) (err error) {
	rate := f.count(&f.rate)
	if rate == 0 {
		_, err = to.Write([]byte(text))
		return err
	}
	for part := range slices.Chunk([]byte(text), rate) {
		time.Sleep(time.Duration(len(part)) * time.Second / time.Duration(rate))
		if _, err = to.Write(part); err != nil {
			return err
		}
	}
	return nil
}

// world is what stays when a bridge ends: the server, Orca and the state file.
type world struct {
	t      *testing.T
	cfg    Config
	server *fakeServer
	orca   *fakeOrca
	log    *logs
	stop   func() error
}

// in runs a test with a fake clock: the time goes on when all goroutines wait.
func in(t *testing.T, test func(t *testing.T, w *world)) {
	t.Helper()
	t.Parallel()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		w := &world{t: t, server: newServer(t), orca: newOrca(), log: &logs{}, stop: func() error { return nil },
			cfg: Config{Account: kali, Owners: []string{alice, bob}, Bot: botID, Chat: orca.NewChat, TLS: direct,
				PasswordFile: "/password", Workspace: "/work", StateFile: filepath.Join(dir, "state.json"), OrcaBin: "/orca"}}
		if err := w.cfg.validate(); err != nil {
			t.Fatal(err)
		}
		w.orca.reply = func(n int) string { return fmt.Sprint("answer ", n) }
		// the account is not a new one.
		w.server.old(mallory, "old", 100*24*time.Hour)
		test(t, w)
		_ = w.stop()
	})
}

func (w *world) bridge() *Bridge {
	b := newBridge(w.cfg, password, w.server.login, w.orca, slog.New(slog.NewTextHandler(w.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	b.write = statefile.Writer{Sync: func(*os.File) error { return nil }}.Save // no crash of the computer here
	return b
}

// start runs a bridge until w.stop or the end of the test.
func (w *world) start(change ...func(*Bridge)) {
	b := w.bridge()
	for _, f := range change {
		f(b)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	w.stop = sync.OnceValue(func() error { cancel(); return <-done })
	w.t.Cleanup(func() { _ = w.stop() })
}

// ready starts a bridge and waits until it is online.
func (w *world) ready(change ...func(*Bridge)) {
	w.t.Helper()
	n := strings.Count(w.log.String(), "msg=online")
	w.start(change...)
	w.until("the login", func() bool { return strings.Count(w.log.String(), "msg=online") > n })
}

// ends runs a bridge that must end by itself with a Stop, and gives its error.
func (w *world) ends() error {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), 10*time.Minute)
	defer cancel()
	err := w.bridge().Run(ctx)
	if !errors.As(err, new(Stop)) || ctx.Err() != nil {
		w.t.Fatalf("the bridge ends with %v\n%s", err, w.log)
	}
	return err
}

// until waits for three minutes of the fake clock.
func (w *world) until(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(3 * time.Minute); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("this did not happen: %s\nthe owners have: %.2000q\nthe bot has: %.1000s\nthe log:\n%s", what, w.server.got(), w.orca.texts(), w.log.end())
		}
	}
}

// untilGot waits until the owners have exactly these messages, and nothing waits.
func (w *world) untilGot(want ...string) {
	w.t.Helper()
	w.until(fmt.Sprintf("the owners have %.1000q", want), func() bool { return slices.Equal(w.server.got(), want) })
	w.until("an empty outbox", func() bool { return len(w.state().Outbox) == 0 })
}

func (w *world) untilAsked(want string) {
	w.t.Helper()
	w.until("the bot has "+want, func() bool { return w.orca.texts() == want })
}

func (w *world) untilLog(want string) {
	w.t.Helper()
	w.until("a line in the log: "+want, func() bool { return strings.Contains(w.log.String(), want) })
}

func (w *world) state() state {
	w.t.Helper()
	s, err := loadState(w.cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

// save writes the state of an earlier run, which knew both owners for a day.
func (w *world) save(s state) {
	w.t.Helper()
	s.Version, s.Account = stateVersion, kali
	w.server.old(kali, "", 48*time.Hour) // each login leaves one
	if s.Owners == nil {
		from := w.server.now().Add(-48 * time.Hour)
		s.Owners = map[string]owner{}
		for _, o := range w.cfg.Owners {
			s.Owners[o] = owner{From: from, Inbox: chat.Inbox{With: o, Time: from}}
		}
	}
	if err := (statefile.Writer{Sync: (*os.File).Sync}).Save(w.cfg.StateFile, s); err != nil {
		w.t.Fatal(err)
	}
}
