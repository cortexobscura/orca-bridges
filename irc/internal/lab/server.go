package lab

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// A Server is one ergo of the probe. Only this computer can reach it.
type Server struct {
	ergo, dir, Address string
	settings           []string
	Pin                *x509.CertPool
	cmd                *exec.Cmd
	log                *os.File
}

// Start makes a server with the default settings of ergo and these changes, such as
// "ACCOUNTS__NICK_RESERVATION__METHOD=optional", and stops it at the end of the proof.
func (l *Lab) Start(ctx context.Context, settings ...string) (*Server, error) {
	dir, err := os.MkdirTemp(l.Dir, "ergo-")
	if err != nil {
		return nil, err
	}
	s := &Server{ergo: l.Ergo, dir: dir, Pin: x509.NewCertPool(), settings: append([]string{
		"LANGUAGES__ENABLED=false", "SERVER__MOTD=", "SERVER__NAME=irc.example.org",
	}, settings...)}
	// the port stays the same over a restart, so ergo must not choose it.
	port, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s.Address = port.Addr().String()
	if err = port.Close(); err != nil {
		return nil, err
	}
	if err = s.certificate(); err != nil {
		return nil, err
	}
	standard, err := exec.CommandContext(ctx, s.ergo, "defaultconfig").Output() // #nosec G204 -- the user names the program
	if err != nil {
		return nil, err
	}
	config, err := onlyListenAt(string(standard), s.Address)
	if err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(dir, "ircd.yaml"), []byte(config), 0o600); err != nil {
		return nil, err
	}
	if s.log, err = os.Create(filepath.Join(dir, "log")); err != nil { // #nosec G304 -- the folder of this proof
		return nil, err
	}
	l.Later(func() { s.Stop(syscall.SIGKILL); _ = s.log.Close() })
	if err = s.command(ctx, "initdb").Run(); err != nil {
		return nil, fmt.Errorf("initdb: %w", err)
	}
	return s, s.Up(ctx)
}

// onlyListenAt replaces the listeners of the default settings, which are open to
// the network. A setting in the environment would only add one.
func onlyListenAt(config, address string) (string, error) {
	const from, to = "\n    listeners:\n", "\n    # sets the permissions for Unix listen sockets"
	before, rest, ok := strings.Cut(config, from)
	_, after, found := strings.Cut(rest, to)
	if !ok || !found || strings.Contains(after, from) {
		return "", errors.New("the default settings of this ergo have another form")
	}
	return before + from + fmt.Sprintf(`        %q:
            tls:
                cert: cert.pem
                key: key.pem
`, address) + to + after, nil
}

// certificate makes a new certificate. The clients trust this one and no other.
func (s *Server) certificate() error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now()
	form := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "irc-probe"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	cert, err := x509.CreateCertificate(rand.Reader, form, form, key.Public(), key)
	if err != nil {
		return err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	public := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
	if !s.Pin.AppendCertsFromPEM(public) {
		return errors.New("the new certificate cannot be read")
	}
	if err = os.WriteFile(filepath.Join(s.dir, "cert.pem"), public, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.dir, "key.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), 0o600)
}

func (s *Server) command(ctx context.Context, what string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, s.ergo, what, "--conf", "ircd.yaml") // #nosec G204 -- the user names the program
	cmd.Dir, cmd.Stdout, cmd.Stderr = s.dir, s.log, s.log
	cmd.Env = []string{} // and not the one of the user
	for _, one := range s.settings {
		cmd.Env = append(cmd.Env, "ERGO__"+one)
	}
	return cmd
}

// Up starts the server again after Stop.
func (s *Server) Up(ctx context.Context) error {
	// not with ctx: stop ends it, also when ctx has ended.
	s.cmd = s.command(context.WithoutCancel(ctx), "run")
	if err := s.cmd.Start(); err != nil {
		return err
	}
	for range 100 {
		if c, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", s.Address); err == nil {
			return c.Close()
		}
		if err := Pause(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
	text, _ := os.ReadFile(s.log.Name())
	return fmt.Errorf("ergo does not listen: %s", text)
}

// Certificate is the path of the only certificate that a client may trust.
func (s *Server) Certificate() string { return filepath.Join(s.dir, "cert.pem") }

// Stop ends the server, and waits for that.
func (s *Server) Stop(how syscall.Signal) {
	if s.cmd == nil || s.cmd.Process == nil {
		return
	}
	_ = s.cmd.Process.Signal(how)
	_ = s.cmd.Wait()
	s.cmd = nil
}

func (s *Server) Restart(ctx context.Context, how syscall.Signal) error {
	s.Stop(how)
	return s.Up(ctx)
}

func Pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
