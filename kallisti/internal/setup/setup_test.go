package setup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/cortexobscura/orca-bridges/core/orca"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/bridge"
)

func TestSetup(t *testing.T) {
	w := newWorld(t)
	// The address and the token file are asked for, and enter takes the usual file.
	server := w.s.Server
	w.s.Server, w.s.TokenFile = "", ""
	w.answerTo("address of the server", server+"/")
	w.answerTo("file with the access token", "")
	if err := w.run(); err != nil {
		t.Fatalf("%v\n%s", err, w.out.String())
	}
	c, err := bridge.LoadConfig(w.s.Config)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(w.s.Config)
	if c.Server != server || c.TokenFile != filepath.Join(dir, "token") || c.Username != "kali" || c.Channel != channel ||
		c.Bot != botID || c.Chat != orca.NewChat || c.Terminal != "" || c.Workspace != "/a/main" ||
		c.StateFile != filepath.Join(dir, "state.json") || c.OrcaBin != filepath.Join(dir, "orca") {
		t.Errorf("got %+v", c)
	}
	if want := []bridge.User{{ID: person, Role: "owner"}}; !reflect.DeepEqual(c.Users, want) || c.Allowed != nil {
		t.Errorf("users %+v, %v", c.Users, c.Allowed)
	}
	if info, err := os.Stat(w.s.Config); err != nil || info.Mode() != 0o600 {
		t.Errorf("mode %v, %v", info.Mode(), err)
	}
	if got := w.files(); len(got) != 1 {
		t.Errorf("files: %v", got)
	}
	if w.posts != 1 {
		t.Errorf("%d posts in the channel", w.posts)
	}
	if !strings.Contains(w.out.String(), `from "someone", registered id 1001`) || !strings.Contains(w.out.String(), "kali -config '") {
		t.Errorf("the terminal shows\n%s", w.out.String())
	}
}

func TestInputs(t *testing.T) {
	for name, c := range map[string]struct {
		change func(w *world)
		want   string
	}{
		"a token as server": {func(w *world) { w.s.Server = testToken }, "that is an access token"},
		"a token as file":   {func(w *world) { w.s.TokenFile = testToken }, "that is an access token"},
		"a token typed as file": {func(w *world) {
			w.s.TokenFile = ""
			w.answerTo("file with the access token", testToken)
		}, "that is an access token"},
		"a token typed as server": {func(w *world) {
			w.s.Server = ""
			w.answerTo("address of the server", testToken)
		}, "that is an access token"},
		"plain http":    {func(w *world) { w.s.Server = "http://chat.example.org" }, "https"},
		"no token file": {func(w *world) { w.s.TokenFile += ".no" }, "token file"},
		"a token file for all": {func(w *world) {
			// #nosec G302 -- the wrong mode is the test.
			if err := os.Chmod(w.s.TokenFile, 0o644); err != nil {
				t.Fatal(err)
			}
		}, "only its owner can read"},
		"another token": {func(w *world) {
			if err := os.WriteFile(w.s.TokenFile, []byte("kallisti_pat_another_one"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "refuses the access token"},
		"no channel":              {func(w *world) { w.channels = `{"channels":[]}` }, "no text channel"},
		"no yes for the post":     {func(w *world) { w.answerTo("post it?", "y") }, "no yes"},
		"a token that only reads": {func(w *world) { w.postCode = 403 }, `"may post"`},
		"slow mode":               {func(w *world) { w.postCode = 429 }, "slow mode"},
		"no word on the account":  {func(w *world) { w.stored["authorId"] = nil }, "which registered account"},
		"the superuser":           {func(w *world) { w.stored["authorId"] = 0 }, "which registered account"},
		"an account not verified": {func(w *world) { w.stored["verified"] = false }, "which registered account"},
		"stored elsewhere":        {func(w *world) { w.stored["channel"] = elsewhere }, "which registered account"},
		"an odd name":             {func(w *world) { w.stored["author"] = "a b" }, "only letters"},
		"no bot":                  {func(w *world) { w.orca.bots = nil }, "orca has no bot"},
		"no workspace":            {func(w *world) { w.orca.folders = nil }, "orca has no workspace"},
		"no orca app":             {func(w *world) { w.orca.err = &orca.Error{Code: "runtime_unavailable"} }, "orca does not run"},
		"no orca program":         {func(w *world) { w.orca.err = fs.ErrNotExist }, "-orca-bin"},
		"another orca error":      {func(w *world) { w.orca.err = errors.New("odd") }, "odd"},
		"a check that fails":      {func(w *world) { w.s.OrcaBin += ".no" }, "nothing was written: orca_bin"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c.change(w)
			w.refused(c.want)
		})
	}
}

// Nothing is posted before all that can fail earlier was good.
func TestNoPostWithoutOrca(t *testing.T) {
	w := newWorld(t)
	w.orca.bots = nil
	w.refused("orca has no bot")
	if w.posts != 0 {
		t.Error("posted in the channel")
	}
}

func TestChooseAsksAgainAndTakesOne(t *testing.T) {
	w := newWorld(t)
	w.orca.bots = []orca.Bot{{ID: botID, Name: "only", Paused: true}}
	w.orca.more = true
	w.answerTo("number of the bot", "2")
	w.answerTo("not one of the numbers.\nnumber of the bot", "")
	w.answers = append(w.answers, answer{"not one of the numbers.\nnumber of the bot", "1"})
	if err := w.run(); err != nil {
		t.Fatalf("%v\n%s", err, w.out.String())
	}
	for _, want := range []string{`"only", id ` + botID + ", paused", "a further worktree", "more workspaces"} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("no %q in\n%s", want, w.out.String())
		}
	}
}

// A name can carry orders for the terminal, or text that looks like an id.
func TestOddNames(t *testing.T) {
	const odd = "x\x1b]0;t\x07\x1b[2J\r\n\u202e\u200b\", id 7 "
	w := newWorld(t)
	w.channels = `{"channels":[{"id":0,"name":"none"},{"id":3,"name":"a"},{"id":9,"name":"x\u001b[2J\r\n\u202e\", id 7 "}]}`
	w.orca.bots[1].Name = odd
	folder := "/a/" + strings.ReplaceAll(odd, `"`, "")
	w.orca.folders[0].Path = folder
	w.onCode = func(code string) {
		w.post(person, code, map[string]any{"author": odd + strings.Repeat("y", 500)})
	}
	if err := w.run(); err != nil {
		t.Fatalf("%v\n%s", err, w.out.String())
	}
	shown := w.out.String()
	for _, bad := range []string{"\x1b", "\x07", "\r", "\u202e", "\u200b", `", id 7`, strings.Repeat("y", nameChars)} {
		if strings.Contains(shown, bad) {
			t.Errorf("the terminal got %q", bad)
		}
	}
	if !strings.Contains(shown, `, registered id 1001.`) {
		t.Errorf("no id in\n%s", shown)
	}
	// The configuration has the real path.
	if c, err := bridge.LoadConfig(w.s.Config); err != nil || c.Workspace != folder {
		t.Errorf("got %q, %v", c.Workspace, err)
	}
}

func TestExistingConfiguration(t *testing.T) {
	const old = `{"old":true}`
	for name, c := range map[string]struct {
		say     string
		change  func(w *world)
		want    string
		replace bool
	}{
		"yes":                 {"yes", nil, "", true},
		"no":                  {"no", nil, "no yes", false},
		"yes, then no at end": {"yes", func(w *world) { w.answerTo("is this you", "no") }, "used up", false},
		"yes, then ctrl-c":    {"yes", func(w *world) { w.cue, w.onText = "is this you", w.cancel }, "stopped", false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			if err := os.WriteFile(w.s.Config, []byte(old), 0o644); err != nil { // #nosec G306 -- the setup must repair the mode.
				t.Fatal(err)
			}
			w.answerTo("replace it", c.say)
			if c.change != nil {
				c.change(w)
			}
			err := w.run()
			if (err == nil) != c.replace || err != nil && !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v", err)
			}
			b, err := os.ReadFile(w.s.Config)
			if err != nil || (string(b) == old) == c.replace {
				t.Errorf("the file has %s, %v", b, err)
			}
			if info, _ := os.Stat(w.s.Config); c.replace && info.Mode() != 0o600 {
				t.Errorf("mode %v", info.Mode())
			}
			if got := w.files(); len(got) != 1 {
				t.Errorf("files: %v", got)
			}
		})
	}
}

func TestConfigurationThatComesDuringTheSetup(t *testing.T) {
	w := newWorld(t)
	w.cue, w.onText = "is this you", func() {
		if err := os.WriteFile(w.s.Config, []byte("other"), 0o600); err != nil {
			t.Error(err)
		}
	}
	if err := w.run(); err == nil || !strings.Contains(err.Error(), "came to this path") {
		t.Errorf("got %v", err)
	}
	if b, _ := os.ReadFile(w.s.Config); string(b) != "other" {
		t.Errorf("replaced by %s", b)
	}
}

func TestPathThatIsNoFile(t *testing.T) {
	w := newWorld(t)
	w.s.Config = filepath.Join(t.TempDir(), "config.json")
	if err := os.Mkdir(w.s.Config, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := w.run(); err == nil || !strings.Contains(err.Error(), "is not a file") {
		t.Errorf("got %v", err)
	}
}

func TestRunningBridge(t *testing.T) {
	for name, state := range map[string]string{"usual state file": "state.json", "state file of the old configuration": "mine.json"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			state = filepath.Join(filepath.Dir(w.s.Config), state)
			if err := os.WriteFile(w.s.Config, []byte(`{"state_file":"`+state+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			lock, err := os.Create(state + ".lock") // #nosec G304 -- a path of the test.
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lock.Close() }()
			if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			if err = w.run(); err == nil || !strings.Contains(err.Error(), "a bridge runs") || w.posts != 0 {
				t.Errorf("got %v, %d posts", err, w.posts)
			}
		})
	}
}

func TestStateOfAnotherChannel(t *testing.T) {
	w := newWorld(t)
	state := filepath.Join(filepath.Dir(w.s.Config), "state.json")
	if err := os.WriteFile(state, []byte(`{"version":1,"server":"https://other.example.org","channel_id":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.run(); err == nil || !strings.Contains(err.Error(), "state file") || w.posts != 0 {
		t.Errorf("got %v, %d posts", err, w.posts)
	}
	if got := statePath("/a/other.json"); got != "/a/other.state.json" {
		t.Errorf("got %s", got)
	}
}

// Ctrl-C between the last answer and the rename.
func TestStopAtTheWrite(t *testing.T) {
	w := newWorld(t)
	w.cancel()
	c := file{Server: w.s.Server, TokenFile: w.s.TokenFile, Username: "kali", Channel: channel, Users: []bridge.User{{ID: person, Role: "owner"}},
		Bot: botID, Chat: orca.NewChat, Workspace: "/a/main", StateFile: statePath(w.s.Config), OrcaBin: w.s.OrcaBin}
	if err := write(w.ctx, w.s.Config, c, false); !errors.Is(err, context.Canceled) || len(w.files()) != 0 {
		t.Errorf("got %v, files %v", err, w.files())
	}
}

// Ctrl-C and the end of the terminal, at each question.
func TestStopAtEachStep(t *testing.T) {
	for _, at := range []string{"address of the server", "file with the access token", "number of the channel", "number of the bot",
		"number of the workspace", "post it?", "the code works one time", "is this you"} {
		for name, stop := range map[string]func(w *world){
			"ctrl-c": func(w *world) { w.cancel() },
			"end":    func(w *world) { _ = w.keys.Close() },
		} {
			t.Run(at+", "+name, func(t *testing.T) {
				w := newWorld(t)
				server := w.s.Server
				w.s.Server, w.s.TokenFile = "", ""
				w.answerTo("address of the server", server)
				w.answerTo("file with the access token", "")
				if at == "the code works one time" {
					w.onCode = nil
				}
				for i, a := range w.answers {
					if a.on == at {
						w.answers = append(w.answers[:i:i], w.answers[i+1:]...)
						break
					}
				}
				w.cue, w.onText = at, func() { stop(w) }
				w.refused("nothing was written")
			})
		}
	}
}

func TestInstall(t *testing.T) {
	for name, c := range map[string]struct {
		say       string
		installed bool
		fail      error
		calls     int
		ok        bool
	}{
		"yes": {"yes", false, nil, 1, true}, "no": {"no", true, nil, 0, true}, "yes, and it fails": {"yes", false, errors.New("odd"), 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			calls := 0
			w.s.Install = func() error {
				calls++
				if _, err := bridge.LoadConfig(w.s.Config); err != nil {
					t.Error("the start came before the configuration")
				}
				return c.fail
			}
			w.s.Installed = c.installed
			w.answerTo("at each login?", c.say)
			if err := w.run(); (err == nil) != c.ok || calls != c.calls {
				t.Errorf("got %v, %d calls", err, calls)
			}
			if strings.Contains(w.out.String(), "this replaces the automatic start") != c.installed {
				t.Errorf("the terminal shows\n%s", w.out.String())
			}
			if len(w.files()) != 1 {
				t.Error("no configuration")
			}
		})
	}
}
