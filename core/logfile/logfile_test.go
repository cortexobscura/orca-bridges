package logfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "x.log")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	l.max = 100
	for i := range 60 {
		if _, err := l.Write([]byte(strings.Repeat(string(rune('A'+i)), 39) + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1+logOld {
		t.Fatalf("%d files, %v", len(files), err)
	}
	for _, f := range files {
		info, err := f.Info()
		if err != nil || info.Size() > 100 || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", f.Name(), info, err)
		}
	}
	// #nosec G304 -- a file of this test.
	if got, err := os.ReadFile(path); err != nil || !strings.HasSuffix(string(got), strings.Repeat(string(rune('A'+59)), 39)+"\n") {
		t.Errorf("newest line: %q, %v", got, err)
	}
	// A new start goes on in the same file, with its size.
	if l, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.size == 0 {
		t.Error("the old size is forgotten")
	}
}

func TestCrashFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crash")
	for range 8 {
		f, err := OpenCrash(path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString("report\n")
		if err = errors.Join(err, f.Close()); err != nil {
			t.Fatal(err)
		}
	}
	files, err := filepath.Glob(path + "*")
	if err != nil || len(files) != 1+logOld {
		t.Errorf("%v, %v", files, err)
	}
}

// No line is lost when the old log cannot move.
func TestLogThatCannotRotate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	// A folder with something in it cannot be replaced by a file.
	mkdir(t, filepath.Join(path+".1", "x"), 0o700)
	mkdir(t, filepath.Join(path+".2", "x"), 0o700)
	write(t, path+".3", "oldest\n", 0o600)
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.max = 100
	want := ""
	for i := range 30 {
		line := strings.Repeat(string(rune('A'+i)), 39) + "\n"
		want += line
		if _, err := l.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	// #nosec G304 -- a file of this test.
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Errorf("%d of %d bytes, %v", len(got), len(want), err)
	}
	// It rotates again when it can.
	if err := os.RemoveAll(path + ".2"); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := l.Write([]byte(strings.Repeat("z", 39) + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Stat(path + ".1"); err != nil || info.IsDir() {
		t.Errorf("no rotation: %v, %v", info, err)
	}
}

func TestLogClosesItsMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	write(t, path, "old\n", 0o600)
	// #nosec G302 -- the wrong mode is the test.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}
}

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path, mode); err != nil {
		t.Fatal(err)
	}
}
