package kallisti

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const token = "kallisti_pat_test"

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	c, err := New(s.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCheckServer(t *testing.T) {
	for server, ok := range map[string]bool{
		"https://chat.example.org": true, "https://chat.example.org/": true, "http://127.0.0.1:9": true,
		"http://chat.example.org": false, "http://localhost:9": false, "https://a@chat.example.org": false,
		"https://chat.example.org/path": false, "https://chat.example.org?x": false, "": false, "chat.example.org": false,
	} {
		if err := CheckServer(server); (err == nil) != ok {
			t.Errorf("%q: got %v", server, err)
		}
	}
}

func TestRequests(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/agent/channels":
			fmt.Fprint(w, `{"channels":[{"id":3,"name":"a"},{"id":9}]}`)
		case "GET /api/agent/channels/3/messages?limit=100&before=7":
			fmt.Fprint(w, `{"messages":[{"id":5,"channel":3,"text":"a","verified":true,"authorId":0},{"id":6,"channel":3,"verified":true}],"more":true}`)
		case "POST /api/agent/channels/3/messages":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"message":{"id":8,"authorId":4}}`)
		case "POST /api/agent/channels/3/messages/5/reactions":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.RequestURI())
		}
	})
	ctx := context.Background()
	if ids, err := c.Channels(ctx); err != nil || len(ids) != 2 || ids[1] != 9 {
		t.Errorf("channels: %v, %v", ids, err)
	}
	if list, err := c.ChannelList(ctx); err != nil || len(list) != 2 || list[0] != (Channel{3, "a"}) || list[1] != (Channel{9, ""}) {
		t.Errorf("channel list: %v, %v", list, err)
	}
	got, more, err := c.History(ctx, 3, 7)
	if err != nil || !more || len(got) != 2 {
		t.Fatalf("history: %+v, %v, %v", got, more, err)
	}
	if got[0].AuthorID == nil || *got[0].AuthorID != 0 || got[1].AuthorID != nil {
		t.Error("a missing author id must differ from id 0")
	}
	if m, err := c.Post(ctx, 3, 5, "x", "n"); err != nil || m.ID != 8 {
		t.Errorf("post: %+v, %v", m, err)
	}
	if err := c.React(ctx, 3, 5, "👀"); err != nil {
		t.Error(err)
	}
}

func TestFailures(t *testing.T) {
	for _, code := range []int{400, 401, 403, 404, 429, 500} {
		c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			fmt.Fprint(w, `{"error":"private words"}`)
		})
		_, err := c.Post(context.Background(), 3, 0, "x", "n")
		if Status(err) != code || strings.Contains(err.Error(), "private") {
			t.Errorf("%d: got %v", code, err)
		}
	}
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	if _, err := c.Post(context.Background(), 3, 0, "x", "n"); err == nil {
		t.Error("accepted an empty answer to a post")
	}
}

func TestNoTarget(t *testing.T) {
	const reason = `{"error":"the message to answer is not in this channel"}`
	for name, c := range map[string]struct {
		code int
		body string
		want bool
	}{
		"deleted":      {400, reason, true},
		"other reason": {400, `{"error":"private words"}`, false},
		"other status": {404, reason, false},
		"no json":      {400, "the message to answer is not in this channel", false},
		"no body":      {400, "", false},
		"too long":     {400, strings.Repeat(" ", maxReason) + reason, false},
	} {
		s := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.code)
			fmt.Fprint(w, c.body)
		})
		_, err := s.Post(context.Background(), 3, 5, "x", "n")
		if NoTarget(err) != c.want || Status(err) != c.code || strings.Contains(err.Error(), "in this channel") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestTokenDoesNotFollowRedirect(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) })
	if _, err := c.Channels(context.Background()); Status(err) != http.StatusFound || reached {
		t.Fatalf("got %v, reached %v", err, reached)
	}
}

func stream(body string, hold bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, body)
		_ = http.NewResponseController(w).Flush()
		if hold {
			<-r.Context().Done()
		}
	}
}

func TestEvents(t *testing.T) {
	c := serve(t, stream("event: ready\ndata: {}\n\n: ping\n\n"+
		"event: message-edited\ndata: {\"message\":{\"id\":1}}\n\n"+
		"event: message\ndata: {\"type\":\"message\",\ndata: \"message\":{\"id\":2,\"text\":\"a\\nb\"}}\n\n"+
		"event: message\ndata: {\"message\":{\"id\":3}}\n", false))
	ready, got := 0, []Message{}
	err := c.Events(context.Background(), func() { ready++ }, func(m Message) { got = append(got, m) })
	// The last event has no blank line: it was cut and must not count.
	if err == nil || ready != 1 || len(got) != 1 || got[0].ID != 2 || got[0].Text != "a\nb" {
		t.Fatalf("got ready %d, %+v, %v", ready, got, err)
	}
}

func TestEventsRefuses(t *testing.T) {
	for name, body := range map[string]string{
		"no ready": "event: message\ndata: {\"message\":{\"id\":2}}\n\n",
		"bad json": "event: ready\n\nevent: message\ndata: {\n\n",
		"long":     "event: ready\n\ndata: " + strings.Repeat("x", maxLine+1) + "\n\n",
	} {
		c := serve(t, stream(body, false))
		err := c.Events(context.Background(), func() {}, func(Message) { t.Errorf("%s: passed a message", name) })
		if err == nil || err.Error() == "kallisti stream ended" {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestSilentStreamEnds(t *testing.T) {
	c := serve(t, stream("event: ready\n\n", true))
	c.idle = 50 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- c.Events(context.Background(), func() {}, func(Message) {}) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a silent stream did not end")
	}
}

func TestPostNeverHoldsTheToken(t *testing.T) {
	var got string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"message":{"id":8}}`)
	})
	c.token = "a token of any form"
	if _, err := c.Post(context.Background(), 3, 0, "it is "+c.token+"!", "n"); err != nil || got != `{"text":"it is [removed]!","nonce":"n"}` {
		t.Errorf("got %s, %v", got, err)
	}
}
