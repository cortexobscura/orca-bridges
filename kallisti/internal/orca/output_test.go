package orca

import (
	"context"
	"strings"
	"testing"
)

func TestOutputLimit(t *testing.T) {
	const answer = `{"ok":true,"result":{"messages":[]}}`
	for name, c := range map[string]struct {
		size int
		ok   bool
	}{
		"at the limit":   {maxOutput, true},
		"over the limit": {maxOutput + 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := fakeOrca(t, answer+strings.Repeat(" ", c.size-len(answer)))
			_, err := client.All(context.Background(), "term_1")
			if c.ok && err != nil {
				t.Errorf("refused: %v", err)
			}
			if !c.ok && (err == nil || !strings.Contains(err.Error(), "exceeds limit")) {
				t.Errorf("got %v", err)
			}
		})
	}
}
