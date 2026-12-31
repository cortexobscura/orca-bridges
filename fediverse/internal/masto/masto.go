// Package masto is a small client of the Mastodon API: the calls that a bot needs which
// answers direct posts, and nothing more.
package masto

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Direct is the only visibility that a bot may read or write.
const Direct = "direct"

// maxBody is more than any answer of a server that the client reads.
const maxBody = 8 << 20

// maxError is how much of the words of a server goes into an error.
const maxError = 200

type Account struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	Acct        string `json:"acct"`
	DisplayName string `json:"display_name"`
	URL         string `json:"url"`
	URI         string `json:"uri"`
	// Moved is the account that this one says it moved to.
	Moved *Account `json:"moved"`
}

type Status struct {
	ID          string    `json:"id"`
	URI         string    `json:"uri"`
	CreatedAt   time.Time `json:"created_at"`
	ReplyTo     string    `json:"in_reply_to_id"`
	Visibility  string    `json:"visibility"`
	Content     string    `json:"content"`
	Warning     string    `json:"spoiler_text"`
	ContentType string    `json:"content_type"`
	Account     Account   `json:"account"`
	Mentions    []Account `json:"mentions"`
	// Files are the pictures and other files. Only their number counts.
	Files []struct{} `json:"media_attachments"`
}

type Notification struct {
	ID      string  `json:"id"`
	Type    string  `json:"type"`
	Account Account `json:"account"`
	Status  *Status `json:"status"`
}

type Instance struct {
	Domain        string `json:"domain"`
	AccountDomain string `json:"account_domain"`
	Version       string `json:"version"`
	Configuration struct {
		Statuses struct {
			MaxCharacters int      `json:"max_characters"`
			Types         []string `json:"supported_mime_types"`
		} `json:"statuses"`
	} `json:"configuration"`
}

// A Post is what the bot writes. The server must never choose the visibility, so an
// empty one is sent as it is, and only the probe does that.
type Post struct {
	Text        string `json:"status"`
	ReplyTo     string `json:"in_reply_to_id,omitempty"`
	Visibility  string `json:"visibility,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	// Key goes into a header. A server that knows it takes the same post only one time.
	Key string `json:"-"`
}

// An Error is an answer of the server that is no success. It has no part of the request.
type Error struct {
	Code   int
	Text   string
	Header http.Header
}

func (e *Error) Error() string { return fmt.Sprintf("the server says %d: %s", e.Code, e.Text) }

// Code gives the status of an answer that is an error, 200 for no error, and 0 when
// there was no answer.
func Code(err error) int {
	if err == nil {
		return http.StatusOK
	}
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Code
	}
	return 0
}

var errLarge = errors.New("the answer of the server is too large")

type Client struct {
	base, token string
	http        *http.Client
	limit       limit
}

// New makes a client. base is the address of the server, such as https://example.org.
func New(base, token string, h *http.Client) *Client {
	return &Client{base: strings.TrimSuffix(base, "/"), token: token, http: h}
}

// HTTP is a client for one server. It follows no redirect, because a post or the token
// must not go anywhere else. roots can be nil, for the certificates of the system.
func HTTP(roots *x509.CertPool, timeout time.Duration) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	return &http.Client{Timeout: timeout, Transport: t,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Request makes a request with the token. body can be nil.
func (c *Client) Request(ctx context.Context, method, path string, query url.Values, body any) (*http.Request, error) {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	r, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", "orca-bridges")
	if c.token != "" {
		r.Header.Set("Authorization", "Bearer "+c.token)
	}
	return r, nil
}

// Send sends a request and reads the answer into out, which can be nil.
func (c *Client) Send(r *http.Request, out any) (http.Header, error) {
	answer, err := c.http.Do(r)
	if err != nil {
		return nil, err
	}
	defer func() { _ = answer.Body.Close() }()
	c.limit.note(answer.StatusCode, answer.Header, time.Now())
	b, err := io.ReadAll(io.LimitReader(answer.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxBody {
		return answer.Header, errLarge
	}
	if answer.StatusCode < 200 || answer.StatusCode > 299 {
		var told struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &told) != nil {
			told.Error = "(no json)"
		}
		if c.token != "" { // a server can repeat what it got
			told.Error = strings.ReplaceAll(told.Error, c.token, "(the token)")
		}
		if len(told.Error) > maxError {
			told.Error = strings.ToValidUTF8(told.Error[:maxError], "") + "..."
		}
		return answer.Header, &Error{Code: answer.StatusCode, Text: told.Error, Header: answer.Header}
	}
	if out != nil {
		if err = json.Unmarshal(b, out); err != nil {
			return answer.Header, fmt.Errorf("the answer cannot be read: %w", err)
		}
	}
	return answer.Header, nil
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	r, err := c.Request(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	_, err = c.Send(r, out)
	return err
}

func (c *Client) Self(ctx context.Context) (a Account, err error) {
	return a, c.do(ctx, "GET", "/api/v1/accounts/verify_credentials", nil, nil, &a)
}

// Instance asks the server about itself. Domain is then the one of the addresses: a server
// can have another host name, and one of its fields for the domain has that one.
func (c *Client) Instance(ctx context.Context) (i Instance, err error) {
	err = c.do(ctx, "GET", "/api/v2/instance", nil, nil, &i)
	if err == nil && (i.Domain == "" || i.Configuration.Statuses.MaxCharacters <= 0) {
		err = errors.New("the server does not tell its domain or its limit")
	}
	if i.AccountDomain != "" {
		i.Domain = i.AccountDomain
	}
	return i, err
}

func (c *Client) Post(ctx context.Context, p Post) (s Status, err error) {
	r, err := c.Request(ctx, "POST", "/api/v1/statuses", nil, p)
	if err != nil {
		return s, err
	}
	if p.Key != "" {
		r.Header.Set("Idempotency-Key", p.Key)
		// With this header, go sends a request again by itself when the connection ends. Not
		// all servers know it, so that would be a second post. With no GetBody go cannot.
		r.GetBody = nil
	}
	_, err = c.Send(r, &s)
	return s, err
}

func (c *Client) Delete(ctx context.Context, id string) error {
	return c.do(ctx, "DELETE", "/api/v1/statuses/"+url.PathEscape(id), nil, nil, nil)
}

// Replies gives the posts under a post, as this account sees them.
func (c *Client) Replies(ctx context.Context, id string) ([]Status, error) {
	var around struct {
		Descendants []Status `json:"descendants"`
	}
	err := c.do(ctx, "GET", "/api/v1/statuses/"+url.PathEscape(id)+"/context", nil, nil, &around)
	return around.Descendants, err
}

// Page asks for one page of notifications, in the order of the server. next is the
// max_id for the page below it, and empty when there is none.
func (c *Client) Page(ctx context.Context, query url.Values) (n []Notification, next string, err error) {
	r, err := c.Request(ctx, "GET", "/api/v1/notifications", query, nil)
	if err != nil {
		return nil, "", err
	}
	header, err := c.Send(r, &n)
	if err != nil {
		return nil, "", err
	}
	for part := range strings.SplitSeq(header.Get("Link"), ",") {
		if link, kind, ok := strings.Cut(part, ";"); ok && strings.Contains(kind, `"next"`) {
			if u, err := url.Parse(strings.Trim(strings.TrimSpace(link), "<>")); err == nil {
				next = u.Query().Get("max_id")
			}
		}
	}
	if next == "" && len(n) > 0 {
		next = n[len(n)-1].ID
	}
	return n, next, nil
}

// After gives all notifications that are newer than the one with this id, the oldest
// one first.
//
// It reads from the newest one down, with max_id. min_id is made for this too, but not
// all servers give the oldest page for it, and a program that trusts it there loses all
// between that page and its place. A server can also leave out some of a page, such as
// the ones of deleted posts. So a short page is not the last one, and an empty one is the
// last one only when the server names no page below it.
func (c *Client) After(ctx context.Context, id string, page int) ([]Notification, error) {
	var all []Notification
	err := c.down(ctx, id, page, func(n []Notification) bool { all = append(all, n...); return true })
	slices.Reverse(all)
	return all, err
}

// Newest gives the id of the newest notification, or nothing when there is none. It is
// the first place of a new bot.
func (c *Client) Newest(ctx context.Context, page int) (id string, err error) {
	err = c.down(ctx, "", page, func(n []Notification) bool {
		if len(n) > 0 {
			id = n[0].ID
		}
		return id == ""
	})
	return id, err
}

// down gives the pages to take, from the newest one down to id, until take says no.
func (c *Client) down(ctx context.Context, id string, page int, take func([]Notification) bool) error {
	query := url.Values{"limit": {strconv.Itoa(page)}}
	if id != "" {
		query.Set("since_id", id)
	}
	asked := map[string]bool{}
	for {
		found, next, err := c.Page(ctx, query)
		if errors.Is(err, errLarge) && page > 1 {
			// a stranger with very long posts must not hide the ones after them.
			page /= 2
			query.Set("limit", strconv.Itoa(page))
			continue
		}
		if err != nil {
			return err
		}
		// a server that does not know since_id gives all from the first day on.
		end := id != "" && next != "" && !Newer(next, id)
		if id != "" {
			found = slices.DeleteFunc(found, func(n Notification) bool { return !Newer(n.ID, id) })
		}
		if !take(found) || next == "" || end {
			return nil
		}
		if asked[next] {
			return errors.New("the server gives the same page again")
		}
		asked[next] = true
		query.Set("max_id", next)
	}
}

// Address gives the full address of an account, in lower case. The server leaves the
// domain out for its own accounts, so domain is the one of the server that was asked.
// The display name is never a part of it.
func Address(a Account, domain string) string {
	name := a.Acct
	if name == "" {
		return ""
	}
	if !strings.Contains(name, "@") {
		name += "@" + domain
	}
	return strings.ToLower(name)
}

// Lookup asks the server for the account with this full address, and the server asks the
// one of the account when it does not know it. The id is what a bot compares later.
//
// The address in a notification is not enough: a server that has only seen a post of an
// account can give the host name of its server in place of the domain of its address,
// until something asks for the address.
func (c *Client) Lookup(ctx context.Context, address, domain string) (Account, error) {
	var found []Account
	query := url.Values{"q": {"@" + address}, "resolve": {"true"}, "limit": {"10"}}
	if err := c.do(ctx, "GET", "/api/v1/accounts/search", query, nil, &found); err != nil {
		return Account{}, err
	}
	for _, a := range found {
		if a.ID != "" && Address(a, domain) == strings.ToLower(address) {
			return a, nil
		}
	}
	return Account{}, fmt.Errorf("%w %s", ErrNoAccount, address)
}

// ErrNoAccount is for an address that the server searched for and did not find.
var ErrNoAccount = errors.New("the server finds no account")

// Order says if a notification is an order: a direct post that names the bot, from an
// account of the list. The list has the ids of Lookup.
func Order(n Notification, owners ...string) bool {
	return n.Type == "mention" && n.Status != nil && n.Status.Visibility == Direct &&
		n.Account.ID != "" && n.Account.ID == n.Status.Account.ID &&
		slices.Contains(owners, n.Account.ID)
}

// Check says what is wrong with a post that the server took: it must be direct, and must
// reach the owner with this id and nobody else. A server can name the bot as a reader too.
func Check(s Status, bot, owner string) error {
	if s.Visibility != Direct {
		return fmt.Errorf("the visibility is %q", s.Visibility)
	}
	reached := false
	for _, m := range s.Mentions {
		switch m.ID {
		case owner:
			reached = true
		case bot:
		default:
			return errors.New("it reaches somebody else than the owner")
		}
	}
	if !reached || owner == "" {
		return errors.New("it does not reach the owner")
	}
	return nil
}
