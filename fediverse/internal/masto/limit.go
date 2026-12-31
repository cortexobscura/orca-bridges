package masto

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	// blindWait is for a server that refuses for now and does not say how long.
	blindWait = time.Minute
	// maxWait keeps a wrong header from stopping the bot for ever.
	maxWait = 15 * time.Minute
)

// limit is what the server last said about the number of requests.
type limit struct {
	lock  sync.Mutex
	until time.Time
}

// note reads the headers of an answer. After error 429, and after the last request that is
// allowed, the time is set until which the server takes no more.
func (l *limit) note(code int, h http.Header, now time.Time) {
	left, err := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	if code != http.StatusTooManyRequests && (err != nil || left > 0) {
		return
	}
	wait := blindWait
	for _, name := range []string{"X-RateLimit-Reset", "Retry-After"} {
		if d, ok := delay(h.Get(name), now); ok {
			wait = d
		}
	}
	wait = min(max(wait, time.Second), maxWait)
	l.lock.Lock()
	defer l.lock.Unlock()
	l.until = now.Add(wait)
}

// delay reads the forms that servers use: a time, seconds from now, or seconds of unix.
func delay(text string, now time.Time) (time.Duration, bool) {
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		if n > 1e9 {
			return time.Unix(n, 0).Sub(now), true
		}
		return time.Duration(n) * time.Second, n >= 0
	}
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		at, err = http.ParseTime(text)
	}
	return at.Sub(now), err == nil
}

// Until is the time until which the server takes no more requests. It is in the past, or
// zero, when it does.
func (c *Client) Until() time.Time {
	c.limit.lock.Lock()
	defer c.limit.lock.Unlock()
	return c.limit.until
}
