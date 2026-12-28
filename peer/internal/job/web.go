package job

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/cortexobscura/orca-bridges/peer/internal/message"
)

const (
	webDeadline  = 30 * time.Second
	maxRedirects = 3
)

// webHosts are the only hosts that a job may ask, also after a redirect.
var webHosts = []string{"api.github.com", "github.com", "patch-diff.githubusercontent.com"}

func allowed(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && slices.Contains(webHosts, u.Host)
}

// DirectWeb has no login, no proxy and no cookies.
func DirectWeb() http.RoundTripper {
	return &http.Transport{ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second, DisableKeepAlives: true}
}

var errRedirect = errors.New("a redirect to another host, or too many")

// get reads one public page of the given type and with at most limit bytes.
func (j Jobs) get(ctx context.Context, link, kind string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, webDeadline)
	defer cancel()
	client := http.Client{Transport: j.Web, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if !allowed(r.URL) || len(via) > maxRedirects {
			return errRedirect
		}
		return nil
	}}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil || !allowed(r.URL) {
		return nil, message.Refusal{Status: message.BadInput, Text: "the link is not one of github"}
	}
	r.Header.Set("User-Agent", "orca-peer")
	resp, err := client.Do(r) // #nosec G704 -- allowed checked the host, and each redirect
	if errors.Is(err, errRedirect) {
		return nil, failed("github sent a redirect to another host, or too many")
	}
	if err != nil {
		return nil, failed("github did not answer")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, failed(fmt.Sprintf("github answered %d. it is not public, or not there", resp.StatusCode))
	}
	if got, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); got != kind {
		return nil, failed("github sent another type of content")
	}
	// The limit counts after the decompression.
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, failed("the download stopped")
	}
	if int64(len(b)) > limit {
		return nil, message.Refusal{Status: message.TooLarge, Text: fmt.Sprintf("over %d KB", limit>>10)}
	}
	return b, nil
}
