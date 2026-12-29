package room

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/cortexobscura/orca-bridges/core/strict"
)

const (
	dialWait = 20 * time.Second
	// A connection that is dead without a word is found by these.
	aliveEvery = 30 * time.Second
	aliveWait  = 15 * time.Second
	// A line of the server has at most about 1100 bytes.
	maxRaw = 16 << 10
	// So many lines can wait here. The room has at most some lines in a second.
	maxWaiting = 1024
)

// ErrHostKey says that another server answers than the one of the configuration.
var ErrHostKey = errors.New("the host key of the server is not the one in host_key_fingerprint, so nothing was sent to it")

// Key is the bridge's own key.
type Key struct{ signer ssh.Signer }

// Fingerprint returns the fingerprint of the key.
func (k Key) Fingerprint() Fingerprint { return fingerprintOf(k.signer.PublicKey()) }

func fingerprintOf(k ssh.PublicKey) Fingerprint { return Fingerprint(ssh.FingerprintSHA256(k)) }

// ReadKey reads an ed25519 key that only its owner can read. No error repeats the
// content.
func ReadKey(path string) (Key, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Key{}, fmt.Errorf("key_file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o177 != 0 {
		return Key{}, errors.New("key_file: must be a regular file with mode 0600 (chmod 600)")
	}
	b, err := strict.ReadFile(path, "key_file", 16<<10)
	if err != nil {
		return Key{}, fmt.Errorf("key_file: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(b)
	if errors.As(err, new(*ssh.PassphraseMissingError)) {
		return Key{}, errors.New("key_file: the key has a passphrase, and the bridge cannot ask for it; make one with no passphrase")
	}
	if err != nil {
		return Key{}, errors.New("key_file: does not hold a private key")
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		return Key{}, errors.New("key_file: must be an ed25519 key")
	}
	return Key{signer}, nil
}

// conn is one open connection. Its reader never waits for anybody, so the bridge is
// never the reason that the room waits.
type conn struct {
	client *ssh.Client
	in     io.Writer
	// lines ends when the connection does. err is why, and can be read then.
	lines chan line
	err   error
	done  chan struct{} // It is closed then too.
}

// dial connects and starts the stream. Only lines that matter are kept.
func dial(ctx context.Context, c Config, log *slog.Logger, matters func(line) bool) (*conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dialWait)
	defer cancel()
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", c.Server)
	if err != nil {
		return nil, err
	}
	// The end of ctx also ends a handshake that hangs.
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	k, err := open(raw, c, log, matters)
	if !stop() && err == nil {
		_ = k.client.Close()
		err = ctx.Err()
	}
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	return k, nil
}

func open(raw net.Conn, c Config, log *slog.Logger, matters func(line) bool) (*conn, error) {
	wrong := false
	sc, chans, reqs, err := ssh.NewClientConn(raw, c.Server, &ssh.ClientConfig{
		User: c.Name,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(c.Key.signer)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if c.HostKey == "" || fingerprintOf(key) != c.HostKey {
				wrong = true
				return ErrHostKey
			}
			return nil
		},
	})
	if wrong {
		return nil, ErrHostKey
	}
	if err != nil {
		return nil, err
	}
	client := ssh.NewClient(sc, chans, reqs)
	s, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	in, err := s.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := s.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = s.Setenv("TERM", "bot"); err != nil {
		return nil, fmt.Errorf("ask for the bot mode: %w", err)
	}
	if err = s.Shell(); err != nil {
		return nil, err
	}
	k := &conn{client: client, in: in, lines: make(chan line, maxWaiting), done: make(chan struct{})}
	go k.read(out, log, matters)
	go k.keepAlive()
	return k, nil
}

// read passes the lines on until the stream ends.
func (k *conn) read(out io.Reader, log *slog.Logger, matters func(line) bool) {
	defer close(k.lines)
	defer close(k.done)
	r := bufio.NewReaderSize(out, maxRaw)
	warned, long := false, false
	for {
		raw, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = true // The rest of it comes with the next reads.
			continue
		}
		if err != nil {
			k.err = err // What has no end is not a line.
			return
		}
		l, ok := parse(string(raw[:len(raw)-1]))
		if long || !ok {
			long = false
			if !warned {
				warned = true
				log.Warn("the server sent a line that is not in the form of the bot mode; such lines are ignored")
			}
			continue
		}
		if !matters(l) {
			continue
		}
		select {
		case k.lines <- l:
		default:
			log.Error("too many lines wait, and one is dropped", "kind", l.kind)
		}
	}
}

// keepAlive ends a connection whose other side does not answer.
func (k *conn) keepAlive() {
	t := time.NewTicker(aliveEvery)
	defer t.Stop()
	for {
		select {
		case <-k.done:
			return
		case <-t.C:
		}
		dead := time.AfterFunc(aliveWait, func() { _ = k.client.Close() })
		_, _, err := k.client.SendRequest("keepalive@openssh.com", true, nil)
		dead.Stop()
		if err != nil {
			return
		}
	}
}

func (k *conn) close() { _ = k.client.Close() }
