package bridge

import (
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
