// Package service runs the bridge as a launchd agent of one user.
package service

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"

	"github.com/cortexobscura/kali/internal/bridge"
)

// Label names the agent in launchd.
const Label = "com.github.cortexobscura.kali"

// Agent is the bridge as launchd knows it.
type Agent struct {
	Label, Bin, Config, Log string
	// Plist is the file in the LaunchAgents folder of the user.
	Plist string
	// Launchctl is the program that controls launchd. It is empty on a system
	// without launchd, and then Plist and Log are empty too.
	Launchctl string
	Out       io.Writer
	// Patience bounds the wait for a bridge to end, and Poll is its step.
	Patience, Poll time.Duration
}

// New returns the agent of the present user.
func New(config string, out io.Writer) (*Agent, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	bin, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if config == "" {
		config = filepath.Join(home, ".config", "kali", "config.json")
	}
	if config, err = filepath.Abs(config); err != nil {
		return nil, err
	}
	a := &Agent{Label: Label, Bin: bin, Config: config, Out: out, Patience: 100 * time.Second, Poll: 200 * time.Millisecond}
	if runtime.GOOS == "darwin" {
		a.Log = filepath.Join(home, "Library", "Logs", "kali", "kali.log")
		a.Plist = filepath.Join(home, "Library", "LaunchAgents", Label+".plist")
		a.Launchctl = "/bin/launchctl"
	}
	return a, nil
}

func (a *Agent) needLaunchd() error {
	if a.Launchctl == "" {
		return errors.New("this command needs launchd, which only macos has; run the bridge in the foreground with kali -config <file>, or under the service manager of this host")
	}
	return nil
}

//go:embed agent.plist
var plist string

// Render returns the launchd file.
func (a *Agent) Render() ([]byte, error) {
	if err := a.needLaunchd(); err != nil {
		return nil, err
	}
	t, err := template.New("plist").Funcs(template.FuncMap{"xml": func(s string) (string, error) {
		var b strings.Builder
		err := xml.EscapeText(&b, []byte(s))
		return b.String(), err
	}}).Parse(plist)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	err = t.Execute(&b, a)
	return b.Bytes(), err
}

func domain() string            { return "gui/" + strconv.Itoa(os.Getuid()) }
func (a *Agent) target() string { return domain() + "/" + a.Label }

func (a *Agent) launchctl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), a.Patience)
	defer cancel()
	// #nosec G204 -- the program is fixed and the arguments are the program's own.
	out, err := exec.CommandContext(ctx, a.Launchctl, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("launchctl %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// loaded reports whether launchd knows the agent. It then starts it again after
// a crash.
func (a *Agent) loaded() bool {
	if a.Launchctl == "" {
		return false
	}
	_, err := a.launchctl("print", a.target())
	return err == nil
}

func (a *Agent) until(what string, ok func() (bool, error)) error {
	for end := time.Now().Add(a.Patience); ; time.Sleep(a.Poll) {
		done, err := ok()
		if done || err != nil {
			return err
		}
		if time.Now().After(end) {
			return errors.New("timeout: " + what)
		}
	}
}

func (a *Agent) unload() error {
	if !a.loaded() {
		return nil
	}
	// The call can fail while the end is in progress, so only the result counts.
	_, failed := a.launchctl("bootout", a.target())
	if err := a.until("launchd still has the agent", func() (bool, error) { return !a.loaded(), nil }); err != nil {
		return errors.Join(failed, err)
	}
	return nil
}

func (a *Agent) say(format string, args ...any) { _, _ = fmt.Fprintf(a.Out, format+"\n", args...) }

// Install writes the launchd file and starts the agent. It changes nothing when
// the configuration is wrong or another bridge runs.
func (a *Agent) Install() error {
	if err := a.needLaunchd(); err != nil {
		return err
	}
	c, err := bridge.LoadConfig(a.Config)
	if err != nil {
		return err
	}
	if err = bridge.CheckOffline(c); err != nil {
		return err
	}
	if strings.Contains(a.Bin, "go-build") {
		return errors.New("build the program first; go run makes only a temporary one")
	}
	if !a.loaded() {
		if _, running, err := bridge.Running(c.StateFile); err != nil {
			return err
		} else if running {
			return errors.New("a bridge that launchd did not start is running; stop it first")
		}
	}
	b, err := a.Render()
	if err != nil {
		return err
	}
	if err = a.unload(); err != nil {
		return err
	}
	// #nosec G301 -- this is the mode that macos gives the folder.
	if err = os.MkdirAll(filepath.Dir(a.Plist), 0o755); err != nil {
		return err
	}
	if err = os.WriteFile(a.Plist+".new", b, 0o600); err != nil {
		return err
	}
	if err = os.Rename(a.Plist+".new", a.Plist); err != nil {
		return err
	}
	if _, err = a.launchctl("bootstrap", domain(), a.Plist); err != nil {
		return err
	}
	a.say("installed and started: %s\nlog: %s", a.Plist, a.Log)
	return nil
}

// Uninstall stops the agent and removes the launchd file, and nothing else.
func (a *Agent) Uninstall() error {
	if err := a.needLaunchd(); err != nil {
		return err
	}
	if err := a.unload(); err != nil {
		return err
	}
	if err := os.Remove(a.Plist); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	a.say("uninstalled. the configuration, the token, the state and the log are still there")
	return nil
}

// Start starts an installed agent that was stopped.
func (a *Agent) Start() error {
	if err := a.needLaunchd(); err != nil {
		return err
	}
	if _, err := os.Stat(a.Plist); err != nil {
		return errors.New("not installed")
	}
	var err error
	if a.loaded() {
		_, err = a.launchctl("kickstart", a.target())
	} else {
		_, err = a.launchctl("bootstrap", domain(), a.Plist)
	}
	if err == nil {
		a.say("started")
	}
	return err
}

// Stop ends the bridge, also one that a person started. A send or a post that
// has begun can end first. An installed agent starts again at the next login.
func (a *Agent) Stop() error {
	c, err := bridge.LoadConfig(a.Config)
	if err != nil {
		return err
	}
	if err = a.unload(); err != nil {
		return err
	}
	pid, running, err := bridge.Running(c.StateFile)
	if err != nil {
		return err
	}
	if running {
		if pid == 0 {
			return errors.New("a bridge of an older version is running; stop it with ctrl-c in its terminal")
		}
		if err = syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		err = a.until("the bridge still runs", func() (bool, error) {
			_, running, err := bridge.Running(c.StateFile)
			return !running, err
		})
		if err != nil {
			return err
		}
	}
	a.say("stopped")
	return nil
}

// Status prints what runs, and reports whether a bridge does.
func (a *Agent) Status() (bool, error) {
	c, err := bridge.LoadConfig(a.Config)
	if err != nil {
		return false, err
	}
	pid, running, err := bridge.Running(c.StateFile)
	if err != nil {
		return false, err
	}
	switch {
	case running && pid == 0:
		a.say("bridge: running (an older version)")
	case running:
		a.say("bridge: running, process %d", pid)
	default:
		a.say("bridge: not running")
	}
	_, statErr := os.Stat(a.Plist)
	switch {
	case a.Launchctl == "":
		a.say("automatic start: only on macos")
	case a.loaded():
		a.say("automatic start: on")
	case statErr == nil:
		a.say("automatic start: installed, stopped until the next login or kali start")
	default:
		a.say("automatic start: not installed")
	}
	waiting, open, unposted, err := bridge.Work(c)
	if err != nil {
		return running, err
	}
	a.say("questions: %d waiting, %d with the bot. messages not posted yet: %d", waiting, open, unposted)
	if lines := tail(a.Log, 5); lines != "" {
		a.say("log: %s\n%s", a.Log, lines)
	}
	return running, nil
}

// tail returns the last lines of a log. The log has no message text.
func tail(path string, n int) string {
	// #nosec G304 -- the path is the program's own.
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > 8<<10 {
		if _, err = f.Seek(-8<<10, io.SeekEnd); err != nil {
			return ""
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, 8<<10))
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
