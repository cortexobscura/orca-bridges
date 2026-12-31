package lab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
)

// back is where a server sends the browser with the code. Nothing listens there.
const back = "https://probe.test/back"

// A Grant is a token and what is needed to end it.
type Grant struct {
	token, id, secret, base string
	http                    *http.Client
	Scope                   string // what the server says that the token may do
	File                    string // where the token is, for a program that reads it itself
}

// Revoke ends the token at the server.
func (g *Grant) Revoke(ctx context.Context) error {
	body := url.Values{"client_id": {g.id}, "client_secret": {g.secret}, "token": {g.token}}
	r, err := http.NewRequestWithContext(ctx, "POST", g.base+"/oauth/revoke", strings.NewReader(body.Encode()))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, err = masto.New(g.base, "", g.http).Send(r, nil)
	return err
}

func post(ctx context.Context, h *http.Client, to string, body, out any) error {
	u, err := url.Parse(to)
	if err != nil {
		return err
	}
	c := masto.New(u.Scheme+"://"+u.Host, "", h)
	r, err := c.Request(ctx, "POST", u.Path, nil, body)
	if err != nil {
		return err
	}
	_, err = c.Send(r, out)
	return err
}

// signIn makes an app and walks through the pages of the server like a browser: it fills
// in each form that comes, until the server sends it back with a code.
func signIn(ctx context.Context, h *http.Client, s Server, login, password, scopes string) (*Grant, error) {
	var app struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
	if err := post(ctx, h, s.URL+"/api/v1/apps", map[string]string{"client_name": "fedi-probe", "redirect_uris": back, "scopes": scopes}, &app); err != nil {
		return nil, fmt.Errorf("the app: %w", err)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	browser := *h
	browser.Jar = jar
	browser.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if strings.HasPrefix(r.URL.String(), back) || len(via) > 8 || "https://"+r.URL.Host != s.URL {
			return http.ErrUseLastResponse
		}
		return nil
	}
	query := url.Values{"client_id": {app.ID}, "redirect_uri": {back}, "response_type": {"code"}, "scope": {scopes}}
	r, err := http.NewRequestWithContext(ctx, "GET", s.URL+"/oauth/authorize?"+query.Encode(), nil)
	for range 6 {
		if err != nil {
			return nil, err
		}
		var answer *http.Response
		if answer, err = browser.Do(r); err != nil { // #nosec G704 -- only servers of the lab, see CheckRedirect
			return nil, err
		}
		page, err := io.ReadAll(io.LimitReader(answer.Body, 1<<20))
		_ = answer.Body.Close()
		if err != nil {
			return nil, err
		}
		if to, err := answer.Location(); err == nil && strings.HasPrefix(to.String(), back) {
			var token struct {
				Token string `json:"access_token"`
				Scope string `json:"scope"`
			}
			err = post(ctx, h, s.URL+"/oauth/token", map[string]string{
				"client_id": app.ID, "client_secret": app.Secret, "redirect_uri": back,
				"grant_type": "authorization_code", "code": to.Query().Get("code"), "scope": scopes,
			}, &token)
			if err == nil && token.Token == "" {
				err = errors.New("the server gives no token")
			}
			return &Grant{token: token.Token, id: app.ID, secret: app.Secret, base: s.URL, http: h, Scope: token.Scope}, err
		}
		if answer.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("the login page says %d", answer.StatusCode)
		}
		action, fields, err := form(string(page), login, password)
		if err != nil {
			return nil, err
		}
		to, err := answer.Request.URL.Parse(action)
		if err != nil {
			return nil, err
		}
		if "https://"+to.Host != s.URL {
			return nil, errors.New("the login page sends the password to another server")
		}
		if r, err = http.NewRequestWithContext(ctx, "POST", to.String(), strings.NewReader(fields.Encode())); err != nil {
			return nil, err
		}
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", s.URL)
	}
	return nil, errors.New("the login does not end")
}

// form fills in the form of a page. A page can have others, such as a search: the one
// with a password goes first, then the last one that is sent with post.
func form(page, login, password string) (string, url.Values, error) {
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		return "", nil, err
	}
	var action string
	var best url.Values
	for n := range doc.Descendants() {
		if n.DataAtom != atom.Form || !strings.EqualFold(value(n, "method"), "post") {
			continue
		}
		fields, secret := url.Values{}, false
		for in := range n.Descendants() {
			name := value(in, "name")
			if name == "" || in.DataAtom != atom.Input && in.DataAtom != atom.Button {
				continue
			}
			switch value(in, "type") {
			case "password":
				fields.Set(name, password)
				secret = true
			case "email", "text", "":
				if name == "username" || name == "email" {
					fields.Set(name, login)
				}
			default:
				fields.Set(name, value(in, "value"))
			}
		}
		action, best = value(n, "action"), fields
		if secret {
			break
		}
	}
	if best == nil {
		return "", nil, errors.New("the login page has no form")
	}
	return action, best, nil
}

func value(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}
