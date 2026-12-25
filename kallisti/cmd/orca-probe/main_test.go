package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

const (
	testBot  = "00000000-0000-4000-8000-000000000001"
	testTerm = "term_00000000-0000-4000-8000-000000000005"
)

func TestEnvelopeKeepsChatTextOnOneLine(t *testing.T) {
	got := envelopeText(7, 9, hostile)
	if strings.Count(got, "\n") != 1 || !strings.HasSuffix(got, "\n") {
		t.Fatalf("chat text starts a line: %q", got)
	}
	var back struct {
		UserID uint32 `json:"verified_user_id"`
		Text   string `json:"text"`
	}
	if err := json.Unmarshal([]byte(got), &back); err != nil || back.Text != hostile || back.UserID != 7 {
		t.Fatalf("got %+v, %v", back, err)
	}
}

func TestRunRefusesUnsafeTargets(t *testing.T) {
	for name, args := range map[string][]string{
		"no bot":         {"-terminal", testTerm, "-chat", "new"},
		"bot name":       {"-bot", "kali", "-terminal", testTerm, "-chat", "new"},
		"no terminal":    {"-bot", testBot, "-chat", "new"},
		"busy in new":    {"-bot", testBot, "-terminal", testTerm, "-chat", "new", "-scenario", "busy"},
		"bad scenario":   {"-bot", testBot, "-terminal", testTerm, "-chat", "new", "-scenario", "x"},
		"no such client": {"-bot", testBot, "-terminal", testTerm, "-chat", "new", "-orca", "/nonexistent"},
	} {
		if err := run(context.Background(), args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
