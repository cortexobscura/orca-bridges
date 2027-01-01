package bridge

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
)

// hear takes an owner's message. It starts a question, or joins the one that
// this owner still writes.
func (b *Bridge) hear(m kallisti.Message, text, by string, now time.Time) error {
	s, l, user := b.store, b.cfg.Limits, *m.AuthorID
	q := b.cfg.thought(m, text, by)
	q.At, q.Last = wall(now), now
	files, left := q.Files, q.FilesLeft
	var old question
	at := -1
	for i, o := range s.Queue {
		if o.User == user && o.Failed == nil && !b.ready(o, now) && m.At-o.Said <= b.quiet.Milliseconds() {
			at = i
		}
	}
	if at >= 0 {
		if joined := join(s.Queue[at], q); utf8.RuneCountInString(joined.Text) <= l.QuestionChars && len(joined.Files) <= maxFiles {
			old, q = s.Queue[at], joined
		} else {
			at = -1
		}
	}
	// A question counts for the rate when it has text or a file and is clearly
	// for the bot. That can start with a later message of it.
	counts := q.asks() && !old.asks()
	clearer := !q.Unsure && (at < 0 || old.Unsure)
	b.heard = slices.DeleteFunc(b.heard, func(t time.Time) bool { return now.Sub(t) > time.Hour })
	refusal := ""
	switch {
	case utf8.RuneCountInString(text) > l.QuestionChars:
		refusal = sayLong
	case counts && b.overRate(user, now):
		refusal = sayRate
	case clearer && s.waiting(false) >= l.Queue:
		refusal = sayBusy
	case at < 0 && q.Unsure && (len(b.heard) >= l.UnaddressedPerHour ||
		countSince(b.heard, now.Add(-time.Minute)) >= l.UnaddressedPerMinute):
		refusal = sayRate
	case at < 0 && q.Unsure && s.waiting(true)+s.unanswered(now.Add(-l.answerWait())) >= l.Queue:
		refusal = sayBusy
	}
	s.remember(b.cfg, handled{Message: m.ID, User: user, At: now, Asked: counts && refusal == ""})
	log := b.log.With("message", m.ID, "user", user, "role", roleOwner)
	chars := utf8.RuneCountInString(text)
	if left > 0 {
		log.Warn("files of a message are left out", "files", len(files), "left_out", left)
	}
	if refusal != "" {
		log.Info("question refused", "access", "refuse", "by", by, "chars", chars, "reason", refusal)
		if at >= 0 {
			s.unqueue(old.Message)
		}
		if !q.Unsure {
			b.refuse(m.ID, now, refusal)
		}
		return s.save()
	}
	if at >= 0 {
		s.Queue[at] = q
	} else {
		s.Queue = append(s.Queue, q)
		if q.Unsure {
			b.heard = append(b.heard, now)
		}
	}
	b.collect(q)
	if err := s.save(); err != nil {
		return err
	}
	log.Info("question accepted", "access", "allow", "by", by, "chars", chars, "files", len(files), "joined", at >= 0, "waiting", len(s.Queue))
	if counts {
		b.see(m.ID)
	}
	return nil
}

// thought is the question in one message that passed the gate.
func (c Config) thought(m kallisti.Message, text, by string) question {
	files, left := c.files(m)
	return question{Message: m.ID, User: *m.AuthorID, Text: text, Reply: m.Reply != nil, Files: files, FilesLeft: left, Unsure: by == byNone, Said: m.At}
}

// overRate reports whether an owner has no clear question left for now.
func (b *Bridge) overRate(user uint32, now time.Time) bool {
	l := b.cfg.Limits
	return b.store.asked(user, now.Add(-time.Minute)) >= l.PerMinute || b.store.asked(user, now.Add(-time.Hour)) >= l.PerHour
}

// see shows that the bridge has a clear question.
func (b *Bridge) see(message int64) {
	b.start(func() func() error {
		err := b.server.React(context.Background(), b.cfg.Channel, message, received)
		return func() error {
			if err != nil {
				b.log.Warn("reaction failed", "message", message, "error", err)
			}
			return nil
		}
	})
}

// refuse posts a refusal, one in ten seconds, so that a flood does not make
// another one.
func (b *Bridge) refuse(message int64, now time.Time, say string) {
	if now.Sub(b.lastRefusal) > 10*time.Second && len(b.store.Outbox) < maxOutbox {
		b.lastRefusal = now
		b.store.enqueue(message, now, say)
	}
}

// asks reports whether a question is clearly for the bot and is not empty.
func (q question) asks() bool { return q.Message != 0 && !q.Unsure && !q.empty() }

// empty reports whether a question has no text and no file of its own.
func (q question) empty() bool { return q.Text == "" && len(q.Files) == 0 }

// join adds a later message to a question. One clear address counts for all.
func join(old, q question) question {
	old.Parts = append(old.ids(), q.Message)
	old.First = cmp.Or(old.First, old.Message)
	old.Text = strings.TrimSpace(old.Text + "\n" + q.Text)
	old.Files, old.FilesLeft = slices.Concat(old.Files, q.Files), old.FilesLeft+q.FilesLeft
	old.Reply = old.Reply || q.Reply
	old.Unsure = old.Unsure && q.Unsure
	old.Message, old.Last, old.Said = q.Message, q.Last, q.Said
	return old
}

// ready reports whether a question is complete: its owner wrote nothing for a
// moment, or for long enough. It then changes no more.
func (b *Bridge) ready(q question, now time.Time) bool {
	if b.typing != nil && b.typing() {
		return false
	}
	return now.Sub(q.Last) >= b.quiet || now.Sub(q.At) >= b.longest
}

// next returns the question to send now, or nil. Clear ones go first.
func (b *Bridge) next(now time.Time) *question {
	var unsure *question
	for i := range b.store.Queue {
		q := &b.store.Queue[i]
		switch {
		case !b.ready(*q, now):
		case q.Failed != nil && (b.store.Outage != nil || b.store.Open != nil || b.reacting[q.Message] || now.Before(b.probeAfter)):
			// A second attempt never goes to an Orca that is offline.
		case !q.Unsure:
			return q
		case unsure == nil:
			unsure = q
		}
	}
	return unsure
}

// waiting counts the questions in the queue that are unsure, or that are not.
func (s *state) waiting(unsure bool) int {
	n := 0
	for _, q := range s.Queue {
		if q.Unsure == unsure {
			n++
		}
	}
	return n
}

// unanswered counts the unsure questions that Orca got since a time.
func (s *state) unanswered(since time.Time) int {
	n := 0
	for _, q := range s.Late {
		if q.Unsure && !q.Ended && q.Sent.After(since) {
			n++
		}
	}
	return n
}

func countSince(times []time.Time, since time.Time) int {
	n := 0
	for _, t := range times {
		if t.After(since) {
			n++
		}
	}
	return n
}

// note keeps a message as context for later questions, when it is from an
// owner or from kali itself. A member's text and a reply to a member, which can
// have titles that strangers wrote, are left out.
func (b *Bridge) note(m kallisti.Message) {
	switch {
	case m.Channel != b.cfg.Channel:
	case slices.Contains(b.store.Own, m.ID):
		b.keep(said{id: m.ID, at: time.UnixMilli(m.At), From: "kali", Text: m.Text})
	case refuse(b.cfg, m) == "" && b.cfg.role(*m.AuthorID) == roleOwner:
		files, _ := b.cfg.files(m)
		b.keep(said{id: m.ID, at: time.UnixMilli(m.At), From: "owner", User: *m.AuthorID, Text: m.Text, Files: len(files)})
	}
}

// noteOwn keeps a message that the bridge posted.
func (b *Bridge) noteOwn(id int64, text string) {
	b.keep(said{id: id, at: time.Now(), From: "kali", Text: text})
}

func (b *Bridge) keep(m said) {
	m.Text = strings.TrimSpace(m.Text)
	if m.Text == "" && m.Files == 0 || slices.ContainsFunc(b.recent, func(o said) bool { return o.id == m.id }) {
		return
	}
	m.Text = brief(m.Text)
	b.recent = append(b.recent, m)
	slices.SortFunc(b.recent, func(x, y said) int { return cmp.Compare(x.id, y.id) })
	b.recent = b.recent[max(0, len(b.recent)-keepRecent):]
}

// brief cuts the text of a message for the context.
func brief(text string) string {
	if r := []rune(text); len(r) > recentChars {
		return string(r[:recentChars]) + "…"
	}
	return text
}

// before returns the newest messages from before a question.
func (b *Bridge) before(q question) []said {
	first := cmp.Or(q.First, q.Message)
	var out []said
	for _, m := range b.recent {
		if m.id < first && q.At.Sub(m.at) < recentAge {
			out = append(out, m)
		}
	}
	return out[max(0, len(out)-maxRecent):]
}
