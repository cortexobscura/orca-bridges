package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/irc/internal/chat"
	"github.com/cortexobscura/orca-bridges/irc/internal/mail"
	"github.com/cortexobscura/orca-bridges/irc/internal/split"
)

const (
	botID  = "00000000-0000-4000-8000-000000000001"
	chatID = "00000000-0000-4000-8000-000000000002"
	boxID  = "term_00000000-0000-4000-8000-000000000003"

	password = "fake-password-1"
)

func offline() error { return &orca.Error{Code: "runtime_unavailable", Unsent: true} }

// sent is a message of the bot that the server has.
type sent struct{ owner, ref, text string }

// fakeRoom is a server with its history, and the connection to it. It stays when a
// bridge ends.
type fakeRoom struct {
	mu     sync.Mutex
	news   chan struct{}
	events []chat.Event
	info   chat.Info
	online bool
	shut   bool // the server cannot be reached
	ended  chan error

	history []mail.Mail
	last    time.Time
	out     []sent
	tries   int
	reads   int
	asks    int
	// These decide about a send, a read and a look, when they are set.
	send func(s sent) (kept bool, err error)
	read func(owner string) error
	find func() error
	page int
	loop bool // each page says that the same one follows
	// ahead moves the clock of the server. Only a test by hand can change it.
	ahead time.Duration
}

func newRoom() *fakeRoom {
	return &fakeRoom{news: make(chan struct{}, 1), ended: make(chan error, 1), page: 2,
		info: chat.Info{Start: "one", History: chat.OnDisk, AlwaysOn: true, Closed: true}}
}

func (r *fakeRoom) Run(ctx context.Context) error {
	r.mu.Lock()
	shut := r.shut
	r.mu.Unlock()
	if !shut {
		r.connect()
	}
	select {
	case <-ctx.Done():
		r.mu.Lock()
		defer r.mu.Unlock()
		r.online, r.events = false, nil // what nobody took is lost with the process
		return nil
	case err := <-r.ended:
		return err
	}
}

func (r *fakeRoom) tell(e chat.Event) {
	r.events = append(r.events, e)
	select {
	case r.news <- struct{}{}:
	default:
	}
}

func (r *fakeRoom) event(e chat.Event) { r.mu.Lock(); defer r.mu.Unlock(); r.tell(e) }

func (r *fakeRoom) connect() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.online = true
	info := r.info
	r.tell(chat.Event{Online: &info})
}

func (r *fakeRoom) disconnect() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.online = false
	r.tell(chat.Event{Offline: errors.New("the cable")})
}

func (r *fakeRoom) News() <-chan struct{} { return r.news }
func (r *fakeRoom) Take() []chat.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	all := r.events
	r.events = nil
	return all
}
func (r *fakeRoom) Now() time.Time { return time.Now().Round(0).Add(r.ahead) }

func (r *fakeRoom) Limits(string) (split.Limits, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.online {
		return split.Limits{}, chat.ErrOffline
	}
	return split.Limits{Line: 400, Bytes: 1000, Lines: 10}, nil
}

func (r *fakeRoom) Send(_ context.Context, owner, ref string, pieces []split.Piece) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.online {
		return chat.ErrOffline
	}
	r.tries++
	s := sent{owner, ref, split.Join(pieces)}
	kept, err := true, error(nil)
	if r.send != nil {
		kept, err = r.send(s)
	}
	if kept {
		r.out = append(r.out, s)
	}
	return err
}

func (r *fakeRoom) After(_ context.Context, owner, from string) (chat.Page, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads++
	if !r.online {
		return chat.Page{}, chat.ErrOffline
	}
	if r.read != nil {
		if err := r.read(owner); err != nil {
			return chat.Page{}, err
		}
	}
	// after the message with this id, or after a time
	id, byID := strings.CutPrefix(from, "msgid=")
	at, err := time.Parse("timestamp="+mail.TimeForm, from)
	if err != nil && !byID {
		return chat.Page{}, err
	}
	var p chat.Page
	passed := false
	for _, m := range r.history {
		if m.Account != owner {
			continue
		}
		if byID && !passed || !byID && !m.Time.After(at) {
			passed = passed || m.ID == id
			continue
		}
		if len(p.Mails) == r.page {
			last := p.Mails[r.page-1]
			if p.Next = mail.Timestamp(last.Time.Add(-time.Millisecond)); last.Time.Equal(p.Mails[0].Time) {
				p.Next = "msgid=" + last.ID
			}
			break
		}
		p.Mails = append(p.Mails, m)
	}
	if r.loop {
		p.Next = from
	}
	return p, nil
}

func (r *fakeRoom) Find(_ context.Context, owner, ref string, _ time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.find != nil {
		return false, r.find()
	}
	return slices.ContainsFunc(r.out, func(s sent) bool { return s.owner == owner && s.ref == ref }), nil
}

// write is a message of an owner. The history has it, and also the bridge when it is
// connected and hears it.
func (r *fakeRoom) write(owner, text string, heard bool) mail.Mail {
	return r.writeAt(owner, text, heard, r.Now())
}

func (r *fakeRoom) writeAt(owner, text string, heard bool, at time.Time) mail.Mail {
	r.mu.Lock()
	defer r.mu.Unlock()
	at = at.Truncate(time.Millisecond)
	if !at.After(r.last) && time.Since(at) < time.Minute {
		at = r.last.Add(time.Millisecond)
	}
	r.last = at
	m := mail.Mail{Account: owner, Nick: owner, To: "kali", Text: text, ID: fmt.Sprint("id", len(r.history)), Time: at}
	r.history = append(r.history, m)
	if r.online && heard {
		r.tell(chat.Event{Mail: &m})
	}
	return m
}

func (r *fakeRoom) got() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var all []string
	for _, s := range r.out {
		all = append(all, s.owner+": "+s.text)
	}
	return strings.Join(all, "\n")
}

func (r *fakeRoom) set(f func()) { r.mu.Lock(); defer r.mu.Unlock(); f() }

func (r *fakeRoom) count(n *int) int { r.mu.Lock(); defer r.mu.Unlock(); return *n }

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
func (l *logs) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }

// world is what stays when a bridge ends: the server, Orca and the state file.
type world struct {
	t    *testing.T
	cfg  Config
	room *fakeRoom
	orca *fakeOrca
	log  *logs
	stop func() error
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, room: newRoom(), orca: newOrca(), log: &logs{},
		cfg: Config{Server: "irc.example.org:6697", Account: "kali", Owners: []string{"alice", "bob"}, Bot: botID, Chat: orca.NewChat,
			PasswordFile: "/password", Workspace: "/work", StateFile: filepath.Join(t.TempDir(), "state.json"), OrcaBin: "/orca"}}
	if err := w.cfg.validate(); err != nil {
		t.Fatal(err)
	}
	w.orca.reply = func(n int) string { return fmt.Sprint("answer ", n) }
	return w
}

func (w *world) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(w.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// start runs a bridge with short times, until w.stop or the end of the test.
func (w *world) start(change ...func(*Bridge)) {
	w.t.Helper()
	b := newBridge(w.cfg, password, w.room, w.orca, w.logger())
	b.tick, b.retryMin, b.mailWait, b.lookWait, b.lostWait = 5*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond, 20*time.Millisecond, 10*time.Millisecond
	for _, f := range change {
		f(b)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	w.stop = sync.OnceValue(func() error { cancel(); return <-done })
	w.t.Cleanup(func() { _ = w.stop() })
}

func (w *world) until(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(8 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("this did not happen: %s\nthe owners have:\n%s\nthe bot has: %s\nthe log:\n%s", what, w.room.got(), w.orca.texts(), w.log)
		}
	}
}

// untilRoom waits until the owners have exactly these messages.
func (w *world) untilRoom(want ...string) {
	w.t.Helper()
	w.until("the owners have "+strings.Join(want, " / "), func() bool { return w.room.got() == strings.Join(want, "\n") })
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

// save writes the state of an earlier run. Both owners are known in it.
func (w *world) save(s state) {
	w.t.Helper()
	s.Version, s.Server, s.Account = stateVersion, w.cfg.Server, w.cfg.Account
	places := map[string]*place{}
	for _, o := range w.cfg.Owners {
		places[mail.Lower(o)] = &place{Place: mail.Place{Floor: time.Now().Add(-time.Hour)}}
	}
	maps.Copy(places, s.Places)
	s.Places = places
	if s.Link.Start == "" {
		s.Link.Info = w.room.info
	}
	if err := (&store{state: s, path: w.cfg.StateFile}).save(); err != nil {
		w.t.Fatal(err)
	}
}

var _ Room = (*chat.Client)(nil)
