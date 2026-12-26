// Package github reads the open pull requests of public repositories. It sends
// no credentials, so it can only see what everyone can see.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	base        = "https://api.github.com/repos/"
	maxResponse = 4 << 20
	callTime    = 10 * time.Second
	// MaxPulls is how many pull requests are read for one repository.
	MaxPulls = 5
	// A repository needs one call, and two more for each pull request.
	callsEach = 1 + 2*MaxPulls
)

// Checks is the state of all checks of a pull request's newest commit.
type Checks string

// The states, from the one that decides first to the one that decides last.
const (
	Failed  Checks = "failed"
	Running Checks = "running"
	Unknown Checks = "unknown"
	Passed  Checks = "passed"
	None    Checks = "no checks"
)

// Pull is an open pull request. Anyone can write the title.
type Pull struct {
	Number int
	Title  string
	Checks Checks
}

// ErrNotPublic means that GitHub does not show the repository to everyone, at
// least not by this name.
var ErrNotPublic = errors.New("github does not show this repository")

// ErrLimited means that the rate limit leaves no room for this now.
var ErrLimited = errors.New("the github rate limit is used up")

// Client calls the public API. It is for one goroutine at a time.
type Client struct {
	http *http.Client
	// What GitHub said last about the rate limit. It is for each address, so
	// other programs on this network use it up too.
	remaining int
	reset     time.Time
}

// New returns a client. Tests give a transport; nil is the network.
func New(transport http.RoundTripper) *Client {
	if transport == nil {
		transport = &http.Transport{
			DialContext:            (&net.Dialer{Timeout: callTime}).DialContext,
			TLSHandshakeTimeout:    callTime,
			MaxResponseHeaderBytes: 64 << 10,
			IdleConnTimeout:        30 * time.Second,
			ForceAttemptHTTP2:      true,
		}
	}
	return &Client{http: &http.Client{
		Transport: transport,
		Timeout:   callTime,
		// A repository that moved is an error, and no other host gets a request.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

var repository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)

// ValidRepository accepts owner/name.
func ValidRepository(name string) bool {
	_, repo, _ := strings.Cut(name, "/")
	return repository.MatchString(name) && repo != "." && repo != ".."
}

var commit = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

func (c *Client) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return errors.New("invalid github request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "kali-bridge")
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("github request failed: %w", err)
	}
	defer res.Body.Close()
	left, err1 := strconv.Atoi(res.Header.Get("X-RateLimit-Remaining"))
	reset, err2 := strconv.ParseInt(res.Header.Get("X-RateLimit-Reset"), 10, 64)
	if err1 == nil && err2 == nil {
		c.remaining, c.reset = left, time.Unix(reset, 0)
	}
	switch code := res.StatusCode; {
	case code == http.StatusOK:
	case code == http.StatusTooManyRequests, code == http.StatusForbidden && (res.Header.Get("X-RateLimit-Remaining") == "0" || res.Header.Get("Retry-After") != ""):
		return ErrLimited
	case code >= 500:
		return fmt.Errorf("github answered http %d", code)
	default:
		return fmt.Errorf("%w (http %d)", ErrNotPublic, code)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return errors.New("github answer was cut")
	}
	if len(b) > maxResponse || json.Unmarshal(b, out) != nil {
		return errors.New("github answer has an unexpected shape")
	}
	return nil
}

// Pulls returns the newest open pull requests of a repository, at most
// MaxPulls, and whether there are more.
func (c *Client) Pulls(ctx context.Context, repo string) (pulls []Pull, more bool, err error) {
	if !ValidRepository(repo) {
		return nil, false, errors.New("not a repository name")
	}
	// Without this, a refresh could end in the middle and use up calls for nothing.
	if time.Now().Before(c.reset) && c.remaining < callsEach {
		return nil, false, ErrLimited
	}
	var list []struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err = c.get(ctx, repo+"/pulls?state=open&per_page="+strconv.Itoa(MaxPulls+1), &list); err != nil {
		return nil, false, err
	}
	if len(list) > MaxPulls {
		list, more = list[:MaxPulls], true
	}
	for _, p := range list {
		if !commit.MatchString(p.Head.SHA) {
			return nil, false, errors.New("github answer has an unexpected shape")
		}
		checks, err := c.checks(ctx, repo, p.Head.SHA)
		if err != nil {
			return nil, false, err
		}
		pulls = append(pulls, Pull{Number: p.Number, Title: p.Title, Checks: checks})
	}
	return pulls, more, nil
}

// checks joins the two ways in which a program can report about a commit.
func (c *Client) checks(ctx context.Context, repo, sha string) (Checks, error) {
	var runs struct {
		Total int `json:"total_count"`
		Runs  []struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"check_runs"`
	}
	if err := c.get(ctx, repo+"/commits/"+sha+"/check-runs?per_page=100", &runs); err != nil {
		return "", err
	}
	var old struct {
		State string `json:"state"`
		Total int    `json:"total_count"`
	}
	if err := c.get(ctx, repo+"/commits/"+sha+"/status?per_page=1", &old); err != nil {
		return "", err
	}
	seen := map[Checks]bool{Unknown: runs.Total > len(runs.Runs)}
	for _, r := range runs.Runs {
		seen[runState(r.Status, r.Conclusion)] = true
	}
	if old.Total > 0 { // With none, the state is "pending".
		seen[statusState(old.State)] = true
	}
	for _, s := range []Checks{Failed, Running, Unknown, Passed} {
		if seen[s] {
			return s, nil
		}
	}
	return None, nil
}

func runState(status, conclusion string) Checks {
	if status != "completed" {
		return Running
	}
	switch conclusion {
	case "success", "neutral", "skipped":
		return Passed
	case "failure", "timed_out", "cancelled", "action_required", "startup_failure", "stale":
		return Failed
	}
	return Unknown
}

func statusState(state string) Checks {
	switch state {
	case "success":
		return Passed
	case "failure", "error":
		return Failed
	case "pending":
		return Running
	}
	return Unknown
}
