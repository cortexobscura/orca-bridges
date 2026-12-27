package service

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The golden files are from the code that each bridge had before it shared this
// one. An installed service must get the same file again.
func TestRender(t *testing.T) {
	for file, s := range map[string]*Service{
		"config.plist": {Program: Program{Option: "-config"}},
		"dir.plist":    {Program: Program{Option: "-dir"}},
		"dir.service":  {Program: Program{Option: "-dir", Description: "kali-delta, a bridge between Delta Chat and an Orca bot"}, Systemd: true},
	} {
		s.Label, s.Bin, s.Log, s.Control = "test.x", "/opt/a & b/<x>", `/l\x.log`, "x"
		got, err := s.Render(`/d %h/"c".json`)
		if err != nil {
			t.Fatal(err)
		}
		// #nosec G304 -- a file of this test.
		want, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: %v, got %s", file, err, got)
		}
	}
}

func TestNoControl(t *testing.T) {
	s := &Service{Program: Program{NoControl: "there is none"}}
	if _, err := s.Render("x"); err == nil || err.Error() != "there is none" {
		t.Errorf("got %v", err)
	}
	if on, pid := s.Look(); on || pid != 0 {
		t.Errorf("got %v, %d", on, pid)
	}
	if err := s.LogFault(); err != nil || s.Tail(5) != "" || s.Installed() {
		t.Errorf("no file, but got %v", err)
	}
}

func TestPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, linux := range []bool{false, true} {
		s, err := New(Program{Name: "kali-x", Linux: linux}, "kali-x-1", nil)
		if err != nil {
			t.Fatal(err)
		}
		label, log, file := "com.github.cortexobscura.kali-x-1", home+"/Library/Logs/kali-x/kali-x-1.log", home+"/Library/LaunchAgents/com.github.cortexobscura.kali-x-1.plist"
		if runtime.GOOS != "darwin" {
			log, file = "", ""
			if linux {
				label, log = "kali-x-1", home+"/.local/state/kali-x/kali-x-1.log"
				if s.Control != "" {
					file = home + "/.config/systemd/user/kali-x-1.service"
				}
			}
		}
		if s.Label != label || s.Log != log || s.File != file || s.Systemd && !linux {
			t.Errorf("linux %v: got %+v", linux, s)
		}
	}
}

func TestErrorsOfControl(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launchctl")
	// #nosec G306 -- it must be executable.
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho no\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for brief, want := range map[bool]string{true: "launchctl bootstrap: exit status 3: no", false: "launchctl bootstrap " + domain() + " /f: exit status 3: no"} {
		s := &Service{Program: Program{Brief: brief}, File: "/f", Control: path, Patience: 10 * time.Second}
		if err := s.Load(); err == nil || err.Error() != want {
			t.Errorf("got %v, want %s", err, want)
		}
	}
}

func TestUntil(t *testing.T) {
	s := &Service{Poll: time.Millisecond}
	if err := s.Until(5*time.Millisecond, "too late", func() (bool, error) { return false, nil }); err == nil || err.Error() != "too late" {
		t.Errorf("got %v", err)
	}
	failed := errors.New("failed")
	if err := s.Until(time.Minute, "too late", func() (bool, error) { return false, failed }); !errors.Is(err, failed) {
		t.Errorf("got %v", err)
	}
}

func TestTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("a long line\n", 2000)+"one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := (&Service{Log: path}).Tail(3); got != "a long line\none\ntwo" {
		t.Errorf("got %q", got)
	}
}
