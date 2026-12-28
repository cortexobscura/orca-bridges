package bridge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
)

const (
	botID     = "00000000-0000-4000-8000-000000000001"
	homeID    = "00000000-0000-4000-8000-000000000002"
	workspace = "/a/workspace"
)

func uuidOf(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-1%011d", n) }

func offline() error { return &orca.Error{Code: "runtime_unavailable", Unsent: true} }

type asked struct{ id, chat, box, body string }

type letter struct {
	orca.Message
	box  string
	read bool
}

// fakeOrca is an Orca with one bot. It keeps all when the bridge ends.
type fakeOrca struct {
	mu      sync.Mutex
	news    chan struct{} // closed and replaced when mail comes
	offline bool
	// fail has errors by the name of the call.
	fail      map[string]error
	open      map[string]bool // the terminals
	titles    []string
	chats     []orca.Chat
	questions []asked
	mail      []letter
	turns     map[string]orca.Turn
	// reply is the bot: it gets the number and the text of a question, and gives
	// the answer. Without it, or after false, no mail comes.
	reply func(n int, body string) (string, bool)
	// at runs at both sides of each call.
	at func(point string)
	// noAnswer makes Send hang after the bot got the question.
	noAnswer bool
	// orphan is the end of the wait for mail of a bridge that was killed. Orca gives
	// new mail to the oldest wait, and marks it as read.
	orphan time.Time
	// junk is mail that each wait gives at once, and waits counts them.
	junk  []orca.Message
	waits int
	// slow is the time between the answer of the bot and the end of Send.
	slow time.Duration
}

func newOrca() *fakeOrca {
	return &fakeOrca{news: make(chan struct{}), fail: map[string]error{}, open: map[string]bool{},
		chats: []orca.Chat{{ID: homeID, Home: true}}, turns: map[string]orca.Turn{}}
}

func (o *fakeOrca) change(f func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	f()
}

func (o *fakeOrca) enter(ctx context.Context, call string) error {
	var at func(string)
	var err error
	o.change(func() {
		at, err = o.at, o.fail[call]
		if o.offline {
			err = offline()
		}
	})
	if at != nil {
		at("before orca " + call)
	}
	return cmpErr(ctx.Err(), err)
}

func cmpErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (o *fakeOrca) leave(call string) {
	var at func(string)
	o.change(func() { at = o.at })
	if at != nil {
		at("after orca " + call)
	}
}

func (o *fakeOrca) CheckTerminal(ctx context.Context, terminal string) (err error) {
	if err := o.enter(ctx, "CheckTerminal"); err != nil {
		return err
	}
	o.change(func() {
		if !o.open[terminal] {
			err = orca.ErrClosed
		}
	})
	return err
}

func (o *fakeOrca) CreateTerminal(ctx context.Context, folder, title string) (box string, err error) {
	if err := o.enter(ctx, "CreateTerminal"); err != nil {
		return "", err
	}
	o.change(func() {
		if folder != workspace {
			err = errors.New("no such workspace")
			return
		}
		o.titles = append(o.titles, title)
		box = "term_" + uuidOf(len(o.titles))
		o.open[box] = true
	})
	o.leave("CreateTerminal")
	return box, err
}

func (o *fakeOrca) Chats(ctx context.Context, bot string) (all []orca.Chat, err error) {
	if err := o.enter(ctx, "Chats"); err != nil {
		return nil, err
	}
	o.change(func() { all = slices.Clone(o.chats) })
	if bot != botID {
		err = errors.New("no such bot")
	}
	return all, err
}

func (o *fakeOrca) Send(ctx context.Context, box, bot, chat, _, body string) (orca.Sent, error) {
	if err := o.enter(ctx, "Send"); err != nil {
		return orca.Sent{}, err
	}
	var q asked
	hangs := false
	o.change(func() {
		if chat == orca.NewChat {
			chat = uuidOf(100 + len(o.chats))
			o.chats = append(o.chats, orca.Chat{ID: chat})
		}
		q = asked{fmt.Sprintf("msg_q%d", len(o.questions)+1), chat, box, body}
		o.questions = append(o.questions, q)
		hangs = o.noAnswer
	})
	if o.reply != nil {
		if text, ok := o.reply(len(o.questions), body); ok {
			o.answer(q, text)
		}
	}
	if hangs {
		<-ctx.Done()
		return orca.Sent{}, ctx.Err()
	}
	time.Sleep(o.slow)
	o.leave("Send")
	return orca.Sent{ID: q.id, Chat: chat}, nil
}

// answer is the bot that replies to a question.
func (o *fakeOrca) answer(q asked, text string) {
	o.post(q, orca.Message{ID: "msg_a" + q.id, From: "orca_session_id:" + q.chat, ThreadID: q.id, Body: text,
		Payload: `{"requestId":"` + q.id + `","botAnswer":{}}`})
}

func (o *fakeOrca) post(q asked, m orca.Message) {
	o.change(func() {
		if !o.open[q.box] {
			return // mail to a closed terminal is lost
		}
		o.mail = append(o.mail, letter{Message: m, box: q.box, read: time.Now().Before(o.orphan)})
		close(o.news)
		o.news = make(chan struct{})
	})
}

func (o *fakeOrca) Wait(ctx context.Context, box string, wait time.Duration) (mail []orca.Message, err error) {
	if err := o.enter(ctx, "Wait"); err != nil {
		return nil, err
	}
	var junk []orca.Message
	hangs := false
	o.change(func() { o.waits++; junk, hangs = o.junk, o.waits > 10_000 })
	if hangs { // a loop with no pause would stop the fake clock
		<-ctx.Done()
	}
	if junk != nil {
		return junk, ctx.Err()
	}
	end := time.After(wait)
	for {
		var news chan struct{}
		o.change(func() {
			if !o.open[box] {
				err = orca.ErrClosed
			}
			for i := range o.mail {
				if l := &o.mail[i]; l.box == box && !l.read {
					l.read = true
					mail = append(mail, l.Message)
				}
			}
			news = o.news
		})
		if err != nil || len(mail) > 0 {
			o.leave("Wait")
			return mail, err
		}
		select {
		case <-news:
		case <-end:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (o *fakeOrca) All(ctx context.Context, box string) (mail []orca.Message, err error) {
	if err := o.enter(ctx, "All"); err != nil {
		return nil, err
	}
	o.change(func() {
		if !o.open[box] {
			err = orca.ErrClosed
		}
		for i := range o.mail {
			if o.mail[i].box == box {
				o.mail[i].read = true
				mail = append(mail, o.mail[i].Message)
			}
		}
	})
	return mail, err
}

func (o *fakeOrca) Turns(ctx context.Context, _ string, ids ...string) (map[string]orca.Turn, error) {
	if err := o.enter(ctx, "Turns"); err != nil {
		return nil, err
	}
	turns := map[string]orca.Turn{}
	o.change(func() {
		for _, id := range ids {
			turns[id] = orca.Turn{Found: true, Working: true}
			if t, ok := o.turns[id]; ok {
				turns[id] = t
			}
		}
	})
	return turns, nil
}

// got has the messages that the bot got, each as the text of its question.
func (o *fakeOrca) got() (all []string) {
	o.change(func() {
		for _, q := range o.questions {
			_, data, _ := strings.Cut(q.body, `{"source"`)
			all = append(all, data)
		}
	})
	return all
}
