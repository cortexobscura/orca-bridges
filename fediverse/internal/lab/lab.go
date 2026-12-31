// Package lab makes clients for the servers of the probe. It reads their config, refuses
// a network that has a way out, and signs accounts in.
package lab

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/fediverse/internal/masto"
)

// Scopes are the smallest ones that the bot works with.
const Scopes = "read:accounts read:notifications read:statuses write:statuses"

// Config names the servers. Each one has the accounts bot, owner, mallory, carol,
// dave and erin, all with the same password.
type Config struct {
	CA       string   `json:"ca"`       // the certificate that the probe trusts, and no other
	Password string   `json:"password"` // the file with the password
	Servers  []Server `json:"servers"`
}

type Server struct {
	URL   string `json:"url"`
	Login string `json:"login"` // what the login page asks for, with %s for the name
	// Markdown is true for a server that always reads a post as markdown.
	Markdown bool `json:"markdown"`
	// Expect has the results that differ between servers. A proof fails when it
	// measures another one.
	Expect map[string]string `json:"expect"`
}

func ReadConfig(path string) (c Config, err error) {
	b, err := strict.ReadFile(path, "the config", 1<<16)
	if err != nil {
		return c, err
	}
	if err = strict.Decode(b, &c); err != nil {
		return c, fmt.Errorf("the config: %w", err)
	}
	if len(c.Servers) != 2 || c.CA == "" || c.Password == "" {
		return c, errors.New("the config needs ca, password and two servers")
	}
	for _, s := range c.Servers {
		u, err := url.Parse(s.URL)
		if err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Hostname(), ".test") || u.Path != "" {
			return c, fmt.Errorf("%q is not the https address of a server with a name in .test", s.URL)
		}
		if strings.Count(s.Login, "%s") != 1 {
			return c, errors.New("login needs one %s")
		}
	}
	return c, nil
}

// A Lab makes the clients.
type Lab struct {
	Config
	dir, password string
	roots         *x509.CertPool
	number        atomic.Uint32
	lock          sync.Mutex
	secrets       []string
}

// New reads the files of the config. dir gets the files with the tokens.
func New(c Config, dir string) (*Lab, error) {
	l := &Lab{Config: c, dir: dir, roots: x509.NewCertPool()}
	pem, err := os.ReadFile(c.CA)
	if err != nil {
		return nil, err
	}
	if !l.roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("the certificate cannot be read")
	}
	b, err := strict.ReadFile(c.Password, "the password", 1<<10)
	if err != nil {
		return nil, err
	}
	// a second run at the same servers must not get the addresses of the first one, or it
	// starts with a rate limit that is used up.
	l.number.Store(rand.Uint32N(1 << 16)) // #nosec G404 -- no secret
	l.password = string(bytes.TrimSpace(b))
	l.secrets = []string{l.password}
	return l, nil
}

// Closed fails when this computer has a way to the internet. The servers are on the same
// network as the probe. It sends nothing.
func (l *Lab) Closed(ctx context.Context) error {
	if runtime.GOOS != "linux" {
		return errors.New("the probe runs only in the container of its lab, see lab/live.sh")
	}
	for path, column := range map[string]int{"/proc/net/route": 1, "/proc/net/ipv6_route": 0} {
		b, err := os.ReadFile(path) // #nosec G304 -- two fixed paths
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if wayOut(string(b), column) {
			return errors.New("this network has a way out, so the probe does not start")
		}
	}
	for _, s := range l.Servers {
		u, _ := url.Parse(s.URL)
		found, err := net.DefaultResolver.LookupIPAddr(ctx, u.Hostname())
		if err != nil {
			return err
		}
		for _, a := range found {
			if !a.IP.IsPrivate() && !a.IP.IsLoopback() {
				return fmt.Errorf("%s is not a local server", u.Hostname())
			}
		}
	}
	return nil
}

// wayOut says if a table of routes of linux has one to everywhere that is in use. column
// is the one with the destination.
func wayOut(table string, column int) bool {
	for line := range strings.Lines(table) {
		f := strings.Fields(line)
		if len(f) <= column || strings.Trim(f[column], "0") != "" {
			continue
		}
		// in the table of ipv6 the second column is the length, and lo has the route
		// that refuses all.
		if column == 0 && (f[1] != "00" || f[len(f)-1] == "lo") {
			continue
		}
		return true
	}
	return false
}

type from struct {
	next    http.RoundTripper
	address string
}

func (f from) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Forwarded-For", f.address)
	return f.next.RoundTrip(r)
}

// HTTP makes a client that trusts only the certificate of the lab. The servers trust the
// probe as a proxy, so each client has an address of its own, and its own rate limit.
func (l *Lab) HTTP() *http.Client {
	n := l.number.Add(1)
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.TLSClientConfig.RootCAs = l.roots
	return &http.Client{Timeout: 40 * time.Second, Transport: from{t, fmt.Sprintf("10.9.%d.%d", n>>8&255, n&255)}}
}

// Client signs an account in, and gives a client with a new token. The token goes
// through a file, as in a bridge.
func (l *Lab) Client(ctx context.Context, s Server, name, scopes string) (*masto.Client, *Grant, error) {
	h := l.HTTP()
	g, err := signIn(ctx, h, s, fmt.Sprintf(s.Login, name), l.password, scopes)
	if err != nil {
		return nil, nil, fmt.Errorf("sign in %s at %s: %w", name, s.URL, err)
	}
	l.lock.Lock()
	l.secrets = append(l.secrets, g.token, g.secret)
	l.lock.Unlock()
	path := filepath.Join(l.dir, fmt.Sprintf("token-%d", l.number.Add(1)))
	if err = os.WriteFile(path, []byte(g.token+"\n"), 0o600); err != nil {
		return nil, nil, err
	}
	token, err := secret.ReadFile(path, "the token")
	if err != nil {
		return nil, nil, err
	}
	g.File = path
	return masto.New(s.URL, token, h), g, nil
}

// Told says if a text has the password, a token or the secret of an app in it.
func (l *Lab) Told(text string) bool {
	l.lock.Lock()
	defer l.lock.Unlock()
	return slices.ContainsFunc(l.secrets, func(s string) bool { return strings.Contains(text, s) })
}

func Pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
