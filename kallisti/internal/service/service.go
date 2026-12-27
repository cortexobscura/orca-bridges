// Package service runs the bridge as a launchd agent of one user.
package service

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/cortexobscura/orca-bridges/core/service"
	"github.com/cortexobscura/orca-bridges/kallisti/internal/bridge"
)

// Label names the agent in launchd.
const Label = "com.github.cortexobscura.kali"

var program = service.Program{
	Name:      "kali",
	Option:    "-config",
	NoControl: "this command needs launchd, which only macos has; run the bridge in the foreground with kali -config <file>, or under the service manager of this host",
	StillOn:   "timeout: launchd still has the agent",
	Brief:     true,
}

// Agent is the bridge as launchd knows it. On a system without launchd it has no
// file and no log.
type Agent struct {
	service.Service
	Config string
}

// New returns the agent of the present user.
func New(config string, out io.Writer) (*Agent, error) {
	s, err := service.New(program, "kali", out)
	if err != nil {
		return nil, err
	}
	if config == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		config = filepath.Join(home, ".config", "kali", "config.json")
	}
	if config, err = filepath.Abs(config); err != nil {
		return nil, err
	}
	return &Agent{Service: *s, Config: config}, nil
}

// Render returns the launchd file.
func (a *Agent) Render() ([]byte, error) { return a.Service.Render(a.Config) }

// loaded reports whether launchd knows the agent. It then starts it again after
// a crash.
func (a *Agent) loaded() bool {
	on, _ := a.Look()
	return on
}

// awaitBridge waits until a bridge runs. That launchd took the agent does not
// prove it.
func (a *Agent) awaitBridge(stateFile string) error {
	return a.Until(a.StartWait, "no bridge runs, see `kali status`", func() (bool, error) {
		_, running, err := bridge.Running(stateFile)
		return running, err
	})
}

// Install writes the launchd file and starts the agent. It changes nothing when
// the configuration is wrong or another bridge runs.
func (a *Agent) Install() error {
	if err := a.NeedControl(); err != nil {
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
	if err = a.Replace(b); err != nil {
		return err
	}
	if err = a.awaitBridge(c.StateFile); err != nil {
		return err
	}
	a.Say("installed and started: %s\nlog: %s", a.File, a.Log)
	return nil
}

// Uninstall stops the agent and removes the launchd file, and nothing else.
func (a *Agent) Uninstall() error {
	if err := a.NeedControl(); err != nil {
		return err
	}
	if err := a.Unload(); err != nil {
		return err
	}
	if err := a.Remove(); err != nil {
		return err
	}
	a.Say("uninstalled. the configuration, the token, the state and the log are still there")
	return nil
}

var configArgument = regexp.MustCompile(`<string>-config</string>\s*(<string>[^<]*</string>)`)

// installedConfig returns the configuration that the installed agent uses. The
// caller of start does not have to name it.
func (a *Agent) installedConfig() (string, error) {
	b, err := os.ReadFile(a.File)
	if err != nil {
		return "", errors.New("not installed")
	}
	path := ""
	if m := configArgument.FindSubmatch(b); m == nil || xml.Unmarshal(m[1], &path) != nil {
		return "", errors.New("the launchd file names no configuration; install again")
	}
	return path, nil
}

// Start starts an installed agent that was stopped.
func (a *Agent) Start() error {
	if err := a.NeedControl(); err != nil {
		return err
	}
	path, err := a.installedConfig()
	if err != nil {
		return err
	}
	c, err := bridge.LoadConfig(path)
	if err != nil {
		return err
	}
	if a.loaded() {
		err = a.Kickstart()
	} else {
		err = a.Load()
	}
	if err == nil {
		err = a.awaitBridge(c.StateFile)
	}
	if err == nil {
		a.Say("started")
	}
	return err
}

// Stop ends the bridge, also one that a person started. A send or a post that
// has begun can end first. An installed agent starts again at the next login.
// A configuration with an error does not stop the stop, if its state file is
// known.
func (a *Agent) Stop() error {
	if err := a.Unload(); err != nil {
		return err
	}
	c, wrong := bridge.LoadConfig(a.Config)
	if wrong != nil && !filepath.IsAbs(c.StateFile) {
		return fmt.Errorf("a bridge that a person started can still run, because its state file is not known: %w", wrong)
	}
	pid, running, err := bridge.Running(c.StateFile)
	if err != nil {
		return err
	}
	if running {
		if pid == 0 {
			return errors.New("a bridge of an older version is running; stop it with ctrl-c in its terminal")
		}
		err = a.End(pid, func() (bool, error) {
			_, running, err := bridge.Running(c.StateFile)
			return !running, err
		})
		if err != nil {
			return err
		}
	}
	a.Say("stopped")
	if wrong != nil {
		a.Say("repair this before the next start: %v", wrong)
	}
	return nil
}

// Status prints what runs, and reports whether a bridge does. An error does not
// hide the rest: it comes at the end.
func (a *Agent) Status() (bool, error) {
	c, wrong := bridge.LoadConfig(a.Config)
	pid, running := 0, false
	var failed error
	if filepath.IsAbs(c.StateFile) {
		pid, running, failed = bridge.Running(c.StateFile)
	}
	switch {
	case failed != nil || !filepath.IsAbs(c.StateFile):
		a.Say("bridge: not known")
	case running && pid == 0:
		a.Say("bridge: running (an older version)")
	case running:
		a.Say("bridge: running, process %d", pid)
	default:
		a.Say("bridge: not running")
	}
	_, statErr := os.Stat(a.File)
	switch {
	case a.Control == "":
		a.Say("automatic start: only on macos")
	case a.loaded():
		a.Say("automatic start: on")
	case statErr == nil:
		a.Say("automatic start: installed, stopped until the next login or kali start")
	default:
		a.Say("automatic start: not installed")
	}
	if wrong == nil {
		waiting, open, unposted, err := bridge.Work(c)
		if err == nil {
			a.Say("questions: %d waiting, %d with the bot. messages not posted yet: %d", waiting, open, unposted)
		}
		failed = errors.Join(failed, err)
	}
	if err := a.LogFault(); err != nil {
		a.Say("log: cannot be opened for writing, so launchd cannot start the bridge: %v", err)
	}
	if lines := a.Tail(5); lines != "" {
		a.Say("log: %s\n%s", a.Log, lines)
	}
	return running, errors.Join(failed, wrong)
}
