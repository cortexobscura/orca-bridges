package statefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

var writer = Writer{Sync: (*os.File).Sync}

func TestSaveAndRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if b, found, err := Read(path, "x"); b != nil || found || err != nil {
		t.Errorf("no file: got %q, %v, %v", b, found, err)
	}
	for _, text := range []string{"one", "two"} {
		if err := writer.Save(path, map[string]string{"a": text}); err != nil {
			t.Fatal(err)
		}
		if b, found, err := Read(path, "x"); string(b) != `{"a":"`+text+`"}` || !found || err != nil {
			t.Errorf("got %q, %v, %v", b, found, err)
		}
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("got %v, %v", info, err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if b, found, err := Read(path, "x"); len(b) != 0 || !found || err != nil {
		t.Errorf("an empty file: got %q, %v, %v", b, found, err)
	}
	if err := os.Truncate(path, maxSize+1); err != nil {
		t.Fatal(err)
	}
	if _, found, err := Read(path, "the state"); found || err == nil || err.Error() != "the state is too large" {
		t.Errorf("a large file: got %v, %v", found, err)
	}
}

// A state that nobody could read again must not replace the good one.
func TestSaveTooLarge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	most := strings.Repeat("a", maxSize-2) // and two quotes
	if err := writer.Save(path, most); err != nil {
		t.Fatal(err)
	}
	if err := writer.Save(path, most+"b"); err == nil || err.Error() != "save state: it is too large" {
		t.Error(err)
	}
	if b, found, err := Read(path, "x"); len(b) != maxSize || !found || err != nil {
		t.Errorf("%d bytes, %v, %v", len(b), found, err)
	}
}

// A save that fails leaves the old file, and no other one.
func TestSaveFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := writer.Save(path, 1); err != nil {
		t.Fatal(err)
	}
	full := errors.New("the disk is full")
	// This also makes the close fail.
	broken := func(f *os.File) error { _ = f.Close(); return full }
	for all, same := range map[bool]bool{false: true, true: false} {
		err := Writer{Sync: broken, AllErrors: all}.Save(path, 2)
		if !errors.Is(err, full) || (err.Error() == "save state: the disk is full") != same || errors.Is(err, os.ErrClosed) == same {
			t.Errorf("all errors %v: got %v", all, err)
		}
	}
	if b, _, err := Read(path, "x"); err != nil || string(b) != "1" {
		t.Errorf("got %q, %v", b, err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Errorf("got %v, %v", files, err)
	}
	// The folder is the second one to sync, after the rename.
	for all, fails := range map[bool]bool{false: false, true: true} {
		n := 0
		err := Writer{AllErrors: all, Sync: func(f *os.File) error {
			if n++; n == 2 {
				return f.Close()
			}
			return f.Sync()
		}}.Save(path, 3)
		if (err != nil) != fails {
			t.Errorf("the folder does not close, all errors %v: got %v", all, err)
		}
	}
	if err := writer.Save(path, func() {}); err == nil {
		t.Error("saved a function")
	}
}

func TestLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	open := func() *os.File {
		// #nosec G304 -- a file of this test.
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	first, second := open(), open()
	if err := errors.Join(Lock(first, IsHeld), Sign(first, "a longer text"), Sign(first, "run 12")); err != nil {
		t.Fatal(err)
	}
	if held, err := Look(second); !held || err != nil {
		t.Errorf("got %v, %v", held, err)
	}
	if text, err := Holder(second); text != "run 12" || err != nil {
		t.Errorf("got %q, %v", text, err)
	}
	tries := 0
	if err := Lock(second, func(err error) bool { tries++; return IsHeld(err) }); !IsHeld(err) || tries != lockTries-1 {
		t.Errorf("got %v after %d looks", err, tries)
	}
	if err := Lock(second, func(error) bool { return false }); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("got %v", err)
	}
	Release(first)
	if held, err := Look(second); held || err != nil {
		t.Errorf("got %v, %v", held, err)
	}
	// A short look does not stop the next one.
	if err := Lock(open(), func(err error) bool { return IsHeld(err) && Unlock(second) == nil }); err != nil {
		t.Error(err)
	}
}
