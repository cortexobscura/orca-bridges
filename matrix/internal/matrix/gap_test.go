package matrix

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const testRoom = "!room:example.org"

func gapClient(t *testing.T, answer func(from string) string) (c *Client, asked *int) {
	asked = new(int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*asked++
		w.Header().Set("Content-Type", "application/json")
		out := answer(r.URL.Query().Get("from"))
		if out == "" {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_, _ = fmt.Fprint(w, out)
	}))
	t.Cleanup(server.Close)
	c = openTest(t, server.URL)
	c.pairing = &Pairing{Room: testRoom, Word: "$word"}
	return c, asked
}

func gapped(from string) (*mautrix.RespSync, func() string) {
	room := &mautrix.SyncJoinedRoom{}
	room.Timeline.Limited, room.Timeline.PrevBatch = true, from
	room.Timeline.Events = []*event.Event{{ID: "$new"}}
	resp := &mautrix.RespSync{}
	resp.Rooms.Join = map[id.RoomID]*mautrix.SyncJoinedRoom{testRoom: room}
	return resp, func() string {
		var names []string
		for _, evt := range room.Timeline.Events {
			names = append(names, evt.ID.String()+strings.TrimPrefix(evt.Type.Type, "m.room.message"))
		}
		return strings.Join(names, " ")
	}
}

// A homeserver can answer the question about a gap with anything.
func TestGapAnswers(t *testing.T) {
	flood := func(from string) string {
		var all []string
		for i := range gapPage {
			all = append(all, fmt.Sprintf(`{"event_id":"$%s-%d"}`, from, i))
		}
		return `{"chunk":[` + strings.Join(all, ",") + `],"end":"` + from + `x"}`
	}
	for what, c := range map[string]struct {
		from   string
		answer func(string) string
		want   string // or a count
		asked  int
		lost   bool
	}{
		"two pages, and an event two times": {"a", func(from string) string {
			if from == "a" {
				return `{"chunk":[{"event_id":"$new"},{"event_id":"$3"},null,{"event_id":"$x","type":"m.room.encrypted","content":"x"},{"event_id":"$2"}],"end":"b"}`
			}
			return `{"chunk":[{"event_id":"$2"},{"event_id":"$1"}]}`
		}, "$1 $2 $xorca.unreadable orca.unreadable orca.unreadable $3 $new", 2, false},
		"up to the word of the pairing": {"a", func(string) string {
			return `{"chunk":[{"event_id":"$2"},{"event_id":"$word"},{"event_id":"$0"}],"end":"b"}`
		}, "$2 $new", 1, false},
		"the same place again": {"a", func(string) string { return `{"chunk":[{"event_id":"$1"}],"end":"a"}` }, "$1 $new", 1, false},
		"no place to start":    {"", func(string) string { return `{}` }, "$new", 0, true},
		"no end":               {"a", flood, "501", 5, true},
		"empty pages, no end":  {"a", func(from string) string { return `{"chunk":[],"end":"` + from + `x"}` }, "$new", 5, true},
	} {
		t.Run(what, func(t *testing.T) {
			client, asked := gapClient(t, c.answer)
			resp, names := gapped(c.from)
			lost, err := client.fill(t.Context(), resp)
			got := names()
			if c.want == "501" {
				got = fmt.Sprint(len(strings.Fields(got)))
			}
			if err != nil || got != c.want || lost != c.lost || *asked != c.asked {
				t.Errorf("%s, lost %v, %d questions, %v", got, lost, *asked, err)
			}
		})
	}
}

// With no good answer the token waits, but not for ever.
func TestGapFails(t *testing.T) {
	for _, bad := range []string{"", "null"} {
		client, _ := gapClient(t, func(string) string { return bad })
		resp, names := gapped("a")
		for range 5 {
			if _, err := client.fill(t.Context(), resp); err == nil {
				t.Fatal("the batch goes on with a hole")
			}
		}
		client.gapSince = client.gapSince.Add(-gapTime)
		if lost, err := client.fill(t.Context(), resp); err != nil || !lost || names() != "$new" {
			t.Errorf("after some minutes: lost %v, %v", lost, err)
		}
		if _, err := client.fill(t.Context(), resp); err == nil {
			t.Error("the next gap has no time of its own")
		}
		client.gapSince = client.gapSince.Add(3 * time.Hour) // the clock was set back
		_, _ = client.fill(t.Context(), resp)
		if client.gapSince.After(time.Now()) {
			t.Error("the time for a gap has no end")
		}
	}
}

// A homeserver can show a deleted event with nothing in it, and leave out the event
// that deleted it.
func TestDeletedEvent(t *testing.T) {
	client, _ := gapClient(t, func(string) string { return "" })
	client.owner = "@owner:example.org"
	resp, _ := gapped("a")
	resp.Rooms.Join[testRoom].Timeline.Events = []*event.Event{{ID: "$1", Sender: client.owner, Type: event.EventEncrypted}}
	b, err := client.read(t.Context(), resp, true)
	if err != nil || len(b.Deleted) != 1 || b.Deleted[0] != "$1" {
		t.Errorf("deleted: %v, %v", b.Deleted, err)
	}
}

func TestWhy(t *testing.T) {
	client, _ := gapClient(t, func(string) string { return "" })
	_, err := client.page(t.Context(), "a")
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatal("no error of the homeserver:", err)
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{err, "status 500"},
		{fmt.Errorf("sync %s: %w", testRoom, ErrToken), ErrToken.Error()},
		{errors.New("get https://example.org"), "cannot be reached"},
	} {
		if got := Why(c.err); !strings.Contains(got, c.want) || strings.Contains(got, "example.org") {
			t.Errorf("%v: %q", c.err, got)
		}
	}
}

// A connection can be dead with no error. The sync must end by itself, and the
// time for it must not reach into the work on the store.
func TestDeadConnection(t *testing.T) {
	if answerTime < 30*time.Second || answerTime > 2*time.Minute {
		t.Errorf("the time for an answer is %v", answerTime)
	}
	end := make(chan bool)
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-end }))
	defer server.Close()
	defer close(end)
	c := openTest(t, server.URL)
	c.mach.GetAccount().Shared, c.synced = true, true
	start := time.Now()
	err := c.Next(t.Context(), 200*time.Millisecond-answerTime, func(Batch) error { return nil })
	if err == nil || time.Since(start) > 10*time.Second || c.check() != nil {
		t.Errorf("after %v: %v, %v", time.Since(start), err, c.check())
	}
}
