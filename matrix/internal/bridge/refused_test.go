package bridge

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

var refused = fmt.Errorf("sync @owner:example.org: %w", matrix.ErrToken)

// One refusal of the login is no proof that it has ended.
func TestLoginRefusedOneTime(t *testing.T) {
	w := newTestWorld(t)
	w.gets(texts(w.text(2, "one")))
	w.home.err = refused
	w.gets(matrix.Batch{})
	if left := w.homeAfter.Sub(w.clock); left != 30*time.Second {
		t.Errorf("the first pause is %v", left)
	}
	w.home.err, w.home.waits, w.paused = nil, nil, nil
	begin := w.clock
	w.gets(texts(w.text(3, "two")))
	if took := w.clock.Sub(begin); len(w.home.waits) != 1 || took != 30*time.Second {
		t.Errorf("%d syncs in %v", len(w.home.waits), took)
	}
	w.gets(matrix.Batch{})
	w.wants("the queue after the pause", w.queue(), "one", "two")
	if strings.Contains(w.log.String(), "example.org") {
		t.Errorf("the log has a name:\n%s", w.log.String())
	}
}

// syncs runs the bridge and returns when it asked the homeserver, until it ends.
func (w *world) syncs(ctx context.Context, each func(n int)) (at []time.Duration, err error) {
	begin := w.clock
	w.home.during = func() {
		at = append(at, w.clock.Sub(begin))
		each(len(at))
	}
	err = w.run(ctx)
	return at, err
}

func TestLoginRefusedForGood(t *testing.T) {
	w := newTestWorld(t)
	w.home.err = refused
	at, err := w.syncs(t.Context(), func(n int) {
		if n > 5 {
			t.Fatal("it never ends")
		}
	})
	if !errors.As(err, new(Stop)) || !strings.Contains(Reason(err), "run kali-matrix setup") {
		t.Errorf("the end: %v", err)
	}
	if want := []time.Duration{0, 30 * time.Second, 300 * time.Second}; !slices.Equal(at, want) {
		t.Errorf("it asked at %v, want %v", at, want)
	}
}

// Another error is no good answer, and a good answer begins the count again.
func TestLoginRefusedAndGoodBetween(t *testing.T) {
	w := newTestWorld(t)
	list := []error{refused, errors.New("cut"), refused, nil, refused, refused, refused}
	at, err := w.syncs(t.Context(), func(n int) {
		if n > len(list) {
			t.Fatal("it never ends")
		}
		w.home.err = list[n-1]
	})
	if !errors.As(err, new(Stop)) || len(at) != len(list) {
		t.Errorf("%d syncs, then %v", len(at), err)
	}
}

// The refusal can also come at the other requests.
func TestLoginRefusedAtASend(t *testing.T) {
	t.Parallel()
	w := newSim(t)
	tries := 0
	w.putErr = func(item) error {
		if tries++; tries == 1 {
			return refused
		}
		return nil
	}
	w.says("one")
	w.works(29 * time.Second)
	if tries != 1 || len(w.got) != 0 {
		t.Errorf("%d tries in the pause", tries)
	}
	w.works(time.Minute)
	w.wants("the bot", w.texts(), "one")
	if len(w.got) != 1 || !w.got[0].React || tries != 2 {
		t.Errorf("%d tries, and the owner has %v", tries, w.got)
	}
}

func TestStopWhileTheLoginIsRefused(t *testing.T) {
	w := newTestWorld(t)
	w.home.err = refused
	w.now = time.Now
	w.pause = newBridge(w.folder, nil, nil, state{}, nil).pause // the real one
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	paused := make(chan struct{})
	w.home.during = func() { close(paused) }
	go func() { ended <- w.run(ctx) }()
	<-paused
	time.Sleep(50 * time.Millisecond)
	select {
	case err := <-ended:
		t.Fatalf("it ended before the stop: %v", err)
	default:
	}
	cancel()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("a stop is no error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("it waits for the end of the pause")
	}
}

// What a repair of config.json alone can end is tried again, and so is an error of
// reading that can pass. The rest needs a command of the owner.
func TestWhatStopsTheService(t *testing.T) {
	const login = `{"homeserver":"https://matrix.example.org","user":"@bot:example.org","device":"D","token":"t","pickle":"cGlja2xl","master_key":"b"}`
	const paired = `{"pairing":{"room":"!r:example.org","owner":"@owner:example.org","master_key":"m","word_event":"$w","bot_key":"b","paired_at":"2026-12-27T00:00:00Z"}}`
	// loop is a file that cannot be read at the moment, also not by root.
	loop := func(name string) func(*testing.T, *Folder) {
		return func(t *testing.T, f *Folder) {
			path := filepath.Join(f.dir, name)
			if err := errors.Join(os.Remove(path), os.Symlink(name, path)); err != nil {
				t.Fatal(err)
			}
		}
	}
	text := func(name, text string) func(*testing.T, *Folder) {
		return func(t *testing.T, f *Folder) { write(t, f.dir, name, text) }
	}
	config := func(change func(*Config)) func(*testing.T, *Folder) {
		return func(_ *testing.T, f *Folder) { change(&f.config) }
	}
	for what, c := range map[string]struct {
		change func(*testing.T, *Folder)
		stop   bool
		want   string
	}{
		"no bot_id":              {config(func(c *Config) { c.OrcaBot = "" }), false, `"bot_id" is not set`},
		"no workspace":           {config(func(c *Config) { c.Workspace = "" }), false, `"mailbox_workspace" is not set`},
		"no orca":                {config(func(c *Config) { c.OrcaBin = "" }), false, `"orca_bin"`},
		"another owner":          {config(func(c *Config) { c.Owner = "@other:example.org" }), false, `correct "owner"`},
		"another bot":            {config(func(c *Config) { c.Bot = "@other:example.org" }), false, "correct config.json"},
		"another homeserver":     {config(func(c *Config) { c.Homeserver = "https://matrx.example.org" }), false, "correct config.json"},
		"state.json, passing":    {loop(stateFile), false, "state.json"},
		"login.json, passing":    {loop("login.json"), false, "login.json"},
		"state.json, damaged":    {text(stateFile, "{"), true, "state.json"},
		"state.json, half":       {text(stateFile, `{"pairing":{"room":"r"}}`), true, "not complete"},
		"state.json, huge":       {text(stateFile, strings.Repeat(" ", 17<<20)), true, "too large"},
		"login.json, damaged":    {text("login.json", "{"), true, "login.json is damaged"},
		"no pairing":             {text(stateFile, "{}"), true, "run kali-matrix pair"},
		"another key":            {text(stateFile, strings.Replace(paired, `"b"`, `"x"`, 1)), true, "run kali-matrix pair"},
		"a pairing with no word": {text(stateFile, strings.Replace(paired, `"$w"`, `""`, 1)), true, "run kali-matrix pair"},
		"half of a setup":        {text("login.json", strings.Replace(login, `"master_key":"b"`, `"master_key":""`, 1)), true, "run kali-matrix setup"},
	} {
		t.Run(what, func(t *testing.T) {
			dir := folder(t, fmt.Sprintf(`{%s,"bot_id":%q,"mailbox_workspace":%q,"orca_bin":"/none"}`, good, botID, workspace))
			write(t, dir, "login.json", login)
			write(t, dir, stateFile, paired)
			f, err := Open(dir, Options{Shared: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.ready(); err != nil {
				t.Fatal("before the change:", err)
			}
			c.change(t, f)
			err = f.Run(t.Context(), slog.New(slog.DiscardHandler))
			if fails(t, what, err, c.want); errors.As(err, new(Stop)) != c.stop {
				t.Errorf("a stop is %v, want %v: %v", !c.stop, c.stop, err)
			}
			if err != nil && strings.Contains(err.Error(), "example.org") {
				t.Errorf("the log gets a name: %v", err)
			}
		})
	}
}

func TestPassingErrors(t *testing.T) {
	for _, err := range []error{
		&fs.PathError{Op: "read", Path: "state.json", Err: syscall.EIO},
		fmt.Errorf("state.json: %w", &fs.PathError{Op: "open", Path: "state.json", Err: syscall.EMFILE}),
		fmt.Errorf("x: %w", syscall.ENFILE),
	} {
		if errors.As(stopFor(err), new(Stop)) {
			t.Errorf("%v stops the service", err)
		}
	}
	if stopFor(nil) != nil || !errors.As(stopFor(errors.New("state.json is too large")), new(Stop)) {
		t.Error("wrong content does not stop it")
	}
}
