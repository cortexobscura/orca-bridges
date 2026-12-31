package masto

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A fake has numbered notifications. It gives the newest ones for min_id, as some
// servers do.
type fake struct{ ids []string }

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	low, page := max(q.Get("since_id"), q.Get("min_id")), []Notification{}
	limit := 0
	_, _ = fmt.Sscan(q.Get("limit"), &limit)
	for i := len(f.ids) - 1; i >= 0 && len(page) < limit; i-- {
		if id := f.ids[i]; id > low && (q.Get("max_id") == "" || id < q.Get("max_id")) {
			page = append(page, Notification{ID: id})
		}
	}
	_ = json.NewEncoder(w).Encode(page)
}

func client(t *testing.T, h http.Handler) *Client {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return New(s.URL, "very-secret", s.Client())
}

func ids(n []Notification) string {
	var all []string
	for _, one := range n {
		all = append(all, one.ID)
	}
	return strings.Join(all, " ")
}

func TestAfter(t *testing.T) {
	c := client(t, &fake{ids: []string{"a", "b", "c", "d", "e", "f", "g"}})
	for mark, want := range map[string]string{"": "a b c d e f g", "b": "c d e f g", "g": ""} {
		for page := 1; page < 9; page++ {
			got, err := c.After(t.Context(), mark, page)
			if err != nil || ids(got) != want {
				t.Errorf("after %q with pages of %d: %q, %v", mark, page, ids(got), err)
			}
		}
	}
	// a server that ignores max_id must not hold the program for ever.
	c = client(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[{"id":"a"}]`)) }))
	if _, err := c.After(t.Context(), "", 1); err == nil {
		t.Error("the same page again is no error")
	}
}

// TestAfterAPageWithNothing: the server leaves out hidden ones after it made the page.
func TestAfterAPageWithNothing(t *testing.T) {
	c := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("max_id") {
		case "":
			w.Header().Set("Link", `<https://a.test/api/v1/notifications?limit=2&max_id=c>; rel="next", <https://a.test/api/v1/notifications?min_id=d>; rel="prev"`)
			_, _ = w.Write([]byte("[]"))
		case "c":
			_, _ = w.Write([]byte(`[{"id":"b"},{"id":"a"}]`))
		default:
			_, _ = w.Write([]byte("[]"))
		}
	}))
	if got, err := c.After(t.Context(), "", 2); err != nil || ids(got) != "a b" {
		t.Error(ids(got), err)
	}
	if got, err := c.Newest(t.Context(), 2); err != nil || got != "b" {
		t.Error(got, err)
	}
}

func TestInbox(t *testing.T) {
	f := &fake{ids: []string{"a", "c"}}
	c, now := client(t, f), time.Now()
	box, fails := &Inbox{}, ""
	next := func() string {
		began := now
		got, err := box.New(t.Context(), c, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range got {
			if n.ID != fails {
				box.Finish(n.ID, now)
			}
		}
		box.Settle(got, began)
		// the program ends, and reads its place from the disk.
		b, err := json.Marshal(box)
		if err != nil {
			t.Fatal(err)
		}
		box = &Inbox{}
		if err = json.Unmarshal(b, box); err != nil {
			t.Fatal(err)
		}
		return ids(got)
	}
	want := func(list, mark string, done int) {
		t.Helper()
		if got := next(); got != list || box.Mark != mark || len(box.Done) != done {
			t.Errorf("%q and not %q, the place is %+v", got, list, box)
		}
	}
	want("a c", "", 2)
	// b appears late, and cannot be handled for some minutes. later ones can.
	f.ids, fails = []string{"a", "b", "c", "d"}, "b"
	want("b d", "", 3)
	now = now.Add(2 * overlap)
	f.ids = append(f.ids, "e")
	want("b e", "a", 3)
	now = now.Add(2 * overlap)
	want("b", "a", 3)
	fails = ""
	want("b", "e", 0)
	want("", "e", 0)
}

// TestInboxAfterALongRead: the computer sleeps during a read. What appeared below a done one
// in that time was not in the read, so the mark must not go over it.
func TestInboxAfterALongRead(t *testing.T) {
	began := time.Now()
	box := &Inbox{Mark: "a", Done: map[string]Seen{"c": {At: began.Add(-time.Second)}}}
	if box.Settle(nil, began) || box.Mark != "a" {
		t.Errorf("%+v", box)
	}
	if !box.Settle(nil, began.Add(time.Hour)) || box.Mark != "c" {
		t.Errorf("%+v", box)
	}
}

func TestNewer(t *testing.T) {
	order := []string{"", "7", "12", "099", "100", "1000", "9999999999999999999", "10000000000000000000"}
	letters := []string{"", "01H8ZZZZZZZZZZZZZZZZZZZZZZ", "01J0000000000000000000000A", "01J0000000000000000000000B"}
	for _, all := range [][]string{order, letters} {
		for i, a := range all {
			for j, b := range all {
				if Newer(a, b) != (i > j) {
					t.Errorf("%q after %q: %v", a, b, i <= j)
				}
			}
		}
	}
}

// TestNumbers: a server that has numbers for its ids, and does not know since_id.
func TestNumbers(t *testing.T) {
	c := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		top, page := 1002, []Notification{}
		if q := r.URL.Query().Get("max_id"); q != "" {
			_, _ = fmt.Sscan(q, &top)
			top--
		}
		for i := top; i > max(0, top-3); i-- {
			page = append(page, Notification{ID: fmt.Sprint(i)})
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	if got, err := c.After(t.Context(), "998", 3); err != nil || ids(got) != "999 1000 1001 1002" {
		t.Error(ids(got), err)
	}
}

// TestLargePosts: a page of long posts is too much for one answer, and is read in parts.
func TestLargePosts(t *testing.T) {
	f := &fake{ids: []string{"a", "b", "c", "d", "e"}}
	c := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if limit := r.URL.Query().Get("limit"); limit == "8" || limit == "4" {
			_, _ = w.Write([]byte(strings.Repeat(" ", maxBody+1)))
			return
		}
		f.ServeHTTP(w, r)
	}))
	if got, err := c.After(t.Context(), "a", 8); err != nil || ids(got) != "b c d e" {
		t.Error(ids(got), err)
	}
}

func TestLimit(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	in := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339) }
	for name, one := range map[string]struct {
		code              int
		left, reset, wait string
		want              time.Duration
	}{
		"enough left":       {200, "5", in(time.Minute), "", 0},
		"no header":         {200, "", "", "", 0},
		"the last one":      {200, "0", in(40 * time.Second), "", 40 * time.Second},
		"refused, a time":   {429, "0", in(2 * time.Minute), "", 2 * time.Minute},
		"refused, unix":     {429, "", fmt.Sprint(now.Add(90 * time.Second).Unix()), "", 90 * time.Second},
		"refused, seconds":  {429, "", in(time.Hour), "30", 30 * time.Second},
		"refused, no words": {429, "", "", "", blindWait},
		"refused, nonsense": {429, "", "soon", "-4", blindWait},
		"refused, too long": {429, "", in(24 * time.Hour), "", maxWait},
		"refused, the past": {429, "", in(-time.Hour), "", time.Second},
	} {
		h := http.Header{}
		h.Set("X-RateLimit-Remaining", one.left)
		h.Set("X-RateLimit-Reset", one.reset)
		h.Set("Retry-After", one.wait)
		var l limit
		l.note(one.code, h, now)
		if one.want == 0 && !l.until.IsZero() || one.want != 0 && !l.until.Equal(now.Add(one.want)) {
			t.Errorf("%s: until %v", name, l.until.Sub(now))
		}
	}
	c := client(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }))
	if _, err := c.Self(t.Context()); Code(err) != 429 || !c.Until().After(time.Now()) {
		t.Error(err, c.Until())
	}
}

// TestNoRedirect: the token and the text of a post stay with the server of the config.
func TestNoRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the other server was asked") }))
	defer other.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer s.Close()
	if _, err := New(s.URL, "very-secret", HTTP(nil, time.Second)).Post(t.Context(), Post{Text: "x"}); Code(err) != 307 {
		t.Error(err)
	}
}

func TestOrderAndCheck(t *testing.T) {
	order := func(kind, visibility, by, author string) bool {
		return Order(Notification{Type: kind, Account: Account{ID: by}, Status: &Status{Visibility: visibility, Account: Account{ID: author}}}, "1")
	}
	if !order("mention", Direct, "1", "1") {
		t.Error("the order of the owner is refused")
	}
	if order("mention", "public", "1", "1") || order("mention", "", "1", "1") || order("mention", Direct, "2", "2") ||
		order("mention", Direct, "", "") || order("favourite", Direct, "1", "1") || order("mention", Direct, "1", "2") || Order(Notification{Type: "mention", Account: Account{ID: "1"}}, "1") {
		t.Error("something else is an order")
	}
	to := func(visibility string, ids ...string) error {
		s := Status{Visibility: visibility}
		for _, id := range ids {
			s.Mentions = append(s.Mentions, Account{ID: id})
		}
		return Check(s, "9", "1")
	}
	if err := to(Direct, "1"); err != nil {
		t.Error(err)
	}
	if err := to(Direct, "9", "1"); err != nil {
		t.Error(err)
	}
	if to("unlisted", "1") == nil || to(Direct) == nil || to(Direct, "9") == nil || to(Direct, "1", "2") == nil || Check(Status{Visibility: Direct, Mentions: []Account{{}}}, "9", "") == nil {
		t.Error("the check takes a wrong post")
	}
}

func TestAddress(t *testing.T) {
	for _, one := range [][3]string{{"owner", "One.test", "owner@one.test"}, {"Owner@two.test", "one.test", "owner@two.test"}, {"", "one.test", ""}} {
		if got := Address(Account{Acct: one[0], Username: "x", DisplayName: "owner@one.test"}, one[1]); got != one[2] {
			t.Errorf("%q is %q", one[0], got)
		}
	}
}

func TestLookupTakesOnlyTheSameAddress(t *testing.T) {
	c := client(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"1","acct":"owner2@two.test"},{"id":"2","acct":"owner"},{"id":"3","acct":"Owner@two.test"}]`))
	}))
	if a, err := c.Lookup(t.Context(), "owner@two.test", "one.test"); err != nil || a.ID != "3" {
		t.Error(a, err)
	}
	if a, err := c.Lookup(t.Context(), "owner@three.test", "one.test"); err == nil {
		t.Error(a)
	}
}

func TestInstance(t *testing.T) {
	for answer, want := range map[string]string{
		`{"domain":"a.test","configuration":{"statuses":{"max_characters":500}}}`:                                "a.test",
		`{"domain":"host.a.test","account_domain":"a.test","configuration":{"statuses":{"max_characters":500}}}`: "a.test",
		`{"domain":"a.test"}`: "",
	} {
		c := client(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(answer)) }))
		i, err := c.Instance(t.Context())
		if (err == nil) != (want != "") || err == nil && i.Domain != want {
			t.Error(answer, i, err)
		}
	}
}

func TestErrorsHaveNoToken(t *testing.T) {
	c := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer very-secret" {
			t.Error("no token")
		}
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"error":"no ` + r.Header.Get("Authorization") + strings.Repeat("x", 9999) + `"}`))
	}))
	_, err := c.Self(t.Context())
	if Code(err) != 401 || len(err.Error()) > 300 || strings.Contains(fmt.Sprintf("%v %+v %#v", err, err, err.(*Error).Text), "secret") {
		t.Error(err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = c.Self(ended); Code(err) != 0 || err == nil || strings.Contains(err.Error(), "secret") {
		t.Error(err)
	}
}
