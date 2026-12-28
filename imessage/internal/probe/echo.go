package probe

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/imessage/internal/chatdb"
	"github.com/cortexobscura/orca-bridges/imessage/internal/gate"
	"github.com/cortexobscura/orca-bridges/imessage/internal/messages"
)

const (
	// A loop must not cost the account: so much time is between two answers, and
	// there are not more in a day.
	sendPause = 3 * time.Second
	maxPerDay = 300
	// flipTime is how long an accepted row is looked at again, and searchTime how
	// long the own row of an answer is looked for.
	flipTime   = time.Hour
	searchTime = 24 * time.Hour
)

// ErrStopped means that the bot must not go on in this folder.
var ErrStopped = errors.New("the bot stopped for good. look at the reason, then pair in a new folder")

// Bot answers the paired owner.
type Bot struct {
	Dir string
	DB  chatdb.Reader
	App messages.App
	Log *slog.Logger
	// Poll is the time between two looks, Retry the one after an error, and Now is
	// the clock.
	Poll, Retry time.Duration
	Now         func() time.Time
	// Step is called after each step of a send. A test ends the process there.
	Step func(string)

	state   state
	open    watch
	sending chan error // the result of the send that runs, or nil
	current int        // the number of its answer
	lastErr string
}

// Run works until ctx ends. A database that is replaced or has another form ends
// it with an error.
func (b *Bot) Run(ctx context.Context) (err error) {
	free, err := lockDir(b.Dir)
	if err != nil {
		return err
	}
	defer free()
	if err = b.load(); err != nil {
		return err
	}
	if b.state.Stopped != "" {
		b.Log.Error("the bot does not start", "reason", b.state.Stopped)
		return ErrStopped
	}
	b.Log.Info("the bot starts", "decided", b.state.After, "messages", len(b.state.Messages), "answers", len(b.state.Answers))
	if err = b.ready(ctx); err != nil {
		return err
	}
	b.Log.Info("the bot listens")
	for ; ctx.Err() == nil; pause(ctx, b.Poll) {
		err = b.round(ctx)
		if err == nil {
			b.problem("")
			continue
		}
		if fatal(err) {
			break
		}
		b.problem(err.Error())
		pause(ctx, b.Retry)
	}
	// A send that runs can still end, so that its result is not unknown.
	if b.sending != nil {
		err = errors.Join(err, b.sent(<-b.sending))
	}
	if fatal(err) {
		return err
	}
	return nil
}

// Final reports whether an error does not go away by itself, so that a new start
// would only fail again.
func Final(err error) bool {
	return errors.Is(err, chatdb.ErrSchema) || errors.Is(err, chatdb.ErrReplaced) || errors.Is(err, ErrStopped)
}

// fatal reports whether the bot cannot go on after an error.
func fatal(err error) bool { return Final(err) || errors.Is(err, errSave) }

var errSave = errors.New("the state was not saved")

// load takes what the last bot left. From then on, only the database of the
// pairing counts.
func (b *Bot) load() (err error) {
	b.state, err = load(b.Dir)
	b.open, b.DB.File = watch{}, b.state.File
	return err
}

func (b *Bot) save() error {
	if err := b.state.save(b.Dir); err != nil {
		return errors.Join(errSave, err)
	}
	return nil
}

// problem writes an error into the log when it is another one than before.
func (b *Bot) problem(text string) {
	if text == b.lastErr {
		return
	}
	b.lastErr = text
	if text == "" {
		b.Log.Info("it works again")
		return
	}
	b.Log.Warn("trying again", "reason", text)
}

// ready waits for the permissions and for the account. Here macOS asks the
// person for the permission of the program that launchd started.
func (b *Bot) ready(ctx context.Context) error {
	for ; ctx.Err() == nil; pause(ctx, b.Retry) {
		b.DB.Least = b.state.High
		_, err := b.DB.Check(ctx)
		if fatal(err) {
			return err
		}
		if err == nil {
			var accounts []messages.Account
			if accounts, err = b.App.Accounts(ctx); err == nil && !slices.ContainsFunc(accounts, usable) {
				err = errors.New("messages has no iMessage account that is on and connected")
			}
		}
		if err == nil {
			b.problem("")
			return nil
		}
		b.problem(err.Error())
	}
	return nil
}

func usable(a messages.Account) bool { return a.Service == "iMessage" && a.On && a.Connected }

// round looks one time at the database, and begins one send at most.
func (b *Bot) round(ctx context.Context) error {
	if b.sending != nil {
		select {
		case err := <-b.sending:
			if err = b.sent(err); err != nil {
				return err
			}
		default:
		}
	}
	b.DB.Least = b.state.High
	rows, high, err := b.DB.Rows(ctx, b.from())
	if err != nil {
		return err
	}
	changed := b.read(rows, high)
	changed = b.follow(rows) || changed
	if changed {
		if err = b.save(); err != nil {
			return err
		}
		b.Step("read")
	}
	if b.state.Stopped != "" {
		b.Log.Error("the bot stops", "reason", b.state.Stopped)
		return ErrStopped
	}
	if b.sending != nil {
		return nil
	}
	return b.next(ctx)
}

// from returns the number after which a row can still be of interest.
func (b *Bot) from() int64 {
	from, now := b.state.After, b.Now()
	for _, m := range b.state.Messages {
		if now.Sub(m.Arrived) < flipTime {
			from = min(from, m.Row-1)
		}
	}
	for _, a := range b.state.Answers {
		if a.open(now) {
			from = min(from, a.Above)
		}
	}
	return from
}

// open reports whether the database can still say something new about an answer.
func (a answer) open(now time.Time) bool {
	return !a.Tried.IsZero() && a.Delivered.IsZero() && a.Fault == "" && now.Sub(a.Tried) < searchTime
}

// read puts each new row through the gate.
func (b *Bot) read(rows []chatdb.Row, high int64) (changed bool) {
	s, now := &b.state, b.Now()
	seen := make(map[string]int64, len(s.Decided))
	for _, d := range s.Decided {
		seen[d.GUID] = d.Row
	}
	for _, m := range s.Messages {
		if _, ok := seen[m.GUID]; !ok {
			seen[m.GUID] = m.Row
		}
	}
	var answers []string
	for i, a := range s.Answers {
		if !a.Tried.IsZero() {
			answers = append(answers, textOf(i+1))
		}
	}
	after, open := high, watch{}
	for _, row := range rows {
		before, known := seen[row.GUID]
		if known && before == row.ID {
			changed = b.accepted(row, now) || changed
			continue
		}
		if row.ID <= s.After {
			continue
		}
		same, age, flipped := b.open.look(row, now)
		if flipped {
			s.Flips = append(s.Flips, flip{row.ID, age})
			b.Log.Warn("a row of this account first looked like a received one", "row", row.ID, "after", age)
			changed = true
		}
		no := gate.Check(row, gate.Known{Pairing: s.Pairing, Same: same, Age: age, Seen: known, Answers: answers, Own: ownText(row.Text, answers)})
		if no.Waits() {
			open[row.ID] = b.open[row.ID]
			after = min(after, row.ID-1)
			continue
		}
		changed = true
		s.decide(row.ID, row.GUID)
		seen[row.GUID] = row.ID
		switch {
		case no.Reason == gate.NotReceived:
			// An own row is no refusal that somebody must know of.
		case !no.Passed():
			if len(s.Refused) < maxDecided { // a stranger must not fill the disk
				s.Refused = append(s.Refused, refused{row.Time(), no.String()})
			}
			b.Log.Warn("refused", "row", row.ID, "reason", no.String())
		default:
			first := b.open[row.ID].first.Round(0)
			s.Messages = append(s.Messages, message{Row: row.ID, GUID: row.GUID, Sent: row.Time(), Arrived: first, Verified: row.Delivery.Verified})
			s.Answers = append(s.Answers, answer{})
			b.Log.Info("arrived", "row", row.ID, "number", len(s.Messages), "delay", first.Sub(row.Time()).Round(time.Second))
		}
	}
	b.open = open
	if after != s.After || high != s.High {
		s.After, s.High, changed = after, high, true
	}
	s.forget()
	return changed
}

// accepted looks again at a row that passed. When the bot sent it after all, the
// gate has a hole, and to go on could be a loop.
func (b *Bot) accepted(row chatdb.Row, now time.Time) (flipped bool) {
	for _, m := range b.state.Messages {
		if m.GUID == row.GUID && row.FromMe != "0" {
			b.state.Flips = append(b.state.Flips, flip{row.ID, now.Sub(m.Arrived)})
			b.state.Stopped = "a row that passed the gate was sent by this account"
			flipped = true
		}
	}
	return flipped
}

// follow looks for the own row of each answer, and for what it says.
func (b *Bot) follow(rows []chatdb.Row) (changed bool) {
	s, now := &b.state, b.Now()
	for _, row := range rows {
		if row.FromMe != "1" || row.Chats == "0" {
			continue
		}
		i := slices.IndexFunc(s.Answers, func(a answer) bool { return a.GUID == row.GUID })
		if i < 0 {
			i = numberOf(row.Text) - 1
			if i < 0 || i >= len(s.Answers) {
				continue
			}
			a := &s.Answers[i]
			if a.Tried.IsZero() || a.GUID != "" || row.ID <= a.Above {
				continue
			}
			a.Row, a.GUID, a.Found, changed = row.ID, row.GUID, now.Round(0), true
			a.Changed = strings.TrimSpace(row.Text) != strings.TrimSpace(textOf(i+1))
			b.Log.Info("the own row is there", "row", row.ID, "number", i+1, "after", a.Found.Sub(a.Tried).Round(time.Second))
		}
		if row.Chats != "1" || row.Chat != s.Pairing.Chat || row.Service != "iMessage" || row.Downgraded() {
			s.Stopped, changed = "an answer went to another chat, or not over iMessage", true
			return changed
		}
		a, d := &s.Answers[i], row.Delivery
		if d.Sent == "1" && a.Sent.IsZero() {
			a.Sent, changed = now.Round(0), true
		}
		if d.Delivered == "1" && a.Delivered.IsZero() {
			a.Delivered, changed = now.Round(0), true
			b.Log.Info("delivered", "row", row.ID, "number", i+1, "after", a.Delivered.Sub(a.Tried).Round(time.Second))
		}
		failed := ""
		if d.Error != "0" {
			failed = d.Error
			if failed == "" {
				failed = "none"
			}
		}
		if failed != a.Failed {
			a.Failed, changed = failed, true
			b.Log.Warn("the error of an own row changed", "row", row.ID, "number", i+1, "error", failed)
		}
	}
	return changed
}

// next begins the send of the first answer that was never tried.
func (b *Bot) next(ctx context.Context) error {
	s, now := &b.state, b.Now()
	i, today, last := -1, 0, time.Time{}
	for n, a := range s.Answers {
		switch {
		case a.Tried.IsZero():
			if i < 0 {
				i = n
			}
			continue
		case now.Sub(a.Tried) < 24*time.Hour:
			today++
		}
		if a.Tried.After(last) {
			last = a.Tried
		}
	}
	// The clock can go back, and then the pause must not take for ever.
	if since := now.Sub(last); i < 0 || since >= 0 && since < sendPause || ctx.Err() != nil {
		return nil
	}
	if today >= maxPerDay {
		return errors.New("there were too many answers today")
	}
	// High is from the look of this round. The own row can only be above it.
	s.Answers[i].Above, s.Answers[i].Tried = s.High, now.Round(0)
	if err := b.save(); err != nil {
		return err
	}
	b.Step("tried")
	result := make(chan error, 1)
	b.sending, b.current = result, i+1
	go func() {
		// Not ctx: a send that is broken off has no clear result.
		result <- b.App.Send(context.WithoutCancel(ctx), s.Pairing.Chat, s.Pairing.Owner, textOf(i+1))
	}()
	return nil
}

// sent takes the result of a send. Only a send that surely did not begin says
// something. All else must come from the database.
func (b *Bot) sent(err error) error {
	b.sending = nil
	b.Step("sent")
	switch {
	case errors.Is(err, messages.ErrNotSent):
		b.Log.Warn("an answer was not sent", "number", b.current, "reason", err)
		b.state.Answers[b.current-1].Fault = err.Error()
		return b.save()
	case err != nil:
		b.Log.Warn("an answer has no clear result, so it is not sent again", "number", b.current, "reason", err)
	default:
		b.Log.Info("osascript is done", "number", b.current)
	}
	return nil
}
