package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/sshchat/internal/room"
)

const (
	botID  = "00000000-0000-4000-8000-000000000001"
	chatID = "00000000-0000-4000-8000-000000000002"
	boxID  = "term_00000000-0000-4000-8000-000000000003"
	keyA   = "SHA256:m3vLv2dG3fZ0kq1hYJ8M2R7lqkq0o9zQe5y4Yb1N0aI"
	keyB   = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

func offline() error { return &orca.Error{Code: "runtime_unavailable", Unsent: true} }

// fakeRoom is a room with one owner.
type fakeRoom struct {
	heard chan room.Said
	mu    sync.Mutex
	away  bool
	lines []string
	ended chan error
	// post, when it is set, decides about a line.
	post func(text string) error
}

func (r *fakeRoom) Run(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case err := <-r.ended:
		return err
	}
}
func (r *fakeRoom) Heard() <-chan room.Said { return r.heard }
func (r *fakeRoom) Ready() bool             { r.mu.Lock(); defer r.mu.Unlock(); return !r.away }
func (r *fakeRoom) Post(_ context.Context, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, text)
	if r.post != nil {
		return r.post(text)
	}
	return nil
}

// say gives the bridge a new line of the owner.
func (r *fakeRoom) say(text string) {
	r.heard <- room.Said{Text: text, After: time.Now(), Limit: time.Minute}
}

func (r *fakeRoom) got() string { r.mu.Lock(); defer r.mu.Unlock(); return strings.Join(r.lines, "\n") }

// fakeOrca has one bot, whose answer is reply. It keeps all when a bridge ends.
type fakeOrca struct {
	mu     sync.Mutex
	bodies []string
	mail   []orca.Message
	read   int
	news   chan struct{}
	gone   bool // the mailbox
	made   int
	turn   orca.Turn
	// find and send are errors, and hang makes a send wait for the end of the test.
	find, send error
	hang       chan struct{}
	reply      func(n int) string
	notice     string // in place of an answer
}

func newOrca() *fakeOrca { return &fakeOrca{news: make(chan struct{}, 100), gone: true} }

func (o *fakeOrca) CheckTerminal(context.Context, string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.find == nil && o.gone {
		return orca.ErrClosed
	}
	return o.find
}

func (o *fakeOrca) CreateTerminal(context.Context, string, string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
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

func (o *fakeOrca) Send(ctx context.Context, _, bot, chat, _, body string) (orca.Sent, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if bot != botID || chat != chatID && chat != orca.NewChat {
		return orca.Sent{}, errors.New("wrong place")
	}
	o.bodies = append(o.bodies, body)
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
		p, _ := json.Marshal(map[string]string{"botRequestNotice": id})
		o.add(orca.Message{ID: "msg_n" + id, From: "orca_session_id:" + chatID, ThreadID: id, Body: o.notice, Payload: string(p)})
	}
	return orca.Sent{ID: id, Chat: chatID}, nil
}

func (o *fakeOrca) write(question, body string) {
	o.add(orca.Message{ID: "msg_a" + strconv.Itoa(len(o.mail)), From: "orca_session_id:" + chatID, ThreadID: question, Body: body,
		Payload: `{"requestId":"` + question + `","botAnswer":{}}`})
}

func (o *fakeOrca) add(m orca.Message) {
	o.mail = append(o.mail, m)
	o.news <- struct{}{}
}

func (o *fakeOrca) answer(question, body string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.write(question, body)
}

func (o *fakeOrca) Wait(ctx context.Context, _ string, d time.Duration) ([]orca.Message, error) {
	for end := time.After(d); ; {
		o.mu.Lock()
		new := o.mail[o.read:]
		o.read = len(o.mail)
		o.mu.Unlock()
		if len(new) > 0 {
			return new, nil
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
	return o.mail[:len(o.mail):len(o.mail)], nil
}

func (o *fakeOrca) Turns(_ context.Context, _ string, ids ...string) (map[string]orca.Turn, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	turns := map[string]orca.Turn{}
	for _, id := range ids {
		turns[id] = o.turn
	}
	return turns, nil
}

func (o *fakeOrca) asked() int { o.mu.Lock(); defer o.mu.Unlock(); return len(o.bodies) }

type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.Write(p) }
func (l *logs) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }

// world is what stays when a bridge ends: the room, Orca and the state file.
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
	w := &world{t: t, room: &fakeRoom{heard: make(chan room.Said), ended: make(chan error, 1)}, orca: newOrca(), log: &logs{},
		cfg: Config{Server: "chat.example.org:2022", HostKey: keyB, Name: "kali", Owners: []string{keyA}, Bot: botID, Chat: orca.NewChat,
			KeyFile: "/key", Workspace: "/work", StateFile: filepath.Join(t.TempDir(), "state.json"), OrcaBin: "/orca"}}
	if err := w.cfg.validate(); err != nil {
		t.Fatal(err)
	}
	return w
}

// start runs a bridge with short times, until w.stop or the end of the test.
func (w *world) start(change ...func(*Bridge)) {
	w.t.Helper()
	b := newBridge(w.cfg, w.room, w.orca, slog.New(slog.NewTextHandler(w.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	b.tick, b.retryMin, b.mailWait = 5*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond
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
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("this did not happen: %s\nthe room has:\n%s\nthe log:\n%s", what, w.room.got(), w.log)
		}
	}
}

func (w *world) untilRoom(want ...string) {
	w.t.Helper()
	w.until("the room has "+strings.Join(want, " / "), func() bool { return w.room.got() == strings.Join(want, "\n") })
}

func (w *world) state() state {
	w.t.Helper()
	s, err := loadState(w.cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

func (w *world) save(s state) {
	w.t.Helper()
	s.Version, s.Server = stateVersion, w.cfg.Server
	if err := (&store{state: s, path: w.cfg.StateFile}).save(); err != nil {
		w.t.Fatal(err)
	}
}

var _ Room = (*room.Room)(nil)
