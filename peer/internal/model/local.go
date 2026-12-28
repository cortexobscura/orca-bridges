package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
)

// local asks a model on a computer of the owner. The request has no tools field.
type local struct {
	name, address string
	log           *slog.Logger
}

func (l local) Run(ctx context.Context, system, input string) (string, error) {
	text, err := l.ask(ctx, system, input)
	if err == nil {
		return text, nil
	}
	l.log.Warn("the model run was refused", "why", err)
	if errors.Is(err, errNotFree) {
		return "", errTool
	}
	return "", errRun
}

func (l local) ask(ctx context.Context, system, input string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	type turn struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	body, err := json.Marshal(struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []turn `json:"messages"`
	}{l.name, false, []turn{{"system", system}, {"user", input}}})
	if err != nil {
		return "", err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, l.address, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "orca-peer")
	// The diff goes to this address only: there is no proxy and no redirect.
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(r) // #nosec G704 -- the owner names the address
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the server of the model answered %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxReply {
		return "", errors.New("the reply is too large")
	}
	return readCompletion(raw)
}

// callInText finds a tool call that a server left in the text, because it does not
// know the form of its model. A review that quotes such a form is refused too.
var callInText = regexp.MustCompile(`(?i)<\|?/?(tool_call|tool_use|function_call|function=|python_tag|invoke\b)|\[TOOL_CALLS\]|<\x{FF5C}tool`)

func readCompletion(raw []byte) (string, error) {
	var reply struct {
		Choices []struct {
			Finish  string `json:"finish_reason"`
			Message struct {
				Content  string          `json:"content"`
				Calls    json.RawMessage `json:"tool_calls"`
				Function json.RawMessage `json:"function_call"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return "", err
	}
	if len(reply.Choices) != 1 {
		return "", errors.New("not one choice")
	}
	c := reply.Choices[0]
	empty := func(v json.RawMessage) bool { return v == nil || string(v) == "null" || string(v) == "[]" }
	if !empty(c.Message.Calls) || !empty(c.Message.Function) || c.Finish == "tool_calls" || c.Finish == "function_call" ||
		callInText.MatchString(c.Message.Content) {
		return "", errNotFree
	}
	if c.Finish != "stop" && c.Finish != "length" || strings.TrimSpace(c.Message.Content) == "" {
		return "", errors.New("no text")
	}
	return c.Message.Content, nil
}
