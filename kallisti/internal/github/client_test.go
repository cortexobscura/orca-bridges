package github

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type fake func(*http.Request) (int, string, map[string]string)

func (f fake) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body, header := f(r)
	h := http.Header{}
	for k, v := range header {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

var sha = strings.Repeat("a", 40)

func pull(n int) string {
	return fmt.Sprintf(`{"number":%d,"title":"title %d","head":{"sha":"%s"}}`, n, n, sha)
}

func TestPulls(t *testing.T) {
	var urls []string
	c := New(fake(func(r *http.Request) (int, string, map[string]string) {
		urls = append(urls, r.URL.String())
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Body != nil {
			t.Errorf("%s %s has credentials or a body", r.Method, r.URL)
		}
		switch {
		case strings.Contains(r.URL.Path, "/pulls"):
			return 200, "[" + pull(6) + "," + pull(5) + "," + pull(4) + "," + pull(3) + "," + pull(2) + "," + pull(1) + "]", nil
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			return 200, `{"total_count":1,"check_runs":[{"status":"completed","conclusion":"success"}]}`, nil
		}
		return 200, `{"state":"pending","total_count":0}`, nil
	}))
	pulls, more, err := c.Pulls(t.Context(), "a/b")
	if err != nil || !more || len(pulls) != MaxPulls || pulls[0] != (Pull{6, "title 6", Passed}) {
		t.Fatalf("got %+v, %v, %v", pulls, more, err)
	}
	if len(urls) != callsEach || urls[0] != "https://api.github.com/repos/a/b/pulls?state=open&per_page=6" {
		t.Errorf("got %q", urls)
	}
}

func TestChecks(t *testing.T) {
	run := func(status, conclusion string) string {
		return `{"status":"` + status + `","conclusion":"` + conclusion + `"}`
	}
	good := run("completed", "success")
	for _, x := range []struct {
		total int
		runs  []string
		state string
		old   int
		want  Checks
	}{
		{0, nil, "pending", 0, None},
		{0, nil, "success", 1, Passed},
		{0, nil, "pending", 1, Running},
		{1, []string{good}, "failure", 1, Failed},
		{1, []string{good}, "error", 1, Failed},
		{1, []string{good}, "strange", 1, Unknown},
		{2, []string{good, run("completed", "skipped")}, "pending", 0, Passed},
		{2, []string{good, run("in_progress", "")}, "pending", 0, Running},
		{2, []string{run("queued", ""), run("completed", "timed_out")}, "pending", 0, Failed},
		{2, []string{good, run("completed", "new word")}, "pending", 0, Unknown},
		{101, []string{good}, "pending", 0, Unknown},
	} {
		c := New(fake(func(r *http.Request) (int, string, map[string]string) {
			if strings.HasSuffix(r.URL.Path, "/check-runs") {
				return 200, fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, x.total, strings.Join(x.runs, ",")), nil
			}
			return 200, fmt.Sprintf(`{"state":"%s","total_count":%d}`, x.state, x.old), nil
		}))
		if got, err := c.checks(t.Context(), "a/b", sha); err != nil || got != x.want {
			t.Errorf("%+v: got %q, %v", x, got, err)
		}
	}
}

func TestBrokenAnswers(t *testing.T) {
	later := fmt.Sprint(time.Now().Add(time.Hour).Unix())
	for name, x := range map[string]struct {
		code   int
		body   string
		header map[string]string
		want   error // nil: any other error
	}{
		"private or gone":  {404, `{}`, nil, ErrNotPublic},
		"moved":            {301, ``, map[string]string{"Location": "https://api.github.com/repositories/1/pulls"}, ErrNotPublic},
		"another host":     {302, ``, map[string]string{"Location": "https://example.org/"}, ErrNotPublic},
		"limit":            {403, `{}`, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": later}, ErrLimited},
		"second limit":     {403, `{}`, map[string]string{"X-RateLimit-Remaining": "9", "X-RateLimit-Reset": later, "Retry-After": "60"}, ErrLimited},
		"too many":         {429, `{}`, nil, ErrLimited},
		"server error":     {502, `private words`, nil, nil},
		"not json":         {200, `<html>`, nil, nil},
		"another shape":    {200, `{"number":1}`, nil, nil},
		"too large":        {200, "[" + strings.Repeat(" ", maxResponse) + "]", nil, nil},
		"commit is a path": {200, `[{"number":1,"title":"x","head":{"sha":"../../x"}}]`, nil, nil},
	} {
		calls := 0
		c := New(fake(func(*http.Request) (int, string, map[string]string) { calls++; return x.code, x.body, x.header }))
		_, _, err := c.Pulls(t.Context(), "a/b")
		if err == nil || (x.want != nil) != (errors.Is(err, ErrNotPublic) || errors.Is(err, ErrLimited)) || x.want != nil && !errors.Is(err, x.want) {
			t.Errorf("%s: got %v", name, err)
		}
		if calls != 1 || strings.Contains(fmt.Sprint(err), "private words") {
			t.Errorf("%s: %d calls, %v", name, calls, err)
		}
	}
}

// A refresh that cannot end inside the limit must not start.
func TestRateLimitIsKept(t *testing.T) {
	calls, reset := 0, time.Now().Add(time.Hour)
	c := New(fake(func(*http.Request) (int, string, map[string]string) {
		calls++
		return 200, `[]`, map[string]string{"X-RateLimit-Remaining": fmt.Sprint(callsEach - 1), "X-RateLimit-Reset": fmt.Sprint(reset.Unix())}
	}))
	if _, _, err := c.Pulls(t.Context(), "a/b"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Pulls(t.Context(), "a/b"); !errors.Is(err, ErrLimited) || calls != 1 {
		t.Errorf("got %v after %d calls", err, calls)
	}
	c.reset = time.Now().Add(-time.Second)
	if _, _, err := c.Pulls(t.Context(), "a/b"); err != nil || calls != 2 {
		t.Errorf("got %v after %d calls", err, calls)
	}
}

func TestValidRepository(t *testing.T) {
	for name, want := range map[string]bool{
		"a/b": true, "a-b/c.d_e": true, "a/.github": true,
		"": false, "a": false, "a/": false, "/b": false, "a/b/c": false, "a/.": false, "a/..": false, "a/b?x": false,
		"a/b#x": false, "a/b\n": false, "a /b": false, "../b": false, "a/%2e%2e": false,
	} {
		if ValidRepository(name) != want {
			t.Errorf("%q: want %v", name, want)
		}
	}
	c := New(fake(func(*http.Request) (int, string, map[string]string) { t.Error("a call"); return 500, "", nil }))
	if _, _, err := c.Pulls(t.Context(), "a/.."); err == nil {
		t.Error("accepted")
	}
}
