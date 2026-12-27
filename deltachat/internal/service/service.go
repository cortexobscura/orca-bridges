// Package service runs the bridge as a launchd agent or a systemd unit of one
// user.
package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"
	"unicode"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/bridge"
)

const (
	name = "kali-delta"
	// launchd wants the name of an owner in front.
	domainName = "com.github.cortexobscura."
)

// Service is the bridge of one data folder, as launchd or systemd knows it.
type Service struct {
	// Label is its name there. Each data folder has its own, so a command for a
	// test folder never touches the service of another one.
	Label, Bin, Dir, Log string
	// File is what launchd or systemd reads at login.
	File string
	// Control is launchctl or systemctl. It is empty on a system with neither, and
	// then File is empty too.
	Control string
	Systemd bool
	Out     io.Writer
	// Patience bounds the wait for a bridge to end, StartWait the one for a
	// bridge to run, and Poll is their step.
	Patience, StartWait, Poll time.Duration
}

// DefaultDir returns the data folder of a command that names none.
func DefaultDir() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".config", name), err
}

// New returns the service of the present user for a data folder.
func New(dir string, out io.Writer) (*Service, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	bin, err := os.Executable()
	if err != nil {
		return nil, err
	}
	s := &Service{Bin: bin, Dir: dir, Out: out, Patience: 100 * time.Second, StartWait: 10 * time.Second, Poll: 200 * time.Millisecond}
	suffix, err := suffixOf(dir)
	if err != nil {
		return nil, err
	}
	s.Label = name + suffix
	if runtime.GOOS == "darwin" {
		s.Log = filepath.Join(home, "Library", "Logs", name, s.Label+".log")
		s.Label = domainName + s.Label
		s.File = filepath.Join(home, "Library", "LaunchAgents", s.Label+".plist")
		s.Control = "/bin/launchctl"
		return s, nil
	}
	s.Log = filepath.Join(home, ".local", "state", name, s.Label+".log")
	if path, err := exec.LookPath("systemctl"); err == nil {
		s.Control, s.Systemd = path, true
		s.File = filepath.Join(home, ".config", "systemd", "user", s.Label+".service")
	}
	return s, nil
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

func (s *Service) needControl() error {
	if s.Control == "" {
		return errors.New("this command needs launchd or systemd. use kali-delta run, or the service manager of this host")
	}
	return nil
}

var (
	//go:embed agent.plist
	plist string
	//go:embed agent.service
	unit string
)

// Render returns the file for launchd or systemd.
func (s *Service) Render() ([]byte, error) {
	if err := s.needControl(); err != nil {
		return nil, err
	}
	for _, path := range []string{s.Bin, s.Dir, s.Log} {
		if strings.ContainsFunc(path, unicode.IsControl) {
			return nil, fmt.Errorf("the path %q has a character that the service file cannot have", path)
		}
	}
	text := plist
	if s.Systemd {
		text = unit
	}
	t, err := template.New("service").Funcs(template.FuncMap{
		"xml": func(s string) (string, error) {
			var b strings.Builder
			err := xml.EscapeText(&b, []byte(s))
			return b.String(), err
		},
		"unit": func(s string) string {
			return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s) + `"`
		},
	}).Parse(text)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	err = t.Execute(&b, s)
	return b.Bytes(), err
}

func domain() string              { return "gui/" + strconv.Itoa(os.Getuid()) }
func (s *Service) target() string { return domain() + "/" + s.Label }
func (s *Service) unit() string   { return s.Label + ".service" }

func (s *Service) control(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.Patience)
	defer cancel()
	if s.Systemd {
		args = append([]string{"--user"}, args...)
	}
	// #nosec G204 -- the program is fixed and the arguments are the program's own.
	out, err := exec.CommandContext(ctx, s.Control, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", filepath.Base(s.Control), strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

var launchdPID = regexp.MustCompile(`(?m)^\s*pid = (\d+)$`)

// look reports whether launchd or systemd has the service on, which means that it
// starts the bridge again after a crash. pid is its process, or 0.
func (s *Service) look() (on bool, pid int) {
	if s.Control == "" {
		return false, 0
	}
	if s.Systemd {
		out, err := s.control("show", "-p", "ActiveState", "-p", "MainPID", s.unit())
		if err != nil {
			return false, 0
		}
		for line := range strings.Lines(out) {
			switch key, value, _ := strings.Cut(strings.TrimSpace(line), "="); key {
			case "ActiveState":
				on = value != "inactive" && value != "failed"
			case "MainPID":
				pid, _ = strconv.Atoi(value)
			}
		}
		return on, pid
	}
	out, err := s.control("print", s.target())
	if err != nil {
		return false, 0
	}
	if m := launchdPID.FindStringSubmatch(out); m != nil {
		pid, _ = strconv.Atoi(m[1])
	}
	return true, pid
}

func (s *Service) until(wait time.Duration, what string, ok func() (bool, error)) error {
	for end := time.Now().Add(wait); ; time.Sleep(s.Poll) {
		done, err := ok()
		if done || err != nil {
			return err
		}
		if time.Now().After(end) {
			return errors.New(what)
		}
	}
}

// awaitBridge waits until the bridge of the service has the folder. That launchd
// took the service does not prove it.
func (s *Service) awaitBridge() error {
	return s.until(s.StartWait, "the service did not start a bridge. see kali-delta status", func() (bool, error) {
		h, err := bridge.Running(s.Dir)
		if err != nil || !h.Bridge || h.PID == 0 {
			return false, err
		}
		_, pid := s.look()
		return pid == h.PID, nil
	})
}

// alone refuses when a kali-delta that is not the service works in the folder.
// The lock would keep the bridge of the service out, so nothing would break, but
// the service would only try again and again.
func (s *Service) alone() error {
	h, err := bridge.Running(s.Dir)
	if err != nil || !h.Held {
		return err
	}
	if _, pid := s.look(); pid != 0 && pid == h.PID {
		return nil
	}
	if !h.Bridge {
		return errors.New("another kali-delta works in this folder now. try again when it is done")
	}
	return errors.New("a bridge that the service did not start is running. two of them must not have one account. stop it first: ctrl-c in its terminal")
}

func (s *Service) load() error {
	if !s.Systemd {
		_, err := s.control("bootstrap", domain(), s.File)
		return err
	}
	if _, err := s.control("daemon-reload"); err != nil {
		return err
	}
	_, err := s.control("enable", "--now", s.unit())
	return err
}

func (s *Service) unload() error {
	if on, _ := s.look(); !on {
		return nil
	}
	// The call can fail while the end is in progress, so only the result counts.
	var failed error
	if s.Systemd {
		_, failed = s.control("stop", s.unit())
	} else {
		_, failed = s.control("bootout", s.target())
	}
	err := s.until(s.Patience, "timeout: the service is still on", func() (bool, error) {
		on, _ := s.look()
		return !on, nil
	})
	if err != nil {
		return errors.Join(failed, err)
	}
	return nil
}

func (s *Service) say(format string, args ...any) { _, _ = fmt.Fprintf(s.Out, format+"\n", args...) }

// check says what keeps the bridge of the service from running.
func (s *Service) check() error {
	f, err := bridge.Open(s.Dir)
	if err == nil {
		err = f.Ready()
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
	if err = s.unload(); err != nil {
		return err
	}
	// #nosec G301 -- this is the mode that the system gives the folder.
	if err = os.MkdirAll(filepath.Dir(s.File), 0o755); err != nil {
		return err
	}
	if err = os.WriteFile(s.File+".new", b, 0o600); err != nil {
		return err
	}
	if err = os.Rename(s.File+".new", s.File); err != nil {
		return err
	}
	if err = s.load(); err != nil {
		return err
	}
	if err = s.awaitBridge(); err != nil {
		return err
	}
	s.say("installed and started: %s\nlog: %s", s.File, s.Log)
	return nil
}

func (s *Service) installed() bool {
	_, err := os.Stat(s.File)
	return s.File != "" && err == nil
}

// Uninstall stops the service and removes its file, and nothing else.
func (s *Service) Uninstall() error {
	if err := s.needControl(); err != nil {
		return err
	}
	if err := s.unload(); err != nil {
		return err
	}
	if s.installed() {
		if s.Systemd {
			if _, err := s.control("disable", s.unit()); err != nil {
				return err
			}
		}
		if err := os.Remove(s.File); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if s.Systemd {
			if _, err := s.control("daemon-reload"); err != nil {
				return err
			}
		}
	}
	s.say("uninstalled. the data folder and the log are still there")
	return nil
}

// Start starts an installed service that was stopped.
func (s *Service) Start() error {
	if err := s.needControl(); err != nil {
		return err
	}
	if !s.installed() {
		return errors.New("not installed. run kali-delta install")
	}
	if err := s.check(); err != nil {
		return err
	}
	on, pid := s.look()
	var err error
	switch {
	case !on || s.Systemd:
		err = s.load()
	case pid == 0:
		_, err = s.control("kickstart", s.target())
	}
	if err == nil {
		err = s.awaitBridge()
	}
	if err == nil {
		s.say("started")
	}
	return err
}

// Stop ends the bridge, also one in a terminal. A send that has begun can end
// first. An installed service starts again at the next login. It needs no good
// configuration.
func (s *Service) Stop() error {
	if err := s.unload(); err != nil {
		return err
	}
	h, err := bridge.Running(s.Dir)
	if err != nil {
		return err
	}
	if h.Bridge {
		if h.PID == 0 {
			return errors.New("a bridge of an older version is running. stop it with ctrl-c in its terminal")
		}
		if err = syscall.Kill(h.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		err = s.until(s.Patience, "timeout: the bridge still runs", func() (bool, error) {
			h, err := bridge.Running(s.Dir)
			return !h.Bridge, err
		})
		if err != nil {
			return err
		}
	}
	s.say("stopped")
	return nil
}

// Status prints what runs, and reports whether a bridge does. It needs no good
// configuration.
func (s *Service) Status() (bool, error) {
	line := func(name, format string, args ...any) { s.say("%-9s %s", name+":", fmt.Sprintf(format, args...)) }
	h, err := bridge.Running(s.Dir)
	on, pid := s.look()
	switch {
	case err != nil:
		line("bridge", "not known: %v", err)
	case !h.Bridge:
		line("bridge", "not running")
	case h.PID == 0:
		line("bridge", "running, an older version in a terminal")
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
	case on && h.Bridge:
		line("service", "on, but the other bridge has the folder. it takes over when that one ends")
	case on:
		line("service", "on, but its bridge ended. see the log")
	case s.installed():
		line("service", "installed, but off until the next login or kali-delta start")
	default:
		line("service", "not installed")
	}
	if err := s.logFault(); err != nil {
		line("log", "cannot be opened for writing, so the service cannot start the bridge: %v", err)
	}
	if lines := tail(s.Log, 5); lines != "" {
		line("log", "%s\n%s", s.Log, lines)
	}
	return h.Bridge, err
}

// logFault returns why the service cannot open its log, or nil. launchd shows
// that nowhere else. This makes no file.
func (s *Service) logFault() error {
	// #nosec G304 -- the path is the program's own.
	f, err := os.OpenFile(s.Log, os.O_APPEND|os.O_WRONLY, 0)
	if err == nil {
		return f.Close()
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// The service makes the file, and the folders that are not there.
	dir := filepath.Dir(s.Log)
	for ; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, err = os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	const writeAndSearch = 2 | 1
	if err = syscall.Access(dir, writeAndSearch); err != nil {
		return &fs.PathError{Op: "write to", Path: dir, Err: err}
	}
	return nil
}

// tail returns the last lines of a log. The log has no message text.
func tail(path string, n int) string {
	// #nosec G304 -- the path is the program's own.
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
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
