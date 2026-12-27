package main

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

func TestSetupNeedsATerminal(t *testing.T) {
	const secret = "kallisti_pat_not_a_real_token"
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no terminal":           {[]string{"-orca-bin", "/bin/echo"}, "needs a terminal"},
		"a relative program":    {[]string{"-orca-bin", "orca"}, "absolute path"},
		"a token as a word":     {[]string{secret}, "usage"},
		"a token as an option":  {[]string{"-token", secret}, "not defined"},
		"a token with a = sign": {[]string{"-token=" + secret}, "not defined"},
	} {
		// #nosec G204 -- this test binary.
		cmd := exec.Command(os.Args[0], append([]string{"setup", "-config", t.TempDir() + "/config.json"}, c.args...)...)
		cmd.Env = append(os.Environ(), "KALI_TEST_MAIN=1")
		cmd.Stdin = strings.NewReader("yes\nyes\nyes\n")
		// A new session has no terminal, also when the test has one.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), c.want) || strings.Contains(string(out), secret) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
}
