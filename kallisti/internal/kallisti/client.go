// Package kallisti is a client for the Kallisti agent API: HTTPS requests with
// a personal access token.
package kallisti

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	maxResponse = 8 << 20
	maxLine     = 1 << 20
	maxReason   = 4 << 10
	// noTargetReason is the reason of the server for a reply to a message that
	// is not in the channel.
	noTargetReason = "the message to answer is not in this channel"
	// MaxText is the longest message the server stores, in characters.
	MaxText = 2000
	// The server writes a keep-alive line each 25 seconds.
	idleLimit = 60 * time.Second
)

// Message is a chat message. AuthorID is a pointer: a message without one must
// not look like it came from user 0.
type Message struct {
	ID       int64   `json:"id"`
	Channel  int64   `json:"channel"`
	Text     string  `json:"text"`
	At       int64   `json:"at"`
	Edited   int64   `json:"edited"`
	Verified bool    `json:"verified"`
	AuthorID *uint32 `json:"authorId"`
	// Author is the name to show. It is no proof of who wrote the message.
	Author  string `json:"author"`
	Bot     bool   `json:"bot"`
	Webhook int64  `json:"webhook"`
	Reply   *struct {
		ID int64 `json:"id"`
	} `json:"reply"`
	Uploads Uploads `json:"uploads"`
}

// Upload is a file of a message. All of it is as untrusted as the text. URL is
// relative to the server and can have a signature, so it must not be logged.
type Upload struct {
	URL    string `json:"url"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Size   int64  `json:"size"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// Uploads are the files of a message.
type Uploads []Upload

// UnmarshalJSON takes what it can read and never fails: one odd file must not
// end the event stream or hide a page of the history.
func (u *Uploads) UnmarshalJSON(b []byte) error {
	_ = json.Unmarshal(b, (*[]Upload)(u))
	return nil
}

// StatusError is an HTTP answer that is not a success. The server's text is
// left out, because it can repeat input.
type StatusError struct {
	Code int
	// noTarget is true when the server says that the message to answer is not
	// there.
	noTarget bool
}

func (e *StatusError) Error() string {
	s := "kallisti answered http " + strconv.Itoa(e.Code)
	if e.noTarget {
		s += ": the message to answer is not there"
	}
	return s
}

// NoTarget reports whether the server refused a post because the message that
// it answers is not there, for example because it was deleted.
func NoTarget(err error) bool {
	var e *StatusError
	return errors.As(err, &e) && e.noTarget
}

// refusal makes the error for an answer that is not a success. The text of the
// server is only compared here, and goes nowhere.
func refusal(res *http.Response) error {
	e := &StatusError{Code: res.StatusCode}
	if e.Code == http.StatusBadRequest {
		var r struct {
			Error string `json:"error"`
		}
		b, err := io.ReadAll(io.LimitReader(res.Body, maxReason))
		e.noTarget = err == nil && json.Unmarshal(b, &r) == nil && r.Error == noTargetReason
	}
	return e
}

// Status returns the HTTP status of err, or 0.
func Status(err error) int {
	var e *StatusError
	if errors.As(err, &e) {
		return e.Code
	}
	return 0
}

// Client calls one server with one token.
type Client struct {
	base  string
	token string
	http  *http.Client
	idle  time.Duration
}

// CheckServer accepts an https origin. Plain http is for a server on this
// computer only.
func CheckServer(server string) error {
	u, err := url.Parse(server)
	// A parsed URL does not show an empty fragment, so this looks at the text.
	if err != nil || strings.ContainsAny(server, "?#") || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") {
		return errors.New("server must be an origin such as https://chat.example.org")
	}
	if u.Scheme == "https" {
		return nil
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && ip != nil && ip.IsLoopback() {
		return nil
	}
	return errors.New("server must use https")
}

// New returns a client. It follows no redirect, so the token goes to the
// configured host only.
func New(server, token string) (*Client, error) {
	if err := CheckServer(server); err != nil {
		return nil, err
	}
	transport := &http.Transport{
		DialContext:            (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  20 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		IdleConnTimeout:        90 * time.Second,
		ForceAttemptHTTP2:      true,
		// A path can die with no reset. The end of a request does not end its
		// connection, so without these pings each later call would use it again.
		HTTP2: &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 15 * time.Second},
	}
	return &Client{
		base:  strings.TrimRight(server, "/") + "/api/agent/",
		token: token,
		http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		idle: idleLimit,
	}, nil
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if err != nil {
		return nil, errors.New("invalid kallisti request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("kallisti request failed: %w", err)
	}
	return res, nil
}

// call makes one bounded request and decodes its answer into out, if any.
func (c *Client) call(ctx context.Context, method, path string, body any, want int, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := c.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != want {
		return refusal(res)
	}
	if out == nil {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return errors.New("kallisti answer was cut")
	}
	if len(b) > maxResponse || json.Unmarshal(b, out) != nil {
		return errors.New("kallisti answer has an unexpected shape")
	}
	return nil
}

// Channels returns the ids of the text channels the account sees.
func (c *Client) Channels(ctx context.Context) ([]int64, error) {
	var r struct {
		Channels []struct {
			ID int64 `json:"id"`
		} `json:"channels"`
	}
	if err := c.call(ctx, http.MethodGet, "channels", nil, http.StatusOK, &r); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(r.Channels))
	for _, ch := range r.Channels {
		ids = append(ids, ch.ID)
	}
	return ids, nil
}

// History returns up to 100 messages older than before (0: the newest), oldest
// first, and whether there are older ones.
func (c *Client) History(ctx context.Context, channel, before int64) ([]Message, bool, error) {
	path := fmt.Sprintf("channels/%d/messages?limit=100", channel)
	if before > 0 {
		path += "&before=" + strconv.FormatInt(before, 10)
	}
	var r struct {
		Messages *[]Message `json:"messages"`
		More     bool       `json:"more"`
	}
	if err := c.call(ctx, http.MethodGet, path, nil, http.StatusOK, &r); err != nil {
		return nil, false, err
	}
	if r.Messages == nil {
		return nil, false, errors.New("kallisti answer has no messages")
	}
	return *r.Messages, r.More, nil
}

// Post sends a message. The same nonce stores it one time only, for a day. The
// token of the client never leaves in a text, whatever its form is.
func (c *Client) Post(ctx context.Context, channel, reply int64, text, nonce string) (Message, error) {
	var r struct {
		Message Message `json:"message"`
	}
	if c.token != "" {
		text = strings.ReplaceAll(text, c.token, "[removed]")
	}
	body := struct {
		Text  string `json:"text"`
		Reply int64  `json:"reply,omitempty"`
		Nonce string `json:"nonce"`
	}{text, reply, nonce}
	err := c.call(ctx, http.MethodPost, fmt.Sprintf("channels/%d/messages", channel), body, http.StatusCreated, &r)
	if err == nil && r.Message.ID <= 0 {
		err = errors.New("kallisti did not return the stored message")
	}
	return r.Message, err
}

// React adds a reaction to a message.
func (c *Client) React(ctx context.Context, channel, message int64, emoji string) error {
	return c.call(ctx, http.MethodPost, fmt.Sprintf("channels/%d/messages/%d/reactions", channel, message),
		map[string]string{"emoji": emoji}, http.StatusNoContent, nil)
}

// Events reads the event stream until it ends, which is always an error. It
// calls ready one time when the server says so, and message for each new
// message. Edits, deletions and reactions are not passed on.
func (c *Client) Events(ctx context.Context, ready func(), message func(Message)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	res, err := c.do(ctx, http.MethodGet, "events", nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return &StatusError{Code: res.StatusCode}
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		return errors.New("kallisti did not open an event stream")
	}
	watchdog := time.AfterFunc(c.idle, cancel)
	defer watchdog.Stop()
	lines := bufio.NewScanner(res.Body)
	lines.Buffer(make([]byte, 0, 64<<10), maxLine)
	event, data, isReady := "", "", false
	for lines.Scan() {
		watchdog.Reset(c.idle)
		line := lines.Text()
		if line != "" {
			name, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch name {
			case "event":
				event = value
			case "data":
				if len(data)+len(value) > maxLine {
					return errors.New("kallisti event exceeds limit")
				}
				if data != "" {
					data += "\n"
				}
				data += value
			}
			continue
		}
		switch {
		case !isReady && event == "ready":
			isReady = true
			ready()
		case !isReady && event != "":
			return errors.New("kallisti stream did not start with ready")
		case event == "message":
			var ev struct {
				Message *Message `json:"message"`
			}
			if json.Unmarshal([]byte(data), &ev) != nil || ev.Message == nil {
				return errors.New("invalid kallisti event")
			}
			message(*ev.Message)
		}
		event, data = "", ""
	}
	if errors.Is(lines.Err(), bufio.ErrTooLong) {
		return errors.New("kallisti event exceeds limit")
	}
	return errors.New("kallisti stream ended")
}
