package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const (
	maxAge     = 3 * 24 * time.Hour
	maxAhead   = 10 * time.Minute
	keepIDs    = 60 * 24 * time.Hour // longer than a relay keeps a message
	maxRefused = 20                  // answers a day to orders that did not run
	resendWait = time.Minute
)

type fields map[string]any

// core is the part of the client that a bot needs.
type core interface {
	Members(ctx context.Context, account, chat uint32) ([]uint32, error)
	Fingerprints(ctx context.Context, account, contact uint32) ([2]string, error)
	MessageIDs(ctx context.Context, account, chat uint32) ([]uint32, error)
	Message(ctx context.Context, account, id uint32) (deltachat.Message, error)
	Send(ctx context.Context, account, chat uint32, text string, quoted uint32) (uint32, error)
	Resend(ctx context.Context, account uint32, ids ...uint32) error
}

// keys are the fingerprints of the four that were paired.
type keys struct {
	Self   string    `json:"self"`
	Peer   string    `json:"peer"`
	People [2]string `json:"people"`
}

func (k keys) others() []string {
	all := []string{k.Peer, k.People[0], k.People[1]}
	slices.Sort(all)
	return all
}

// state is all that must survive a crash.
type state struct {
	Stopped string               `json:"stopped"` // why. only a person makes it empty again
	Stop    string               `json:"stop"`    // the id of the stop, which a yes must name
	Handled map[uint32]bool      `json:"handled"` // messages of core
	Seen    map[string]time.Time `json:"seen"`    // the ledger: the ids of the peer
	Jobs    []envelope           `json:"jobs"`    // accepted, with no answer yet
	Orders  map[string]string    `json:"orders"`  // own orders, and the status of the answer
	Outbox  []item               `json:"outbox"`
	Day     string               `json:"day"`
	Used    map[string]int       `json:"used"` // the caps of the day
}

// item is a message that the relay does not have yet.
type item struct {
	Text  string `json:"text"`
	ID    string `json:"id"`
	Tried bool   `json:"tried"` // core can have it
	Msg   uint32 `json:"msg"`   // its id in core
}

type bot struct {
	core    core
	account uint32
	chat    uint32
	floor   uint32 // what came before the pairing was complete
	keys    keys
	jobs    jobs
	dir     string
	now     func() time.Time
	pause   func(context.Context) error // before each send
	note    func(event string, more fields)
	point   func(name string) // a place where a test can kill the bot

	st     state
	kept   map[uint32]bool // messages that this core surely has a job for
	resent time.Time
}

func (b *bot) load() error {
	b.st = state{Handled: map[uint32]bool{}, Seen: map[string]time.Time{}, Orders: map[string]string{}, Used: map[string]int{}}
	b.kept = map[uint32]bool{}
	raw, found, err := statefile.Read(filepath.Join(b.dir, "state.json"), "the state")
	if err != nil || !found {
		return err
	}
	return strict.Decode(raw, &b.st)
}

func (b *bot) save() error {
	return statefile.Writer{Sync: (*os.File).Sync}.Save(filepath.Join(b.dir, "state.json"), b.st)
}

// round does all that there is to do now. After an error, the bot must start
// again with a new core.
func (b *bot) round(ctx context.Context) error {
	arrived, changed, err := b.look(ctx)
	if err != nil {
		return err
	}
	if changed {
		return b.stop("something in the group was changed")
	}
	if same, err := b.same(ctx); err != nil || !same {
		return err
	}
	for _, m := range arrived {
		if err := b.take(m); err != nil {
			return err
		}
	}
	if err := b.takeOrders(); err != nil {
		return err
	}
	// One job in each round, so that its answer goes out before the next one.
	if len(b.st.Jobs) > 0 {
		if same, err := b.same(ctx); err != nil || !same {
			return err
		}
		if err := b.work(ctx); err != nil {
			return err
		}
	}
	return b.send(ctx)
}

// look returns the messages that were not handled. An info message is a change of
// the group, also when a second change took the first one back.
func (b *bot) look(ctx context.Context) (arrived []incoming, changed bool, err error) {
	ids, err := b.core.MessageIDs(ctx, b.account, b.chat)
	if err != nil {
		return nil, false, err
	}
	slices.Sort(ids)
	for _, id := range ids {
		if id <= b.floor || b.st.Handled[id] {
			continue
		}
		m, err := b.core.Message(ctx, b.account, id)
		if _, gone := errors.AsType[*deltachat.RPCError](err); gone {
			continue // looked at again in the next round
		}
		if err != nil {
			return nil, false, err
		}
		switch {
		case m.IsInfo:
			b.st.Handled[id] = true
			changed = true
		case m.DownloadState == deltachat.DownloadDone:
			arrived = append(arrived, incoming{id, m})
		}
	}
	return arrived, changed, nil
}

// stop also gives a stop that is there a new id, because a yes for the changes
// before says nothing about this one.
func (b *bot) stop(why string) error {
	event := "stopped"
	if b.st.Stopped != "" {
		event = "changed-again"
	}
	b.st.Stopped, b.st.Stop = why, newID()
	b.note(event, fields{"why": why, "stop": b.st.Stop})
	return b.save()
}

// same tells if the group is still the one that was paired, with no change since
// the last look. It is false while the bot is stopped, too.
func (b *bot) same(ctx context.Context) (bool, error) {
	if b.st.Stopped != "" {
		return false, nil
	}
	equal, changed, err := b.group(ctx)
	switch {
	case err != nil:
		return false, err
	case !equal:
		return false, b.stop("the members are not the four that were paired")
	case changed:
		return false, b.stop("something in the group was changed")
	}
	return true, nil
}

// group looks at the members, and then for info messages, so that it also sees a
// change that was taken back. The other new messages wait for the next round.
func (b *bot) group(ctx context.Context) (equal, changed bool, err error) {
	if equal, err = b.four(ctx); err != nil {
		return false, false, err
	}
	_, changed, err = b.look(ctx)
	return equal, changed, err
}

func (b *bot) four(ctx context.Context) (bool, error) {
	members, err := b.core.Members(ctx, b.account, b.chat)
	if err != nil {
		return false, err
	}
	self, others := false, []string{}
	for _, m := range members {
		if m == deltachat.SelfID {
			self = true
			continue
		}
		key, err := b.key(ctx, m)
		if err != nil {
			return false, err
		}
		others = append(others, key)
	}
	slices.Sort(others)
	return self && slices.Equal(others, b.keys.others()), nil
}

// key returns the fingerprint of a contact, or "" when core has none.
func (b *bot) key(ctx context.Context, contact uint32) (string, error) {
	pair, err := b.core.Fingerprints(ctx, b.account, contact)
	if _, none := errors.AsType[*deltachat.RPCError](err); none {
		return "", nil
	}
	switch {
	case err != nil:
		return "", err
	case pair[0] == b.keys.Self:
		return pair[1], nil
	case pair[1] == b.keys.Self:
		return pair[0], nil
	}
	return "", errors.New("this account does not have its own key any more")
}

// hear takes the file with the word of the person, and the file counts one time.
func (b *bot) hear(ctx context.Context) error {
	path := filepath.Join(b.dir, "yes")
	raw, err := os.ReadFile(path) // #nosec G304 -- own folder
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = os.Remove(path)
	}
	if err != nil {
		return err
	}
	return b.yes(ctx, string(raw))
}

// yes is the word of the person for one stop. It counts only when the group has
// the four again, and when nothing was changed since that stop.
func (b *bot) yes(ctx context.Context, stop string) error {
	if b.st.Stopped == "" || stop != b.st.Stop {
		b.note("yes-refused", fields{"why": "it is not for this stop"})
		return nil
	}
	equal, changed, err := b.group(ctx)
	if err != nil {
		return err
	}
	if changed {
		b.note("yes-refused", fields{"why": "something was changed after it"})
		return b.stop("something in the group was changed")
	}
	if !equal {
		b.note("yes-refused", fields{"why": "the members are not the four"})
		return nil
	}
	b.st.Stopped, b.st.Stop = "", ""
	b.note("yes", nil)
	return b.save()
}

// take handles one message. All that it causes is saved together with it.
func (b *bot) take(m incoming) error {
	b.point("read")
	b.st.Handled[m.id] = true
	if m.FromID == deltachat.SelfID {
		return b.save()
	}
	// The members are the four, so the contact has one of the keys.
	key, err := b.key(context.Background(), m.FromID)
	if err != nil {
		return err
	}
	if key != b.keys.Peer || m.ChatID != b.chat || m.IsForwarded || m.IsEdited {
		b.note("ignored", fields{"message": m.id, "person": slices.Contains(b.keys.People[:], key)})
		return b.save()
	}
	in, err := decode(m.Text)
	if err != nil {
		b.note("unreadable", fields{"message": m.id, "why": err.Error()})
		return b.save()
	}
	if _, twice := b.st.Seen[in.ID]; twice {
		b.note("repeated", fields{"id": in.ID, "message": m.id})
		return b.save()
	}
	b.st.Seen[in.ID] = b.now()
	if in.Kind == order {
		b.accept(in)
	} else if err := b.answered(in); err != nil {
		return err
	}
	if err := b.save(); err != nil {
		return err
	}
	b.point("saved")
	return nil
}

func (b *bot) accept(in envelope) {
	b.today()
	refuse := func(status, text string) {
		b.note("refused", fields{"id": in.ID, "status": status, "text": text})
		if b.st.Used["refused"] >= maxRefused {
			return
		}
		b.st.Used["refused"]++
		b.reply(in.ID, status, text)
	}
	if age := b.now().Sub(in.Sent); age > maxAge {
		refuse(expired, "the order is too old")
		return
	} else if age < -maxAhead {
		refuse(failed, "the order is from the future. look at the clocks")
		return
	}
	if _, err := b.jobs.prepare(in.Job, in.Input); err != nil {
		f, _ := errors.AsType[failure](err)
		refuse(f.status, f.text)
		return
	}
	if b.st.Used["in "+in.Job] >= b.jobs.list.Caps[in.Job] {
		// The peer reads this one time a day.
		if b.st.Used["told "+in.Job]++; b.st.Used["told "+in.Job] == 1 {
			b.reply(in.ID, overLimit, "no more of this job today")
		}
		b.note("over-limit", fields{"id": in.ID})
		return
	}
	b.st.Used["in "+in.Job]++
	b.st.Jobs = append(b.st.Jobs, in)
	b.note("accepted", fields{"id": in.ID, "job": in.Job})
}

// today starts the caps again on a new day, and forgets the oldest ids.
func (b *bot) today() {
	day := b.now().UTC().Format(time.DateOnly)
	if b.st.Day == day {
		return
	}
	b.st.Day, b.st.Used = day, map[string]int{}
	for id, at := range b.st.Seen {
		if b.now().Sub(at) > keepIDs {
			delete(b.st.Seen, id)
		}
	}
}

// answered keeps the answer in a file. It starts nothing.
func (b *bot) answered(in envelope) error {
	status, ours := b.st.Orders[in.Re]
	if !ours || status != "" {
		b.note("answer-dropped", fields{"id": in.ID, "re": in.Re, "ours": ours})
		return nil
	}
	raw, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(b.dir, "answers"), 0o700); err != nil {
		return err
	}
	// The name is one of our own ids. A crash writes the same file again.
	if err := os.WriteFile(filepath.Join(b.dir, "answers", in.Re+".json"), raw, 0o600); err != nil {
		return err
	}
	b.st.Orders[in.Re] = in.Status
	b.note("answer", fields{"id": in.ID, "re": in.Re, "status": in.Status})
	return nil
}

func (b *bot) reply(re, status, text string) {
	b.queue(envelope{Version: 1, ID: newID(), Kind: answer, Sent: b.now().UTC(), Re: re, Status: status,
		Text: cut(secret.New().Redact(text))})
}

func (b *bot) queue(m envelope) {
	text, err := encode(m)
	if err != nil {
		m.Status, m.Text = failed, "the answer was too large"
		if text, err = encode(m); err != nil {
			b.note("lost", fields{"id": m.ID, "why": err.Error()})
			return
		}
	}
	b.st.Outbox = append(b.st.Outbox, item{Text: text, ID: m.ID})
}

// localOrder is what the owner of this bot wants from the peer. The name of the file is
// its id, so a crash cannot order two times.
type localOrder struct {
	Job   string          `json:"job"`
	Input json.RawMessage `json:"input"`
}

func (b *bot) takeOrders() error {
	files, err := filepath.Glob(filepath.Join(b.dir, "orders", "*.json"))
	if err != nil {
		return err
	}
	b.today()
	for _, file := range files {
		id := strings.TrimSuffix(filepath.Base(file), ".json")
		if _, there := b.st.Orders[id]; !there && idForm.MatchString(id) {
			raw, err := os.ReadFile(file) // #nosec G304 -- the folder of the owner
			if err != nil {
				return err
			}
			var o localOrder
			if err := strict.Decode(raw, &o); err != nil {
				return fmt.Errorf("the order %s: %w", id, err)
			}
			if b.st.Used["out "+o.Job] >= b.jobs.list.Caps[o.Job] {
				b.note("own-limit", fields{"id": id})
			} else {
				b.st.Used["out "+o.Job]++
				b.st.Orders[id] = ""
				b.queue(envelope{Version: 1, ID: id, Kind: order, Sent: b.now().UTC(), Job: o.Job, Input: o.Input})
				b.note("ordered", fields{"id": id, "job": o.Job})
			}
			if err := b.save(); err != nil {
				return err
			}
			b.point("ordered")
		}
		if err := os.Remove(file); err != nil {
			return err
		}
	}
	return nil
}

// work does the first job. After a crash in it, it runs again: a job only reads
// public pages, and nothing of it was sent.
func (b *bot) work(ctx context.Context) error {
	in := b.st.Jobs[0]
	run, err := b.jobs.prepare(in.Job, in.Input)
	b.note("run", fields{"id": in.ID, "job": in.Job})
	b.point("running")
	status, text := done, ""
	if err == nil {
		text, err = run(ctx)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		f, ok := errors.AsType[failure](err)
		if !ok {
			f = failure{failed, "the job failed"}
		}
		status, text = f.status, f.text
	}
	b.note("ran", fields{"id": in.ID, "status": status})
	b.point("ran")
	b.reply(in.ID, status, text)
	b.st.Jobs = b.st.Jobs[1:]
	if err := b.save(); err != nil {
		return err
	}
	b.point("queued")
	return nil
}

// send gives the messages to core, one after the other, and looks at the members
// before each one.
func (b *bot) send(ctx context.Context) error {
	for n := 0; n < len(b.st.Outbox); {
		i := &b.st.Outbox[n]
		if i.Msg == 0 {
			if err := b.pause(ctx); err != nil {
				return err
			}
			if same, err := b.same(ctx); err != nil || !same {
				return err
			}
			b.point("checked")
			if err := b.give(ctx, i); err != nil {
				return err
			}
			n++
			continue
		}
		gone, err := b.follow(ctx, i)
		if err != nil {
			return err
		}
		if !gone {
			n++
			continue
		}
		b.st.Outbox = slices.Delete(b.st.Outbox, n, n+1)
		if err := b.save(); err != nil {
			return err
		}
	}
	return nil
}

func (b *bot) give(ctx context.Context, i *item) error {
	if i.Tried {
		// A crash came during the send. Core has the message, or never had it.
		id, err := b.own(ctx, i.Text)
		if err != nil {
			return err
		}
		if id != 0 {
			b.note("found", fields{"id": i.ID})
			i.Msg = id
			return b.save()
		}
	}
	i.Tried = true
	if err := b.save(); err != nil {
		return err
	}
	b.point("sending")
	id, err := b.core.Send(ctx, b.account, b.chat, i.Text, 0)
	if err != nil {
		return err
	}
	b.point("sent")
	b.note("gave", fields{"id": i.ID})
	b.kept[id] = true
	i.Msg = id
	return b.save()
}

// own finds a message of the account itself by its text, which has its id.
func (b *bot) own(ctx context.Context, text string) (uint32, error) {
	ids, err := b.core.MessageIDs(ctx, b.account, b.chat)
	if err != nil {
		return 0, err
	}
	for _, id := range slices.Backward(ids) {
		m, err := b.core.Message(ctx, b.account, id)
		if err != nil {
			return 0, err
		}
		if m.FromID == deltachat.SelfID && m.Text == text {
			return id, nil
		}
	}
	return 0, nil
}

// follow returns true when the relay has the message. Core can keep a message and
// lose the job to send it, so after a start each one that waits is sent again.
func (b *bot) follow(ctx context.Context, i *item) (bool, error) {
	m, err := b.core.Message(ctx, b.account, i.Msg)
	if err != nil {
		return false, err
	}
	again := m.State == deltachat.StateFailed && b.now().Sub(b.resent) > resendWait
	switch {
	case m.FromID != deltachat.SelfID || m.Text != i.Text:
		return false, errors.New("core has another message under this id")
	case m.State >= deltachat.StateDelivered:
		b.note("delivered", fields{"id": i.ID})
		return true, nil
	case b.kept[i.Msg] && !again:
		return false, nil
	}
	// This writes the message for the members of now, so they are looked at.
	if same, err := b.same(ctx); err != nil || !same {
		return false, err
	}
	b.kept[i.Msg], b.resent = true, b.now()
	b.note("resent", fields{"id": i.ID})
	return false, b.core.Resend(ctx, b.account, i.Msg)
}
