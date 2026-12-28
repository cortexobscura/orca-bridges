// Package service runs the bridge as a launchd agent or a systemd unit of one
// user.
package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/cortexobscura/orca-bridges/core/service"
	"github.com/cortexobscura/orca-bridges/matrix/internal/bridge"
)

const name = "kali-matrix"

var program = service.Program{
	Name:        name,
	Description: "kali-matrix, a bridge between Matrix and an Orca bot",
	Linux:       true,
	Option:      "-dir",
	NoControl:   "this command needs launchd or systemd. use kali-matrix run, or the service manager of this host",
	StillOn:     "timeout: the service is still on",
}

var errNotInstalled = errors.New("not installed. run kali-matrix install")

// Service is the bridge of one data folder, as launchd or systemd knows it. Each
// folder has a label of its own, so a command for a test folder never touches the
// service of another one.
type Service struct {
	service.Service
	Dir string
	// Shared is for tests, see bridge.Options.
	Shared string
}

// DefaultDir returns the data folder of a command that names none.
func DefaultDir() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".config", name), err
}

// New returns the service of the present user for a data folder.
func New(dir string, out io.Writer) (*Service, error) {
	suffix, err := suffixOf(dir)
	if err != nil {
		return nil, err
	}
	s, err := service.New(program, name+suffix, out)
	if err != nil {
		return nil, err
	}
	return &Service{Service: *s, Dir: dir}, nil
}

// suffixOf is "" for the default folder. Another one gets a name of its own from
// its path.
func suffixOf(dir string) (string, error) {
	usual, err := DefaultDir()
	if err != nil {
		return "", err
	}
	real := func(path string) string {
		if p, err := filepath.EvalSymlinks(path); err == nil {
			return p
		}
		return path
	}
	if real(dir) == real(usual) {
		return "", nil
	}
	sum := sha256.Sum256([]byte(real(dir)))
	return "-" + hex.EncodeToString(sum[:4]), nil
}

// Render returns the file for launchd or systemd.
func (s *Service) Render() ([]byte, error) {
	if err := s.NeedControl(); err != nil {
		return nil, err
	}
	for _, path := range []string{s.Bin, s.Dir, s.Log} {
		if strings.ContainsFunc(path, unicode.IsControl) {
			return nil, fmt.Errorf("the path %q has a character that the service file cannot have", path)
		}
	}
	// systemd takes none of these in the path of a program, however they are written, and
	// says so only when it loads the file. The old service has ended by then.
	if s.Systemd && strings.ContainsAny(s.Bin, `"'\`) {
		return nil, fmt.Errorf("systemd cannot start the program %s, because its path has a quote or a backslash. build it at another path", s.Bin)
	}
	return s.Service.Render(s.Dir)
}

// awaitBridge waits until the bridge of the service has the folder. That launchd
// took the service does not prove it.
func (s *Service) awaitBridge() error {
	return s.Until(s.StartWait, "the service did not start a bridge. see kali-matrix status", func() (bool, error) {
		h, err := bridge.Running(s.Dir)
		if err != nil || !h.Runs() {
			return false, err
		}
		_, pid := s.Look()
		return pid == h.PID, nil
	})
}

// alone refuses when a kali-matrix that is not the service works in the folder.
// The lock would keep the bridge of the service out, so nothing would break, but
// the service would only try again and again.
func (s *Service) alone() error {
	h, err := bridge.Running(s.Dir)
	if err != nil || !h.Held {
		return err
	}
	if _, pid := s.Look(); pid != 0 && pid == h.PID {
		return nil
	}
	if !h.Runs() {
		return errors.New("another kali-matrix works in this folder now. try again when it is done")
	}
	return errors.New("a bridge that the service did not start is running. two of them must not have one account. stop it first: ctrl-c in its terminal")
}

// check says what keeps the bridge of the service from running.
func (s *Service) check() error {
	f, err := bridge.Open(s.Dir, bridge.Options{Shared: s.Shared})
	if err == nil {
		err = f.Ready(context.Background())
	}
	if err == nil {
		err = s.alone()
	}
	return err
}

// Install writes the service file and starts the service. It changes nothing when
// the bridge is not ready to run, or when another one runs.
func (s *Service) Install() error {
	b, err := s.Render()
	if err != nil {
		return err
	}
	if strings.Contains(s.Bin, "go-build") {
		return errors.New("build the program first. go run makes only a temporary one")
	}
	if err = s.check(); err != nil {
		return err
	}
	if err = s.Replace(b); err != nil {
		return err
	}
	if err = s.awaitBridge(); err != nil {
		return err
	}
	s.Say("installed and started: %s\nlog: %s", s.File, s.Log)
	return nil
}

// Uninstall stops the service and removes its file, and nothing else.
func (s *Service) Uninstall() error {
	if err := s.NeedControl(); err != nil {
		return err
	}
	if err := s.Unload(); err != nil {
		return err
	}
	if s.Installed() {
		if err := s.Remove(); err != nil {
			return err
		}
	}
	s.Say("uninstalled. the data folder and the log are still there")
	return nil
}

// Start starts an installed service that was stopped.
func (s *Service) Start() error {
	if err := s.NeedControl(); err != nil {
		return err
	}
	if !s.Installed() {
		return errNotInstalled
	}
	if err := s.check(); err != nil {
		return err
	}
	on, pid := s.Look()
	var err error
	if on && pid == 0 {
		// its bridge has ended. launchd starts it only 30 seconds after the last start,
		// also when it is asked to, but a service that it did not have on starts at once.
		err = s.Unload()
	}
	if err == nil && pid == 0 {
		err = s.Load()
	}
	if err == nil {
		err = s.awaitBridge()
	}
	if err == nil {
		s.Say("started")
	}
	return err
}

// Restart ends the bridge of an installed service and starts it again, also when it
// was stopped. It checks all that Start does before it ends anything, so a wrong edit
// of config.json leaves the running bridge alone.
func (s *Service) Restart() error {
	if err := s.NeedControl(); err != nil {
		return err
	}
	if !s.Installed() {
		return errNotInstalled
	}
	err := s.check()
	if err == nil {
		err = s.Unload()
	}
	if err == nil {
		err = s.Load()
	}
	if err == nil {
		err = s.awaitBridge()
	}
	if err == nil {
		s.Say("restarted")
	}
	return err
}

// Stop ends the bridge, also one in a terminal. A send that has begun can end
// first. An installed service starts again at the next login. It needs no good
// configuration.
func (s *Service) Stop() error {
	if err := s.Unload(); err != nil {
		return err
	}
	h, err := bridge.Running(s.Dir)
	if err != nil {
		return err
	}
	if h.Runs() {
		err = s.End(h.PID, func() (bool, error) {
			h, err := bridge.Running(s.Dir)
			return !h.Runs(), err
		})
		if err != nil {
			return err
		}
	}
	s.Say("stopped")
	return nil
}

// Status prints what runs, and reports whether a bridge does. It needs no good
// configuration.
func (s *Service) Status() (bool, error) {
	line := func(name, format string, args ...any) { s.Say("%-11s %s", name+":", fmt.Sprintf(format, args...)) }
	h, err := bridge.Running(s.Dir)
	on, pid := s.Look()
	switch {
	case err != nil:
		line("bridge", "not known: %v", err)
	case !h.Runs():
		line("bridge", "not running")
	case h.PID == pid:
		line("bridge", "running, process %d, started by the service", h.PID)
	default:
		line("bridge", "running, process %d, not started by the service", h.PID)
	}
	switch {
	case s.Control == "":
		line("service", "this system has no launchd and no systemd")
	case on && pid != 0:
		line("service", "on")
	case on && h.Runs():
		line("service", "on, but the other bridge has the folder. it takes over when that one ends")
	case on:
		line("service", "on, but its bridge ended. see the log")
	case s.Installed():
		line("service", "installed, but off until the next login or kali-matrix start")
	default:
		line("service", "not installed")
	}
	if err := s.LogFault(); err != nil {
		line("log", "cannot be opened for writing, so the service cannot start the bridge: %v", err)
	}
	if lines := s.Tail(5); lines != "" {
		line("log", "%s\n%s", s.Log, lines)
	}
	return h.Runs(), err
}
