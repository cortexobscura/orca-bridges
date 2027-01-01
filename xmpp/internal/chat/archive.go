package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	mam     = "urn:xmpp:mam:2"
	forward = "urn:xmpp:forward:0"
	delay   = "urn:xmpp:delay"
	rsm     = "http://jabber.org/protocol/rsm"
)

// An Item is one message of the archive of the own account.
type Item struct {
	// ID is the one of the server, the same as in the stanza-id of the message. It is the
	// clock of the server, so two messages can have the same one: see key.
	ID      string
	Time    time.Time
	Message *Node
}

// A Query says which part of the archive to read.
type Query struct {
	With  string    // only the messages from and to this address
	Start time.Time // only from this time on
	After string    // only what comes after this id
	Max   int       // of one page
	Last  bool      // the last page, and not the first
}

// archived keeps a message of the archive for the question that it belongs to. Only the own
// account can send one: another account can send the same form with other words in it.
func (s *Session) archived(n *Node) bool {
	r := n.Child(mam, "result")
	if r == nil || n.Name.Local != "message" || !s.own(n.Attr["from"]) {
		return false
	}
	f := r.Child(forward, "forwarded")
	m := f.Child(client, "message")
	if m == nil {
		return false
	}
	item := Item{ID: r.Attr["id"], Message: m}
	if d := f.Child(delay, "delay"); d != nil {
		item.Time, _ = time.Parse(time.RFC3339, d.Attr["stamp"])
	}
	s.lock.Lock()
	defer s.lock.Unlock()
	if q := s.waiting[r.Attr["queryid"]]; q != nil {
		q.found = append(q.found, item)
	}
	return true
}

// Page reads one page of the archive. last says that nothing comes after it.
func (s *Session) Page(ctx context.Context, q Query) (items []Item, last bool, err error) {
	n, items, err := s.page(ctx, q)
	if err != nil {
		return nil, false, err
	}
	return items, n.Attr["complete"] == "true", nil
}

// page also gives the word of the server about the page.
func (s *Session) page(ctx context.Context, q Query) (fin *Node, items []Item, err error) {
	id := ID()
	var b strings.Builder
	field := func(name, value string) {
		fmt.Fprintf(&b, "<field var='%s'><value>%s</value></field>", name, Escape(value))
	}
	fmt.Fprintf(&b, "<query xmlns='%s' queryid='%s'><x xmlns='jabber:x:data' type='submit'>", mam, id)
	field("FORM_TYPE", mam)
	if q.With != "" {
		field("with", q.With)
	}
	if !q.Start.IsZero() {
		field("start", q.Start.UTC().Format("2006-01-02T15:04:05.000000Z"))
	}
	fmt.Fprintf(&b, "</x><set xmlns='%s'><max>%d</max>", rsm, q.Max)
	if q.After != "" {
		fmt.Fprintf(&b, "<after>%s</after>", Escape(q.After))
	}
	if q.Last {
		b.WriteString("<before/>")
	}
	b.WriteString("</set></query>")
	n, items, err := s.ask(ctx, id, "", "set", b.String())
	if err != nil {
		return nil, nil, err
	}
	if fin = n.Child(mam, "fin"); fin == nil {
		return nil, nil, errors.New("the archive gave no end")
	}
	return fin, items, nil
}

// key tells two messages apart that have one id. The address is the one that the server
// wrote, with the resource. The id of the sender can be as long as a message, so the key has
// only a hash of it.
func (i Item) key() string {
	h := sha256.Sum256([]byte(i.Message.Attr["from"] + " " + i.Message.Attr["id"]))
	return i.ID + " " + hex.EncodeToString(h[:12])
}

// walk reads the archive from the start of the query to its end, and gives each message one
// time. A page starts again at the last id of the one before, because the twin of the last
// message can stand behind the end of a page.
func (s *Session) walk(ctx context.Context, q Query, each func(Item) error) error {
	seen := map[string]bool{}
	for empty := 0; ; {
		items, last, err := s.Page(ctx, q)
		if err != nil {
			return err
		}
		for _, i := range items {
			if i.ID == "" || i.Time.IsZero() {
				return errors.New("a message of the archive has no id or no time")
			}
			if seen[i.key()] {
				continue
			}
			seen[i.key()] = true
			if err = each(i); err != nil {
				return err
			}
		}
		if last {
			return nil
		}
		if len(items) == 0 {
			// ejabberd did this one time while messages came in.
			if empty++; empty == 3 {
				return errors.New("the archive gives empty pages that are not the last one")
			}
			continue
		}
		next := items[len(items)-1].ID
		for n := len(items) - 1; n >= 0; n-- {
			if items[n].ID != next {
				next = items[n].ID
				break
			}
		}
		if next == q.After {
			return errors.New("the pages of the archive are too small")
		}
		q.After = next
	}
}

// All reads the archive from the start of the query to its end.
func (s *Session) All(ctx context.Context, q Query) (all []Item, err error) {
	err = s.walk(ctx, q, func(i Item) error { all = append(all, i); return nil })
	return all, err
}

// ErrArchive is for a server that answers, and does not keep all messages of the account.
var ErrArchive = errors.New("the archive of this account does not keep all messages")

// ErrArchiveOff is the ErrArchive that Enable can repair.
var ErrArchiveOff = fmt.Errorf("%w: it is off", ErrArchive)

// Enable turns the archive of the own account on, and looks if it is on then. The question
// has no address, so the server can take it only for the account of the login.
func (s *Session) Enable(ctx context.Context) error {
	_, err := s.Ask(ctx, "", "set", "<prefs xmlns='"+mam+"' default='always'><always/><never/></prefs>")
	if Denied(err) {
		return fmt.Errorf("%w: the server does not turn it on: %w", ErrArchive, err)
	}
	if err != nil {
		return err
	}
	if err = s.Archive(ctx); errors.Is(err, ErrArchiveOff) {
		return fmt.Errorf("%w: the server took the order to turn it on, and it is still off", ErrArchive)
	}
	return err
}

// Archive fails when the server does not keep all messages of this account.
func (s *Session) Archive(ctx context.Context) error {
	n, err := s.Ask(ctx, "", "get", "<prefs xmlns='"+mam+"'/>")
	if Denied(err) {
		return fmt.Errorf("%w: the server has none: %w", ErrArchive, err)
	}
	if err != nil {
		return err
	}
	p := n.Child(mam, "prefs")
	if p == nil {
		return ErrArchive
	}
	if never := p.Child(mam, "never"); never != nil && len(never.Nodes) > 0 {
		return fmt.Errorf("%w: it leaves somebody out", ErrArchive)
	}
	if p.Attr["default"] != "always" {
		return ErrArchiveOff
	}
	return nil
}

// First gives the time of the oldest message of the bot to itself that the archive still has,
// or zero when it has none. Clock writes them. A server takes old messages away, after some
// days or when there are too many. What is newer than this is all there.
//
// It must not ask for the oldest message of anybody: a stranger can write xml that go cannot
// read, and then each login would end here.
func (s *Session) First(ctx context.Context) (time.Time, error) {
	items, _, err := s.Page(ctx, Query{With: s.Self, Max: 1})
	if err != nil || len(items) == 0 {
		return time.Time{}, err
	}
	return items[0].Time, nil
}

// Empty says if the archive has nothing at all, of nobody. It asks only for the number of the
// messages, see First. A server that does not tell it gives false.
func (s *Session) Empty(ctx context.Context) (bool, error) {
	fin, _, err := s.page(ctx, Query{})
	if err != nil {
		return false, err
	}
	count := fin.Child(rsm, "set").Child(rsm, "count")
	return count != nil && strings.TrimSpace(count.Text) == "0", nil
}

// Sent looks in the archive for a message of the bot that was sent after a time. Ask it
// after a new login with the same resource, which ends the old connection.
func (s *Session) Sent(ctx context.Context, to, id string, after time.Time) (bool, error) {
	all, err := s.All(ctx, Query{With: to, Start: after.Add(-Overlap), Max: 50})
	if err != nil {
		return false, err
	}
	for _, i := range all {
		if bare(i.Message.Attr["from"]) == s.Self && i.Message.Attr["id"] == id {
			return true, nil
		}
	}
	return false, nil
}

// Overlap is how far an Inbox goes back behind its place. The server makes the id of a
// message some time before it writes it, so a message can appear below a newer one.
const Overlap = time.Minute

// keepDone is how many handled messages an Inbox remembers at least, for Back.
const keepDone = 200

// An Inbox is the place in the archive for one address. Its fields can go in a file.
// Done has each handled message that is not older than the oldest one in it.
type Inbox struct {
	With string               `json:"with"`
	Time time.Time            `json:"time"`
	Done map[string]time.Time `json:"done"`
}

// Read gives each new message one time to handle, the oldest first. When handle fails it
// stops there, and the message comes again the next time.
//
// now is the time of the server. The place never goes over it: when the clock of the server is
// ahead for a while, what comes after its repair has an older time.
func (b *Inbox) Read(ctx context.Context, s *Session, size int, now time.Time, handle func(Item) error) error {
	q := Query{With: b.With, Max: size}
	if !b.Time.IsZero() {
		q.Start = b.Time.Add(-Overlap)
	}
	if b.Done == nil {
		b.Done = map[string]time.Time{}
	}
	err := s.walk(ctx, q, func(i Item) error {
		if _, ok := b.Done[i.key()]; ok {
			return nil
		}
		if err := handle(i); err != nil {
			return err
		}
		b.Done[i.key()] = i.Time
		at := i.Time
		if at.After(now) {
			at = now
		}
		if at.After(b.Time) {
			b.Time = at
		}
		return nil
	})
	old := b.Time.Add(-2 * Overlap)
	if all := slices.SortedFunc(maps.Values(b.Done), time.Time.Compare); len(all) > keepDone {
		if at := all[len(all)-keepDone]; at.Before(old) {
			old = at
		}
		maps.DeleteFunc(b.Done, func(_ string, at time.Time) bool { return at.Before(old) })
	}
	return err
}

// Back is for a clock of the server that went back to now, behind the place. What came since
// then is older than the place. So the next Read begins at the oldest message in Done, and
// what is not in Done is new. When Done does not go back to now, nobody can tell what is new,
// and Back passes over all that is there. With nothing in Done, all of it is new.
func (b *Inbox) Back(ctx context.Context, s *Session, size int, now time.Time) error {
	if len(b.Done) == 0 {
		if b.Time.After(now) {
			b.Time = now
		}
		return nil
	}
	var oldest time.Time
	for _, at := range b.Done {
		if oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
	}
	if !oldest.After(now) {
		b.Time = oldest.Add(Overlap)
		return nil
	}
	over := Inbox{With: b.With, Time: now}
	if err := over.Read(ctx, s, size, now, func(Item) error { return nil }); err != nil {
		return err
	}
	*b = over
	return nil
}
