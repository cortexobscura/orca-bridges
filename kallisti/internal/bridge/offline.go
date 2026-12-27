package bridge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/core/secret"
)

const (
	sayFault     = "I still cannot reach the bot. My owner must check the bridge. Your messages wait."
	sayOwnerHelp = "The bot is offline. These commands work now, after my name: `help`, `status`, `prs`. The bot gets your other messages when it is back."
	// How long the bridge waits before it looks for Orca again, in ticks.
	maxProbeTicks = 15
)

// outage is a time in which Orca does not run. It is in the state file, so that
// a restart of the bridge does not start it again.
type outage struct {
	Since time.Time `json:"since"`
	// Told is true when the channel got the offline message.
	Told bool `json:"told,omitempty"`
	// Warned is true when the channel heard that the owner must check the bridge.
	Warned bool `json:"warned,omitempty"`
	// Missed has the messages for the bot, oldest first. Lost counts the ones
	// that were too many or too old.
	Missed []question `json:"missed,omitempty"`
	Lost   int        `json:"lost,omitempty"`
}

// isOffline reports whether err is Orca's own word that it does not run.
func isOffline(err error) bool {
	var refused *orca.Error
	return errors.As(err, &refused) && refused.Code == "runtime_unavailable"
}

// notReady is the log text for a failed check of the target.
func notReady(err error) string {
	if isOffline(err) {
		return "orca is not ready"
	}
	return "the check of the mailbox and the chat failed"
}

// offlineText is the message of the configuration for one user. The name comes
// from the chat, so anything that is no plain name is left out, and the text
// cannot call the whole channel.
func (c Config) offlineText(name string) string {
	if !username.MatchString(name) {
		name = "there"
	}
	return pingAll.ReplaceAllString(secrets.Redact(secret.Clean(strings.ReplaceAll(c.Offline, "{user}", name))), "@\u200b$1")
}

// hold keeps a question that surely did not reach the bot until Orca is back.
// The first one of an outage gets the offline message.
func (b *Bridge) hold(q question, now time.Time) error {
	s := b.store
	s.unqueue(q.Message)
	if s.Outage == nil && b.unproven != nil {
		s.Outage, b.unproven = b.unproven, nil
		b.probeLater(now)
		b.log.Debug("orca is still offline")
	}
	if s.Outage == nil {
		s.Outage = &outage{Since: now}
		b.probeFails, b.probeAfter = 0, now.Add(b.tick)
		b.log.Warn("orca is offline")
	}
	o := s.Outage
	if !o.Told {
		o.Told = true
		s.enqueue(q.Message, now, b.cfg.offlineText(b.names[q.User]))
	}
	if do := b.commandIn(q); do != cmdOther {
		b.log.Info("command of an owner while orca is offline", "message", q.Message, "user", q.User)
		b.ownerCommand(q.Message, do, now)
		return s.save()
	}
	if len(q.Missed) > 0 {
		o.Missed, o.Lost = append(o.Missed, q.Missed...), o.Lost+q.Lost
	} else {
		o.Missed = append(o.Missed, q)
	}
	o.trim(b.cfg.Limits, now)
	b.log.Info("message waits for orca", "message", q.Message, "user", q.User, "waiting", len(o.Missed), "lost", o.Lost)
	return s.save()
}

// commandIn returns the command that an owner's question is while Orca is
// offline, or cmdOther.
func (b *Bridge) commandIn(q question) command {
	if len(q.Missed) > 0 || len(q.Files) > 0 || q.Unsure {
		return cmdOther
	}
	return commandOf(q.Text, b.cfg.Username)
}

// trim drops the messages that are too old, and then the oldest ones that are
// too many, and the oldest files that are too many, with the messages that had
// nothing else. It reports whether it dropped a message.
func (o *outage) trim(l Limits, now time.Time) bool {
	n := len(o.Missed)
	o.Missed = slices.DeleteFunc(o.Missed, func(q question) bool { return now.Sub(q.At) > l.offlineAge() })
	o.Missed = o.Missed[max(0, len(o.Missed)-l.OfflineMessages):]
	limitFiles(o.Missed)
	o.Missed = slices.DeleteFunc(o.Missed, func(q question) bool { return q.empty() && q.FilesLeft > 0 })
	o.Lost += n - len(o.Missed)
	return len(o.Missed) != n
}

// ownerCommand answers an owner with no model, as a member always is. The fixed
// words go with the owner's answers, so no pause of the members drops them. The
// list of pull requests does not: the bot gets what is posted there as context,
// and strangers write the titles. The caller saves the state.
func (b *Bridge) ownerCommand(message int64, do command, now time.Time) {
	switch do {
	case cmdHelp:
		b.store.enqueue(message, now, sayOwnerHelp)
	case cmdStatus:
		b.store.enqueue(message, now, "I am running, since "+clock(b.members.started)+". The bot is offline, since "+clock(b.store.Outage.Since)+".")
	default:
		b.command(message, do, now)
	}
}

// probeLater sets the time of the next look for Orca, later after each failure.
func (b *Bridge) probeLater(now time.Time) {
	b.probeAfter = now.Add(min(b.backoff(b.probeFails), maxProbeTicks*b.tick))
	b.probeFails++
}

// probe looks whether Orca is back. Then all missed messages become one
// question, before the others.
func (b *Bridge) probe(ctx context.Context) {
	find := b.target(ctx)
	b.sending = true
	b.start(func() func() error {
		p, err := find()
		return func() error {
			b.sending = false
			b.moved(p)
			s, now := b.store, time.Now()
			if err != nil || ctx.Err() != nil {
				b.probeLater(now)
				b.log.Debug("orca is not back", "error", err)
				if ctx.Err() == nil {
					b.fault(err, now)
				}
				return s.save()
			}
			o := s.Outage
			o.trim(b.cfg.Limits, now)
			b.log.Info("orca is back", "missed", len(o.Missed), "lost", o.Lost)
			s.Outage = nil
			b.faults = nil
			if len(o.Missed) > 0 {
				s.Queue = slices.Insert(s.Queue, 0, bundle(o.Missed, o.Lost, now))
				if s.Open == nil {
					b.unproven = &outage{Since: o.Since, Told: o.Told, Warned: o.Warned}
				}
			}
			return s.save()
		}
	})
}

// fault notes why a look for Orca failed. An Orca that runs, but whose mailbox
// or chat is not usable, can need the owner. The channel hears that one time in
// an outage, and only when the fault stays. The messages still wait.
func (b *Bridge) fault(err error, now time.Time) {
	if isOffline(err) {
		b.faults = nil
		return
	}
	if b.faults == nil {
		b.faults, b.faultSince = map[string]bool{}, now
	}
	if cause := err.Error(); !b.faults[cause] {
		b.faults[cause] = true
		b.log.Warn(notReady(err), "error", err)
	}
	o := b.store.Outage
	if n := len(o.Missed); n > 0 && !o.Warned && now.Sub(b.faultSince) >= b.faultWait {
		o.Warned = true
		b.store.enqueue(o.Missed[n-1].Message, now, sayFault)
	}
}

// rebundle is a question of missed messages with only some of them.
func (q question) rebundle(missed []question) question {
	n := bundle(missed, q.Lost, q.At)
	n.Failed, n.Sent = q.Failed, q.Sent
	return n
}

// bundle makes one question of the messages from an outage. The answer goes to
// the newest one. It is clear when one of them is.
func bundle(missed []question, lost int, at time.Time) question {
	last := missed[len(missed)-1]
	q := question{Message: last.Message, First: missed[0].Message, User: last.User, Unsure: true, At: wall(at), Missed: missed, Lost: lost}
	if first := missed[0].First; first != 0 {
		q.First = first
	}
	for _, m := range missed {
		q.Unsure = q.Unsure && m.Unsure
	}
	return q
}
