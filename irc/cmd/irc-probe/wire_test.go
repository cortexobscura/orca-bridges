package main

import (
	"bufio"
	"errors"
	"net"
	"testing"
	"time"
)

func TestDeadWire(t *testing.T) {
	here, there := net.Pipe()
	defer func() { _ = there.Close() }()
	w := newWire(here)
	go func() { _, _ = there.Write([]byte("a")) }()
	b := make([]byte, 1)
	if n, err := w.Read(b); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	ended := make(chan error)
	go func() { _, err := w.Read(make([]byte, 1)); ended <- err }()
	w.kill()
	if n, err := w.Write([]byte("lost")); n != 4 || err != nil {
		t.Error("a write into a dead wire:", n, err)
	}
	if _, err := there.Write([]byte("b")); err != nil {
		t.Error("the other side hears of the end:", err)
	}
	select {
	case err := <-ended:
		t.Fatal("a read from a dead wire ends:", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if err := <-ended; !errors.Is(err, net.ErrClosed) {
		t.Error("after Close:", err)
	}
	w.bury()
	if _, err := there.Write([]byte("c")); err == nil {
		t.Error("the other side does not hear of the burial")
	}
}

func TestFilter(t *testing.T) {
	here, there := net.Pipe()
	defer func() { _ = there.Close() }()
	f := newFilter(here)
	defer func() { _ = f.Close() }()
	go func() { _, _ = f.Write([]byte("CAP REQ account-tag\r\n")) }()
	server := bufio.NewReader(there)
	if line, err := server.ReadString('\n'); line != "CAP REQ account-xyz\r\n" || err != nil {
		t.Errorf("%q %v", line, err)
	}
	go func() {
		_, _ = there.Write([]byte(":s CAP * LS :account-notify account-tag away-notify\r\n:s CAP * NAK :account-xyz\r\n"))
	}()
	client := bufio.NewReaderSize(f, 16)
	for _, want := range []string{":s CAP * LS :account-notify away-notify\r\n", ":s CAP * NAK :account-tag\r\n"} {
		if line, err := client.ReadString('\n'); line != want || err != nil {
			t.Errorf("%q %v", line, err)
		}
	}
}
