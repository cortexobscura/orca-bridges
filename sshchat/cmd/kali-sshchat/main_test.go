package main

import (
	"io"
	"strings"
	"testing"
)

func TestRunRefuses(t *testing.T) {
	for name, args := range map[string][]string{
		"no config":       {},
		"extra words":     {"-config", "/nonexistent", "now"},
		"no such file":    {"-config", "/nonexistent"},
		"the example":     {"-config", "../../config.example.json", "-check-config"},
		"no such command": {"setup"},
		"no log":          {"service", "-config", "/nonexistent"},
		"a log":           {"stop", "-log", "/nonexistent", "-config", "/nonexistent"},
	} {
		if err := run(args, io.Discard); err == nil || strings.Contains(err.Error(), "configuration ok") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}
