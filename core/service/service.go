// Package service has what the bridges share to run as a launchd agent or a
// systemd unit of one user. When a bridge may start or stop, and what it says
// about that, is in the bridge.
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
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"
)

// launchd wants the name of an owner in front.
const domainName = "com.github.cortexobscura."

// Program is what a bridge says about itself.
type Program struct {
	// Name is the folder of its logs.
	Name string
	// Description is for systemd. A program without Linux runs only under launchd.
	Description string
	Linux       bool
	// Option names the configuration in the call of the service command.
	Option string
	// NoControl is the error on a system with no launchd and no systemd, and StillOn
	// the one for a service that does not end.
	NoControl, StillOn string
	// Brief errors name only the command of launchctl, and not all of its arguments.
	Brief bool
}

// Service is a bridge, as launchd or systemd knows it.
type Service struct {
	Program
	// Label is its name there.
	Label, Bin, Log string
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

// New returns the service of the present user. instance names this one among the
// services of the program.
func New(p Program, instance string, out io.Writer) (*Service, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	bin, err := os.Executable()
	if err != nil {
		return nil, err
	}
	s := &Service{Program: p, Label: domainName + instance, Bin: bin, Out: out,
		Patience: 100 * time.Second, StartWait: 10 * time.Second, Poll: 200 * time.Millisecond}
	switch {
	case runtime.GOOS == "darwin":
		s.Log = filepath.Join(home, "Library", "Logs", p.Name, instance+".log")
		s.File = filepath.Join(home, "Library", "LaunchAgents", s.Label+".plist")
		s.Control = "/bin/launchctl"
	case p.Linux:
		s.Label = instance
		s.Log = filepath.Join(home, ".local", "state", p.Name, instance+".log")
		if path, err := exec.LookPath("systemctl"); err == nil {
			s.Control, s.Systemd = path, true
			s.File = filepath.Join(home, ".config", "systemd", "user", s.Label+".service")
		}
	}
	return s, nil
}

// NeedControl returns an error on a system with no launchd and no systemd.
func (s *Service) NeedControl() error {
	if s.Control == "" {
		return errors.New(s.NoControl)
	}
	return nil
}

var (
	//go:embed agent.plist
	plist string
	//go:embed agent.service
	unit string
)

// Render returns the file for launchd or systemd. data is the value of Option.
func (s *Service) Render(data string) ([]byte, error) {
	if err := s.NeedControl(); err != nil {
		return nil, err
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
	err = t.Execute(&b, struct {
		*Service
		Data string
	}{s, data})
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
		if s.Brief {
			args = args[:1]
		}
		return "", fmt.Errorf("%s %s: %w: %s", filepath.Base(s.Control), strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

var launchdPID = regexp.MustCompile(`(?m)^\s*pid = (\d+)$`)

// Look reports whether launchd or systemd has the service on, which means that it
// starts the bridge again after a crash. pid is its process, or 0.
func (s *Service) Look() (on bool, pid int) {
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

// Until waits until ok, or returns what as an error.
func (s *Service) Until(wait time.Duration, what string, ok func() (bool, error)) error {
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

// Load turns the service on, and starts it.
func (s *Service) Load() error {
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

// Kickstart starts a service that launchd has on already.
func (s *Service) Kickstart() error {
	_, err := s.control("kickstart", s.target())
	return err
}

// Unload turns the service off until the next login, and waits for its end.
func (s *Service) Unload() error {
	if on, _ := s.Look(); !on {
		return nil
	}
	// The call can fail while the end is in progress, so only the result counts.
	var failed error
	if s.Systemd {
		_, failed = s.control("stop", s.unit())
	} else {
		_, failed = s.control("bootout", s.target())
	}
	err := s.Until(s.Patience, s.StillOn, func() (bool, error) {
		on, _ := s.Look()
		return !on, nil
	})
	if err != nil {
		return errors.Join(failed, err)
	}
	return nil
}

// Replace ends the service, writes its file, and starts it.
func (s *Service) Replace(file []byte) error {
	if err := s.Unload(); err != nil {
		return err
	}
	// #nosec G301 -- this is the mode that the system gives the folder.
	if err := os.MkdirAll(filepath.Dir(s.File), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(s.File+".new", file, 0o600); err != nil {
		return err
	}
	if err := os.Rename(s.File+".new", s.File); err != nil {
		return err
	}
	return s.Load()
}

// Installed reports whether the service has its file.
func (s *Service) Installed() bool {
	_, err := os.Stat(s.File)
	return s.File != "" && err == nil
}

// Remove removes the file of a service that is off.
func (s *Service) Remove() error {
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
	return nil
}

// End asks a process to end, and waits until gone reports that its bridge did.
func (s *Service) End(pid int, gone func() (bool, error)) error {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return s.Until(s.Patience, "timeout: the bridge still runs", gone)
}

// Say prints a line.
func (s *Service) Say(format string, args ...any) { _, _ = fmt.Fprintf(s.Out, format+"\n", args...) }

// LogFault returns why the service cannot open its log, or nil. The service has
// no other place to say it. This makes no file.
func (s *Service) LogFault() error {
	if s.Log == "" {
		return nil
	}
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

// Tail returns the last lines of the log, or "". The log has no message text.
func (s *Service) Tail(n int) string {
	// #nosec G304 -- the path is the program's own.
	f, err := os.Open(s.Log)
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
