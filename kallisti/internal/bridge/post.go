package bridge

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
)

// Limits of kali post, for all callers together.
const (
	postsPerMinute = 4
	postsPerHour   = 30
	maxPostBytes   = 128 << 10
	// How long the bridge tries to post a text.
	postTime = 45 * time.Second
)

// postDesk takes texts from kali post. The rate is in memory only.
type postDesk struct {
	requests chan postRequest
	taken    []time.Time
}

type postRequest struct {
	text   string
	result chan PostResult
}

// PostResult is the answer to kali post. Error is "" when all is posted.
type PostResult struct {
	Messages []int64 `json:"messages"`
	Error    string  `json:"error,omitempty"`
}

// The socket is in a folder of its own, which keeps other users out.
func socketPath(c Config) string { return filepath.Join(c.StateFile+".post", "socket") }

// servePosts listens for kali post on a socket that only this user can use. The
// bridge also works without it.
func (b *Bridge) servePosts(ctx context.Context) {
	if b.dry {
		return
	}
	path := socketPath(b.cfg)
	// This bridge has the lock of the state file, so a socket that is there is
	// from one that ended.
	if info, err := os.Lstat(path); err == nil && info.Mode().Type() == fs.ModeSocket {
		_ = os.Remove(path)
	}
	dir := filepath.Dir(path)
	err := os.MkdirAll(dir, 0o700)
	if err == nil {
		// #nosec G302 -- a folder needs the x bit.
		err = os.Chmod(dir, 0o700) // It can be from someone else.
	}
	var l net.Listener
	if err == nil {
		l, err = net.Listen("unix", path)
	}
	if err != nil {
		b.log.Warn("kali post does not work", "error", err)
		return
	}
	context.AfterFunc(ctx, func() { _ = l.Close() })
	b.calls.Add(1)
	go func() {
		defer b.calls.Done()
		for {
			c, err := l.Accept()
			if err != nil {
				if ctx.Err() == nil {
					b.log.Warn("kali post does not work any more", "error", err)
				}
				return
			}
			// One at a time, so the parts of two texts do not mix.
			b.servePost(ctx, c)
		}
	}()
}

func (b *Bridge) servePost(ctx context.Context, c net.Conn) {
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var in struct {
		Text string `json:"text"`
	}
	if json.NewDecoder(io.LimitReader(c, maxPostBytes)).Decode(&in) != nil {
		return
	}
	r := postRequest{text: in.Text, result: make(chan PostResult, 1)}
	out := PostResult{Error: "not posted: the bridge stops"}
	select {
	case b.desk.requests <- r:
		select {
		case out = <-r.result:
		case <-b.dead:
			out.Error = "the bridge stopped; the text may be in the channel"
		}
	case <-ctx.Done():
	}
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_ = json.NewEncoder(c).Encode(out)
}

// acceptPost starts the post of a text that no question asked for.
func (b *Bridge) acceptPost(ctx context.Context, r postRequest) {
	d, now := &b.desk, time.Now()
	chars := utf8.RuneCountInString(strings.TrimSpace(r.text))
	parts := split(r.text, b.cfg.Limits.AnswerChars)
	refusal := ""
	switch {
	case len(parts) == 0:
		refusal = "there is no text"
	case chars > b.cfg.Limits.AnswerChars:
		refusal = fmt.Sprintf("the text has %d characters and can have %d", chars, b.cfg.Limits.AnswerChars)
	case countSince(d.taken, now.Add(-time.Minute)) >= postsPerMinute, countSince(d.taken, now.Add(-time.Hour)) >= postsPerHour:
		refusal = fmt.Sprintf("too many posts; the limit is %d each minute and %d each hour", postsPerMinute, postsPerHour)
	}
	if refusal != "" {
		b.log.Info("local post refused", "chars", chars, "reason", refusal)
		r.result <- PostResult{Error: "not posted: " + refusal}
		return
	}
	if secrets.In(r.text) {
		b.log.Warn("a secret was removed from a local post")
	}
	d.taken = append(d.taken[max(0, len(d.taken)-postsPerHour):], now)
	b.start(func() func() error {
		var stored []kallisti.Message
		var err error
		limited := false
		end := time.Now().Add(postTime)
		for _, part := range parts {
			var m kallisti.Message
			var slow bool
			m, slow, err = b.postLocal(ctx, part, end)
			limited = limited || slow
			if err != nil {
				break
			}
			stored = append(stored, m)
		}
		return func() error {
			if limited {
				b.pauseMembers()
			}
			var out PostResult
			for i, m := range stored {
				out.Messages = append(out.Messages, m.ID)
				b.store.posted(m.ID)
				b.noteOwn(m.ID, parts[i])
			}
			if err != nil {
				out.Error = fmt.Sprintf("%d of %d messages posted: %v", len(stored), len(parts), err)
			}
			b.log.Info("local post", "chars", chars, "parts", len(parts), "posted", len(stored), "error", err)
			saved := b.store.save()
			r.result <- out
			if saved != nil {
				return saved
			}
			for _, m := range stored {
				if err := b.checkOwnID(m); err != nil {
					return err
				}
			}
			return nil
		}
	})
}

// postLocal posts one message and tries again until end. slow is true when the
// server said that there are too many posts.
func (b *Bridge) postLocal(ctx context.Context, text string, end time.Time) (m kallisti.Message, slow bool, err error) {
	nonce, uncertain := rand.Text(), false
	for fails := 0; ; fails++ {
		m, err = b.server.Post(context.Background(), b.cfg.Channel, 0, text, nonce)
		code := kallisti.Status(err)
		slow = slow || code == http.StatusTooManyRequests
		if err == nil {
			return m, slow, nil
		}
		// No status, or a fault of the server, says nothing about the result.
		uncertain = uncertain || code == 0 || code >= 500
		// A 400 can be a rule about time; see posted.
		again := code == 0 || code >= 500 || code == http.StatusTooManyRequests || code == http.StatusRequestTimeout ||
			code == http.StatusBadRequest && fails < maxRefusals
		wait := b.backoff(fails)
		if again && time.Now().Add(wait).Before(end) {
			select {
			case <-time.After(wait):
				continue
			case <-ctx.Done():
			}
		}
		if uncertain {
			err = fmt.Errorf("%w; the next message may be in the channel", err)
		}
		return m, slow, err
	}
}

// Post gives a text to the running bridge, which posts it in the channel. No
// error means that all of it is posted.
func Post(c Config, text string) (PostResult, error) {
	if !utf8.ValidString(text) {
		return PostResult{}, errors.New("not posted: the text is not utf-8")
	}
	in, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return PostResult{}, err
	}
	if len(in) > maxPostBytes {
		return PostResult{}, errors.New("not posted: the text is too long")
	}
	conn, err := net.DialTimeout("unix", socketPath(c), 5*time.Second)
	if err != nil {
		return PostResult{}, fmt.Errorf("not posted: no bridge takes posts; kali status says if one runs: %w", err)
	}
	defer conn.Close()
	// Other callers can be first.
	_ = conn.SetDeadline(time.Now().Add(3 * time.Minute))
	var out PostResult
	if _, err = conn.Write(in); err == nil {
		err = json.NewDecoder(conn).Decode(&out)
	}
	if err != nil {
		return out, errors.New("the bridge did not say if the text was posted; look in the channel before you try again")
	}
	if out.Error != "" {
		return out, errors.New(out.Error)
	}
	return out, nil
}
