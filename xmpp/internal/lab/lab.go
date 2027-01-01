// Package lab makes accounts and connections on the server of the probe. It reads the
// config, refuses a network that has a way out, and has a proxy that breaks connections.
package lab

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/xmpp/internal/chat"
)

// Ports of the server, see lab/ejabberd.yml.
const (
	StartTLS  = "5222"
	DirectTLS = "5223"
	NoTLS     = "5299"
	api       = "5280"
)

// Config names the server.
type Config struct {
	CA       string `json:"ca"`       // the certificate that the probe trusts, and no other
	Password string `json:"password"` // the file with the password of all accounts
	Host     string `json:"host"`     // the name of the server on the network of the lab
}

func ReadConfig(path string) (c Config, err error) {
	b, err := strict.ReadFile(path, "the config", 1<<16)
	if err != nil {
		return c, err
	}
	if err = strict.Decode(b, &c); err != nil {
		return c, fmt.Errorf("the config: %w", err)
	}
	if c.CA == "" || c.Password == "" || c.Host == "" {
		return c, errors.New("the config needs ca, password and host")
	}
	if strings.ContainsAny(c.Host, ".:/") {
		return c, errors.New("the host must be a name of the lab, with no dot")
	}
	return c, nil
}

// A Lab makes accounts.
type Lab struct {
	Config
	password string
	Roots    *x509.CertPool
}

func New(c Config) (*Lab, error) {
	l := &Lab{Config: c, Roots: x509.NewCertPool()}
	pem, err := os.ReadFile(c.CA)
	if err != nil {
		return nil, err
	}
	if !l.Roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("the certificate cannot be read")
	}
	// it is a throwaway one, so it is no file that only its owner can read.
	b, err := strict.ReadFile(c.Password, "the password", 1<<10)
	l.password = string(bytes.TrimSpace(b))
	if err == nil && l.password == "" {
		err = errors.New("the password is empty")
	}
	return l, err
}

// Closed fails when this computer has a way to the internet. It sends nothing.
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
	found, err := net.DefaultResolver.LookupIPAddr(ctx, l.Host)
	if err != nil {
		return err
	}
	for _, a := range found {
		if !a.IP.IsPrivate() && !a.IP.IsLoopback() {
			return fmt.Errorf("%s is not a local server", l.Host)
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

// Call runs a command of the api of the server.
func (l *Lab) Call(ctx context.Context, command string, args map[string]any) (string, error) {
	if args == nil {
		args = map[string]any{}
	}
	b, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "POST", "http://"+net.JoinHostPort(l.Host, api)+"/api/"+command, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	r.Close = true // the server is stopped in some proofs
	r.Header.Set("Content-Type", "application/json")
	a, err := http.DefaultClient.Do(r)
	if err != nil {
		return "", err
	}
	defer func() { _ = a.Body.Close() }()
	var out bytes.Buffer
	if _, err = out.ReadFrom(http.MaxBytesReader(nil, a.Body, 1<<20)); err != nil {
		return "", err
	}
	if a.StatusCode != 200 {
		return "", fmt.Errorf("%s: error %d: %.200s", command, a.StatusCode, strings.ReplaceAll(out.String(), l.password, "…"))
	}
	return out.String(), nil
}

// Ready waits until the server answers.
func (l *Lab) Ready(ctx context.Context) (string, error) {
	var err error
	for range 100 {
		var out string
		if out, err = l.Call(ctx, "status", nil); err == nil && strings.Contains(out, "started") {
			return out, nil
		}
		if err := Pause(ctx, 300*time.Millisecond); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("the server is not ready: %w", err)
}

// Register makes an account with exactly this name.
func (l *Lab) Register(ctx context.Context, name, domain string) error {
	_, err := l.Call(ctx, "register", map[string]any{"user": name, "host": domain, "password": l.password})
	return err
}

// Account makes a new account whose name starts with this one, and gives its address.
func (l *Lab) Account(ctx context.Context, name, domain string) (string, error) {
	name += "-" + strings.ToLower(rand.Text()[:8])
	return name + "@" + domain, l.Register(ctx, name, domain)
}

// Options are the normal ones for an account.
func (l *Lab) Options(address, resource string, on func(*chat.Node)) chat.Options {
	return chat.Options{
		Address: address, Password: l.password, Resource: resource, Roots: l.Roots,
		Host: net.JoinHostPort(l.Host, DirectTLS), Direct: true, On: on,
	}
}

// Told says if a text has the password in it.
func (l *Lab) Told(text string) bool { return strings.Contains(text, l.password) }

func Pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
