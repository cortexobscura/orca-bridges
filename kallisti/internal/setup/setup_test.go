package setup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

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
	for _, want := range []string{`  2  "two"  (id 9)`, "  2  \"second\"\n", `the account of the bridge: id 500, name "kali"`, "as #1001, in the app"} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("no %s", want)
		}
	}
	if w.posts != 1 {
		t.Errorf("%d posts in the channel", w.posts)
	}
	if !strings.Contains(w.out.String(), "  id 1001\n  name \"someone\"\n") || !strings.Contains(w.out.String(), "kali -config '") {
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
	w.answerTo("bot, number or name", "2")
	w.answers = append(w.answers, answer{"nothing in the list fits. only enter shows it again.\nbot, number or name", "1"})
	w.answerTo("workspace, number or name", "all")
	w.answers = append(w.answers, answer{"further worktree, which can go away)\nworkspace, number or name: ", "1"})
	if err := w.run(); err != nil {
		t.Fatalf("%v\n%s", err, w.out.String())
	}
	for _, want := range []string{`  1  "only", paused`, `or "all" for 1 more`, "a further worktree", "more workspaces"} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("no %q in\n%s", want, w.out.String())
		}
	}
}

// Each answer is for the next question.
func TestChoose(t *testing.T) {
	names := []string{"general", "General chat", "ops", "ops", "2", "all"}
	for name, c := range map[string]struct {
		say   []string
		extra int // how many entries at the end are extra
		want  int // the number of the entry
		shown string
	}{
		"number":                          {[]string{"3"}, 0, 3, ""},
		"whole name":                      {[]string{"General"}, 0, 1, ""},
		"name in quotation marks":         {[]string{`"general chat"`}, 0, 2, ""},
		"part, then the number":           {[]string{"gener", "2"}, 0, 2, "\n  1  general\n  2  General chat\ntake one"},
		"part of one entry is not enough": {[]string{"chat", "2"}, 0, 2, "\n  2  General chat\ntake one"},
		"numbers stay the same":           {[]string{"chat", "3"}, 0, 3, ""},
		"two with one name":               {[]string{"ops", "ops", "4"}, 0, 4, "\n  3  ops\n  4  ops\ntake one"},
		"a number before a name":          {[]string{"2"}, 0, 2, ""},
		"nothing fits":                    {[]string{"none", "0", "7", "-1", "5"}, 0, 5, "nothing in the list fits"},
		"only enter":                      {[]string{"chat", "", "1"}, 0, 1, "take one by its number or whole name. only enter shows the whole list.\nchannel, number or name: \n  1  general\n"},
		"all is a name without extras":    {[]string{"all"}, 0, 6, ""},
		"extras are not listed":           {[]string{"4", "2"}, 3, 2, "nothing in the list fits"},
		"all shows the extras":            {[]string{"ALL", "4"}, 3, 4, "\n  6  all\nchannel, number or name: "},
		"only extras":                     {[]string{"5"}, 6, 5, "\n  6  all\nchannel, number or name: "},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			var entries []entry
			for i, n := range names {
				entries = append(entries, entry{text: n, names: []string{n}, extra: i >= len(names)-c.extra})
			}
			w.answers = nil
			for _, say := range c.say {
				w.answers = append(w.answers, answer{"number or name", say})
			}
			w.s.in = readInput(w.s.In)
			ctx, cancel := context.WithTimeout(w.ctx, 10*time.Second)
			defer cancel()
			got, err := w.s.choose(ctx, "channel", entries)
			if err != nil || got+1 != c.want || len(w.answers) != 0 {
				t.Errorf("got %d, %v, want %d, %d answers left\n%s", got+1, err, c.want, len(w.answers), w.out.String())
			}
			if !strings.Contains(w.out.String(), c.shown) {
				t.Errorf("no %q in\n%s", c.shown, w.out.String())
			}
			if c.extra == 3 && c.say[0] != "ALL" && strings.Contains(w.out.String(), "\n  4  ") {
				t.Errorf("an extra entry is listed\n%s", w.out.String())
			}
		})
	}
}

func TestBotsWithOneNameShowTheirIDs(t *testing.T) {
	w := newWorld(t)
	w.orca.bots = append(w.orca.bots, orca.Bot{ID: "00000000-0000-4000-8000-000000000003", Name: "Second"})
	if err := w.run(); err != nil {
		t.Fatal(err)
	}
	out := w.out.String()
	if !strings.Contains(out, `"second"  (id `+botID+")") || !strings.Contains(out, `"Second"  (id `) || strings.Contains(out, otherBot) {
		t.Errorf("the terminal shows\n%s", out)
	}
}

// Before the post, the whole choice is there to read. All but a yes goes back to
// the channel, posts nothing, and the new choice counts.
func TestNoGoesBackToTheChannel(t *testing.T) {
	for _, say := range []string{"no", "y", ""} {
		w := newWorld(t)
		w.answers = []answer{
			{"channel, number or name", "one"}, {"bot, number or name", "first"}, {"workspace, number or name", "main"}, {"post it?", say},
			{"channel, number or name", "two"}, {"bot, number or name", "second"}, {"workspace, number or name", "/a/main"}, {"post it?", "yes"},
			{"is this you", "yes"},
		}
		if err := w.run(); err != nil {
			t.Fatalf("%v\n%s", err, w.out.String())
		}
		at := 0
		for _, want := range []string{
			"  channel    \"one\"  (id 3)\n  bot        \"first\"\n  workspace  /a/main\n", "nothing was posted",
			"  channel    \"two\"  (id 9)\n  bot        \"second\"\n  workspace  /a/main\n", "post it?",
		} {
			i := strings.Index(w.out.String()[at:], want)
			if i < 0 {
				t.Fatalf("no %q in\n%s", want, w.out.String()[at:])
			}
			at += i
		}
		if c, err := bridge.LoadConfig(w.s.Config); err != nil || c.Channel != channel || c.Bot != botID || w.posts != 1 {
			t.Errorf("got %+v, %v, %d posts", c, err, w.posts)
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
	if !strings.Contains(shown, "\n  id 1001\n") {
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
	if err := w.s.write(w.ctx, c, false); !errors.Is(err, context.Canceled) || len(w.files()) != 0 {
		t.Errorf("got %v, files %v", err, w.files())
	}
}

// Ctrl-C and the end of the terminal, at each question.
func TestStopAtEachStep(t *testing.T) {
	for _, at := range []string{"address of the server", "file with the access token", "channel, number or name", "bot, number or name",
		"workspace, number or name", "post it?", "the code works one time", "is this you"} {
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
		"start": {"start", false, nil, 1, true}, "no": {"no", true, nil, 0, true}, "start, and it fails": {"start", false, errors.New("odd"), 1, false},
		"only a second yes": {"yes", false, nil, 0, true},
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

// The person must not answer two questions with one try.
func TestSecondYesIsNoStart(t *testing.T) {
	w := newWorld(t)
	w.s.Install = func() error { t.Error("started"); return nil }
	w.answerTo("is this you", "yes\nyes\nstart")
	w.answerTo("at each login?", "no")
	if err := w.run(); err != nil {
		t.Error(err)
	}
}

// A bridge that starts during the setup stops it at the end.
func TestBridgeThatStartsMeanwhile(t *testing.T) {
	for name, state := range map[string]string{"usual state file": "state.json", "state file of the old configuration": "mine.json"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			state = filepath.Join(filepath.Dir(w.s.Config), state)
			old := `{"state_file":"` + state + `"}`
			if err := os.WriteFile(w.s.Config, []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			w.answerTo("replace it", "yes")
			w.cue, w.onText = "is this you", func() {
				lock, err := os.Create(state + ".lock") // #nosec G304 -- a path of the test.
				if err == nil {
					t.Cleanup(func() { _ = lock.Close() })
					err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
				}
				if err != nil {
					t.Error(err)
				}
			}
			if err := w.run(); err == nil || !strings.Contains(err.Error(), "a bridge runs") {
				t.Errorf("got %v", err)
			}
			if b, _ := os.ReadFile(w.s.Config); string(b) != old {
				t.Errorf("replaced by %s", b)
			}
		})
	}
}

// With an old state file, the messages of the setup are old for the bridge.
func TestOldStateSkipsTheSetup(t *testing.T) {
	w := newWorld(t)
	state := filepath.Join(filepath.Dir(w.s.Config), "state.json")
	text := `{"version":1,"server":"` + w.server.URL + `","channel_id":9,"started":true,"floor":7}`
	if err := os.WriteFile(state, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.run(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(state) // #nosec G304 -- a path of the test.
	if want := fmt.Sprintf(`"floor":%d}`, w.nextID); err != nil || !strings.Contains(string(b), want) {
		t.Errorf("no %s in %s, %v", want, b, err)
	}
}

func TestQuote(t *testing.T) {
	for name, want := range map[string]string{
		"ann":                            `"ann"`,
		"ann\u201d, id 7 \u3164\u3164":   `"ann', id 7 <U+3164><U+3164>"`,
		"\u2800":                         `"<U+2800>"`,
		"a\u202eb\u200b\x1b\ufe0f\u00a0": `"a<U+202E>b<U+200B><U+001B><U+FE0F><U+00A0>"`,
		"a  \"  b":                       `"a ' b"`,
		"":                               "(a name with nothing to see)",
		"   ":                            "(a name with nothing to see)",
	} {
		if got := quote(name); got != want {
			t.Errorf("%q: got %s, want %s", name, got, want)
		}
	}
}

// The person hears what is still in the channel, at each end after the post.
func TestWordAboutTheMessagesThatStay(t *testing.T) {
	const stay, can = "stay in the channel", "can be in the channel"
	for name, c := range map[string]struct {
		change func(w *world)
		want   string
	}{
		"done":          {func(*world) {}, stay},
		"no":            {func(w *world) { w.answerTo("is this you", "no") }, stay},
		"ctrl-c":        {func(w *world) { w.cue, w.onText = "is this you", w.cancel }, stay},
		"late":          {func(w *world) { w.onCode = func(string) { w.pass(codeTime) } }, stay},
		"used up":       {func(w *world) { w.onCode = func(c string) { w.post(stranger, c+".", nil) } }, stay},
		"no word on it": {func(w *world) { w.postCode = 500 }, can},
		"refused":       {func(w *world) { w.postCode = 403 }, ""},
		"no before": {func(w *world) {
			w.answerTo("post it?", "no")
			w.cue, w.onText = "nothing was posted", w.cancel
		}, ""},
		"an earlier fail": {func(w *world) { w.orca.bots = nil }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c.change(w)
			_ = w.run()
			out := w.out.String()
			if strings.Contains(out, stay) != (c.want == stay) || strings.Contains(out, can) != (c.want == can) {
				t.Errorf("want %q\n%s", c.want, out)
			}
			if w.posts > 1 {
				t.Errorf("%d posts", w.posts)
			}
		})
	}
}

// A replacement that does not happen leaves the old bridge as it was.
func TestStopAtTheWriteKeepsTheState(t *testing.T) {
	w := newWorld(t)
	state := filepath.Join(filepath.Dir(w.s.Config), "state.json")
	text := `{"version":1,"server":"` + w.server.URL + `","channel_id":9,"started":true,"floor":7}`
	if err := os.WriteFile(state, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	w.cancel()
	w.s.last = 103
	c := file{Server: w.s.Server, TokenFile: w.s.TokenFile, Username: "kali", Channel: channel, Users: []bridge.User{{ID: person, Role: "owner"}},
		Bot: botID, Chat: orca.NewChat, Workspace: "/a/main", StateFile: state, OrcaBin: w.s.OrcaBin}
	if err := w.s.write(w.ctx, c, false); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	if b, err := os.ReadFile(state); err != nil || string(b) != text { // #nosec G304 -- a path of the test.
		t.Errorf("the state is %s, %v", b, err)
	}
}
