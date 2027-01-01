package chat

import (
	"context"
	"encoding/xml"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	self  = "bot@chat.test"
	owner = "owner@chat.test"
)

// A fake is the other end of a session. It answers questions to the archive from a list.
type fake struct {
	t    *testing.T
	conn net.Conn

	lock    sync.Mutex
	archive []stored // in the order of the ids
	before  func()   // runs before each answer of the archive
	empty   int      // so many pages have nothing in them, and are not the last one
	got     chan *Node
}

type stored struct {
	id               int // also the time in milliseconds
	from, name, text string
}

func (f *fake) send(text string) {
	if _, err := f.conn.Write([]byte(text)); err != nil {
		f.t.Error(err)
	}
}

func (f *fake) add(s ...stored) {
	f.lock.Lock()
	defer f.lock.Unlock()
	f.archive = append(f.archive, s...)
	slices.SortStableFunc(f.archive, func(a, b stored) int { return a.id - b.id })
}

func start(t *testing.T, on func(*Node)) (*Session, *fake) {
	a, b := net.Pipe()
	if on == nil {
		on = func(*Node) {}
	}
	s := &Session{Self: self, Full: self + "/one", Domain: "chat.test", on: on, conn: a, waiting: map[string]*question{}, done: make(chan struct{})}
	f := &fake{t: t, conn: b, got: make(chan *Node, 100)}
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	stream := func(c net.Conn) *xml.Decoder {
		d := xml.NewDecoder(c)
		d.DefaultSpace = client
		return d
	}
	go s.listen(stream(a))
	go func() {
		d := stream(b)
		for {
			t, err := d.Token()
			if err != nil {
				return
			}
			if start, ok := t.(xml.StartElement); ok {
				n, err := read(d, start)
				if err != nil {
					return
				}
				if q := n.Child(mam, "query"); q != nil {
					go f.page(n.Attr["id"], q)
					continue
				}
				f.got <- n
			}
		}
	}()
	return s, f
}

func at(id int) time.Time { return time.UnixMilli(int64(id)).UTC() }

func (f *fake) page(id string, q *Node) {
	f.lock.Lock()
	defer f.lock.Unlock()
	if f.before != nil {
		f.before()
	}
	if f.empty > 0 {
		f.empty--
		f.send(fmt.Sprintf("<iq type='result' id='%s'><fin xmlns='%s' complete='false'/></iq>", id, mam))
		return
	}
	var from time.Time
	for _, v := range q.Child("jabber:x:data", "x").Nodes {
		if v.Attr["var"] == "start" {
			from, _ = time.Parse(time.RFC3339, v.Nodes[0].Text)
		}
	}
	set := q.Child(rsm, "set")
	most, _ := strconv.Atoi(set.Child(rsm, "max").Text)
	after := -1
	if a := set.Child(rsm, "after"); a != nil {
		after, _ = strconv.Atoi(a.Text)
	}
	var found []stored
	for _, s := range f.archive {
		if s.id > after && !at(s.id).Before(from) {
			found = append(found, s)
		}
	}
	complete := len(found) <= most
	found = found[:min(len(found), most)]
	for _, s := range found {
		f.send(fmt.Sprintf("<message from='%s' to='%s/one'><result xmlns='%s' queryid='%s' id='%d'><forwarded xmlns='%s'><delay xmlns='%s' stamp='%s'/>"+
			"<message xmlns='jabber:client' from='%s' to='%s' id='%s' type='chat'><body>%s</body></message></forwarded></result></message>",
			self, self, mam, q.Attr["queryid"], s.id, forward, delay, at(s.id).Format(time.RFC3339Nano), s.from, self, s.name, s.text))
	}
	f.send(fmt.Sprintf("<iq type='result' id='%s'><fin xmlns='%s' complete='%v'/></iq>", id, mam, complete))
}

func message(id int, name string) stored {
	return stored{id: id, from: owner + "/phone", name: name, text: name}
}

// names reads an inbox and gives what it handles.
func names(t *testing.T, s *Session, b *Inbox, size int) []string {
	t.Helper()
	var got []string
	if err := b.Read(t.Context(), s, size, time.Now(), func(i Item) error { got = append(got, i.Message.Attr["id"]); return nil }); err != nil {
		t.Fatal(err)
	}
	return got
}

func same(t *testing.T, got []string, want string) {
	t.Helper()
	if strings.Join(got, " ") != want {
		t.Errorf("got %q, want %q", strings.Join(got, " "), want)
	}
}

func short(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}
