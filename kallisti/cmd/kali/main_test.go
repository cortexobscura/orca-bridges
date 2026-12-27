package main

import (
	"strings"
	"testing"
)

func TestRunRefuses(t *testing.T) {
	for name, args := range map[string][]string{
		"no config":    {},
		"extra words":  {"-config", "/nonexistent", "now"},
		"no such file": {"-config", "/nonexistent"},
		"the example":  {"-config", "../../config.example.json", "-check-config"},
	} {
		if err := run(args); err == nil || strings.Contains(err.Error(), "configuration ok") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}
