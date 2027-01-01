package lab

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadConfig(t *testing.T) {
	if _, err := ReadConfig("../../lab/config.json"); err != nil {
		t.Error(err)
	}
	good := `{"ca":"a","password":"b","host":"ejabberd"}`
	for name, text := range map[string]string{
		"a real server": strings.Replace(good, "ejabberd", "example.org", 1),
		"an address":    strings.Replace(good, "ejabberd", "::1", 1),
		"no host":       `{"ca":"a","password":"b"}`,
		"another field": strings.Replace(good, `"ca"`, `"x":"x","ca"`, 1),
		"good":          good,
	} {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadConfig(path); (err == nil) != (name == "good") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestWayOut(t *testing.T) {
	const head = "Iface\tDestination\tGateway\n"
	for _, one := range []struct {
		table  string
		column int
		want   bool
	}{
		{head + "eth0\t004E1FAC\t00000000\n", 1, false},
		{head + "eth0\t00000000\t014E1FAC\n", 1, true},
		{"fe800000000000000000000000000000 40 0 eth0\n", 0, false},
		{"00000000000000000000000000000000 00 0 lo\n", 0, false},
		{"00000000000000000000000000000000 00 0 eth0\n", 0, true},
	} {
		if got := wayOut(one.table, one.column); got != one.want {
			t.Errorf("%q: %v", one.table, got)
		}
	}
}

// TestProxy: the proofs of a broken connection are worth nothing when the proxy does not
// break it where it says.
func TestProxy(t *testing.T) {
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	open := func(p *Proxy) (client, server net.Conn) {
		c, err := new(net.Dialer).DialContext(t.Context(), "tcp", p.Address)
		if err != nil {
			t.Fatal(err)
		}
		s, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close(); _ = s.Close() })
		return c, s
	}
	p, err := NewProxy(t.Context(), l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	c, s := open(p)
	p.CutAfter(5)
	if _, err = c.Write([]byte("123")); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Write([]byte("4567")); err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(s); string(b) != "12345" {
		t.Errorf("the server got %q", b)
	}
	if !bytes.Equal(p.Sent(), []byte("1234567")) {
		t.Errorf("the client sent %q", p.Sent())
	}

	c, s = open(p)
	p.Deaf(true)
	_, _ = s.Write([]byte("lost"))
	_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if n, err := c.Read(make([]byte, 9)); n > 0 || !os.IsTimeout(err) {
		t.Error("a deaf client hears", n, err)
	}
	p.Deaf(false)
	_, _ = s.Write([]byte("ok"))
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b := make([]byte, 2)
	if _, err = io.ReadFull(c, b); err != nil || string(b) != "ok" {
		t.Errorf("%q %v", b, err)
	}
	p.Freeze(true)
	_, _ = c.Write([]byte("lost"))
	_ = s.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if n, err := s.Read(b); n > 0 || !os.IsTimeout(err) {
		t.Error("a dead line is open", n, err)
	}
}
