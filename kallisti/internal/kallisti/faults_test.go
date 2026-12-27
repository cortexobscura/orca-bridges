package kallisti

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// One odd file of any person must not hide a page or end the stream.
func TestOddUploads(t *testing.T) {
	const page = `{"messages":[{"id":5,"uploads":[{"url":"/files/a/b","size":"x","width":1.5,"height":1e99,"name":"n"},7,null,{"url":["x"]}]},{"id":6,"uploads":{}},{"id":7,"uploads":null},{"id":8,"text":"hi"}]}`
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, page) })
	got, _, err := c.History(t.Context(), 3, 0)
	if err != nil || len(got) != 4 || got[3].Text != "hi" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if u := got[0].Uploads; len(u) != 4 || u[0] != (Upload{URL: "/files/a/b", Name: "n"}) || u[3] != (Upload{}) || len(got[1].Uploads) != 0 {
		t.Errorf("got %+v", got)
	}
}

// A 307 or 308 repeats a post with its body, so a redirect could also move an
// answer to another host, and not only the token.
func TestNoCallFollowsARedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("%s %s reached the other host", r.Method, r.URL)
	}))
	defer other.Close()
	ctx := context.Background()
	for _, code := range []int{301, 302, 303, 307, 308} {
		c := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, code) })
		_, _, history := c.History(ctx, 3, 0)
		_, post := c.Post(ctx, 3, 0, "x", "n")
		events := c.Events(ctx, func() { t.Error("ready") }, func(Message) { t.Error("message") })
		for name, err := range map[string]error{"history": history, "post": post, "react": c.React(ctx, 3, 5, "x"), "events": events} {
			if Status(err) != code {
				t.Errorf("%s, %d: got %v", name, code, err)
			}
		}
	}
}

func TestNewRefusesAnUnsafeServer(t *testing.T) {
	if c, err := New("http://chat.example.org", token); err == nil || c != nil {
		t.Fatalf("got %v, %v", c, err)
	}
}

func TestErrorsDoNotHoldTheToken(t *testing.T) {
	c := serve(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	if _, err := c.Channels(context.Background()); err == nil || Status(err) != 0 || strings.Contains(err.Error(), token) {
		t.Fatalf("got %v", err)
	}
}

func TestEventsNeedAnEventStream(t *testing.T) {
	const body = "event: ready\n\nevent: message\ndata: {\"message\":{\"id\":2}}\n\n"
	for name, c := range map[string]struct {
		code int
		kind string
	}{
		"token ended": {401, "text/event-stream"}, "banned": {403, "text/event-stream"}, "too many": {429, "text/event-stream"},
		"no content": {204, "text/event-stream"}, "html": {200, "text/html"}, "no type": {200, ""},
	} {
		client := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header()["Content-Type"] = []string{c.kind}
			w.WriteHeader(c.code)
			_, _ = io.WriteString(w, body)
		})
		err := client.Events(context.Background(), func() { t.Errorf("%s: ready", name) }, func(Message) { t.Errorf("%s: message", name) })
		want := c.code
		if want == 200 {
			want = 0
		}
		if err == nil || Status(err) != want {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestBadAnswers(t *testing.T) {
	ctx := context.Background()
	for name, body := range map[string]string{
		"cut": `{"messages":[{"id":1}`, "no list": `{"more":true}`, "null list": `{"messages":null}`, "text": `<html>`, "empty": ``,
		"id as text":       `{"messages":[{"id":1,"authorId":"1001"}]}`,
		"id that is large": `{"messages":[{"id":1,"authorId":4294968297}]}`,
		"negative id":      `{"messages":[{"id":1,"authorId":-1}]}`,
		"too large":        `{"messages":[]}` + strings.Repeat(" ", maxResponse),
	} {
		c := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
		if got, _, err := c.History(ctx, 3, 0); err == nil {
			t.Errorf("%s: got %+v", name, got)
		}
	}
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"channels":[{"id":3}]}`)
	})
	if ids, err := c.Channels(ctx); err == nil {
		t.Errorf("a cut connection gave %v", ids)
	}
	// The bridge repeats a post that has no proof of storage. The nonce makes
	// this safe.
	for _, body := range []string{`{}`, `{"message":{}}`, `{"message":{"id":0}}`, `{"message":null}`} {
		c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, body)
		})
		if m, err := c.Post(ctx, 3, 0, "x", "n"); err == nil {
			t.Errorf("post, %s: got %+v", body, m)
		}
	}
}

// Many data lines, each below the limit, must not fill the memory.
func TestEventOfManyLinesIsLimited(t *testing.T) {
	line := "data: " + strings.Repeat("x", maxLine/4) + "\n"
	c := serve(t, stream("event: ready\n\nevent: message\n"+strings.Repeat(line, 5)+"\n", false))
	err := c.Events(context.Background(), func() {}, func(Message) { t.Error("message") })
	if err == nil || !strings.Contains(err.Error(), "exceeds limit") {
		t.Fatalf("got %v", err)
	}
}

type answer string

func (a answer) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(string(a)))}, nil
}

// The stream holds what other people write. A message with no author id must
// never get one, and nothing counts before the server is ready.
func FuzzEvents(f *testing.F) {
	const ready = "event: ready\ndata: {}\n\n"
	for _, s := range []string{
		ready + "event: message\ndata: {\"message\":{\"id\":2,\"authorId\":1001,\"verified\":true}}\n\n",
		ready + "event: message\r\ndata: {\"message\":\ndata: {\"id\":2}}\r\n\r\n",
		ready + "event: message\ndata: {\"message\":{\"authorId\":null}}\n\n",
		ready + "event: message\ndata: {\"message\":{\"authorId\":-1}}\n\n",
		ready + "event: message\ndata: {\"message\":null}\n\n",
		ready + "event: message\n\n", ready + ready, ": ping\n\n", "data\n\n", "event: message\ndata: {}\n\n", "\xff\x00:\n\n", "",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		c := &Client{base: "http://127.0.0.1/", http: &http.Client{Transport: answer(body)}, idle: idleLimit}
		starts, got := 0, 0
		err := c.Events(context.Background(), func() { starts++ }, func(m Message) {
			got++
			if starts != 1 {
				t.Error("a message before ready")
			}
			// JSON can write the name of the field with escapes.
			if m.AuthorID != nil && !strings.Contains(strings.ToLower(body), "authorid") && !strings.Contains(body, `\`) {
				t.Errorf("an author id from nothing: %d", *m.AuthorID)
			}
		})
		if err == nil || errors.Is(err, context.Canceled) {
			t.Errorf("got %v", err)
		}
		if starts > 1 || got > strings.Count(body, "message") {
			t.Error(fmt.Sprint(starts, " starts, ", got, " messages"))
		}
	})
}
