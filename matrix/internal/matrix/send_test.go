package matrix

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// wake ends a wait, and never an answer that has begun.
func TestListenIsCut(t *testing.T) {
	const answer = `{"next_batch":"next"}`
	begun, asks := make(chan struct{}, 9), make(chan string, 9)
	var slow bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sync") {
			_, _ = w.Write([]byte(`{"device_keys":{"@owner:example.org":{"X":{}}},"one_time_key_counts":{"signed_curve25519":50}}`))
			return
		}
		asks <- r.URL.Query().Get("timeout")
		if !slow {
			begun <- struct{}{}
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(answer[:5]))
		w.(http.Flusher).Flush()
		begun <- struct{}{}
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(answer[5:]))
	}))
	defer server.Close()
	c := openTest(t, server.URL)
	wake := make(chan struct{}, 1)
	listen := func() (*string, error) {
		go func() {
			<-begun
			time.Sleep(100 * time.Millisecond) // the first byte is on its way
			wake <- struct{}{}
		}()
		resp, err := c.poll(t.Context(), 30*time.Second, wake)
		if err != nil {
			return nil, err
		}
		return &resp.NextBatch, nil
	}
	start := time.Now()
	if _, err := listen(); !errors.Is(err, ErrCut) || time.Since(start) > 5*time.Second {
		t.Errorf("a wait ends with %v after %v", err, time.Since(start))
	}
	if got := <-asks; got != "30000" {
		t.Errorf("it asks for %q", got)
	}
	slow = true
	if token, err := listen(); err != nil || *token != "next" {
		t.Errorf("an answer that has begun ends with %v", err)
	}
	if err := c.check(); err != nil {
		t.Errorf("the store: %v", err)
	}
	// the end of the program is no cut.
	slow = false
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-begun; cancel() }()
	if _, err := c.poll(ctx, 30*time.Second, nil); err == nil || errors.Is(err, ErrCut) {
		t.Errorf("a stop ends with %v", err)
	}
}

// A signal that comes after the end of a wait is for the next one.
func TestSignalAfterTheWait(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"next_batch":"next"}`)) }))
	defer server.Close()
	c := openTest(t, server.URL)
	wake := make(chan struct{}, 1)
	over, stop := context.WithCancel(t.Context())
	stop()
	for n := range 1000 {
		ctx := t.Context()
		if n%2 == 0 {
			ctx = over
		}
		if _, err := c.poll(ctx, 0, wake); err != nil && ctx != over {
			t.Fatal(err)
		}
		wake <- struct{}{}
		time.Sleep(50 * time.Microsecond)
		select {
		case <-wake:
		default:
			t.Fatalf("round %d: the signal is gone", n)
		}
	}
}

// What the homeserver says to a send, and what that means for the next try.
func TestPutErrors(t *testing.T) {
	code, body, header := 0, "", ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if header != "" {
			w.Header().Set("Retry-After", header)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	c := openTest(t, server.URL)
	put := func() error {
		kind, content := Out{Text: "👀", Reply: "$x", React: true}.event()
		_, err := c.hand(t.Context(), testRoom, "one", kind, content)
		return err
	}
	for _, one := range []struct {
		code         int
		body, header string
		refused      bool
		wait         time.Duration
		is           error
	}{
		{400, `{"errcode":"M_BAD_JSON"}`, "", true, 0, nil},
		{413, `<html>`, "", true, 0, nil},
		{400, `<html>`, "", false, 0, nil}, // from something between the two
		{403, `{"errcode":"M_FORBIDDEN"}`, "", false, 0, nil},
		{500, `{"errcode":"M_UNKNOWN"}`, "", false, 0, nil},
		{429, `{"errcode":"M_LIMIT_EXCEEDED"}`, "7", false, 7 * time.Second, nil},
		{429, `{"errcode":"M_LIMIT_EXCEEDED"}`, "999999", false, MaxAlone, nil},
		{503, `{"errcode":"M_UNKNOWN"}`, "7", false, 0, nil},
		{401, `{"errcode":"M_UNKNOWN_TOKEN"}`, "", false, 0, ErrToken},
	} {
		code, body, header = one.code, one.body, one.header
		err := put()
		if err == nil || errors.Is(err, ErrRefused) != one.refused || Wait(err) != one.wait || one.is != nil && !errors.Is(err, one.is) {
			t.Errorf("%d %s: %v, wait %v", one.code, one.body, err, Wait(err))
		}
		if NeedsSync(err) || strings.Contains(Why(err), "example.org") {
			t.Errorf("%d: %q", one.code, Why(err))
		}
	}
	// the reaction is there already.
	code, body, header = 400, `{"errcode":"M_DUPLICATE_ANNOTATION"}`, ""
	if err := put(); err != nil {
		t.Errorf("a second reaction: %v", err)
	}
	for _, err := range []error{ErrNoSync, ErrNoneNamed, ErrNoDevice, ErrOwnerChanged} {
		if !NeedsSync(fmt.Errorf("x: %w", err)) || Why(err) != err.Error() {
			t.Errorf("%v: %q", err, Why(err))
		}
	}
}
