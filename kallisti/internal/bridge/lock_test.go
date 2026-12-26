package bridge

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunning(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	is := func(want bool) {
		t.Helper()
		pid, running, err := Running(w.cfg.StateFile)
		if err != nil || running != want || running && pid != os.Getpid() {
			t.Errorf("got %d, %v, %v", pid, running, err)
		}
	}
	is(false)
	stop := w.begin(w.bridge(false))
	is(true)
	// The same state by another path is the same lock.
	link := filepath.Join(w.dir, "link")
	if err := os.Symlink(filepath.Dir(w.cfg.StateFile), link); err != nil {
		t.Fatal(err)
	}
	other := w.cfg
	other.StateFile = filepath.Join(link, filepath.Base(w.cfg.StateFile))
	if _, err := openStore(other); err == nil || !strings.Contains(err.Error(), "another bridge") {
		t.Errorf("a second bridge started: %v", err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	is(false)
	// A link to the file itself would have a lock of its own.
	other.StateFile = filepath.Join(w.dir, "other.json")
	if err := os.Symlink(w.cfg.StateFile, other.StateFile); err != nil {
		t.Fatal(err)
	}
	if _, err := openStore(other); err == nil {
		t.Error("accepted a link")
	}
}

func TestStateFileOfAnOpenMode(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.seed(func(*state) {})
	// #nosec G302 -- the wrong mode is the test.
	if err := os.Chmod(w.cfg.StateFile, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if info, err := os.Stat(w.cfg.StateFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}
}

// The lock gets the process id, so a link must not lead to another file.
func TestLockIsNoLink(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	target := filepath.Join(w.dir, "precious")
	if err := errors.Join(os.WriteFile(target, []byte("text"), 0o600), os.MkdirAll(filepath.Dir(w.cfg.StateFile), 0o700),
		os.Symlink(target, w.cfg.StateFile+".lock")); err != nil {
		t.Fatal(err)
	}
	if s, err := openStore(w.cfg); err == nil {
		s.close()
		t.Error("accepted a link")
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "text" {
		t.Errorf("the target has %q, %v", b, err)
	}
}
