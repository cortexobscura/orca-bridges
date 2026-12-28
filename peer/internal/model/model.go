// Package model runs a model with no tools for a job. There are two ways: a model on
// a computer of the owner, and Claude Code with an API key that is only for this
// program. The normal login of Claude Code is never used, because Claude Code puts the
// email address of the account into each request.
package model

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/peer/internal/job"
	"github.com/cortexobscura/orca-bridges/peer/internal/message"
)

const (
	configFile = "model.json"
	deadline   = 4 * time.Minute
	maxReply   = 1 << 20
)

// What the peer reads. The reason is only in the log.
var (
	errTool = message.Refusal{Status: message.Failed, Text: "the model run was refused, because it was not free of tools"}
	errRun  = message.Refusal{Status: message.Failed, Text: "the model gave no answer"}
)

// errNotFree is the first sign of a tool in what a model or its program says.
var errNotFree = errors.New("a tool or an mcp server is there")

// config is model.json. There is no codex: it keeps tools when all its features are
// off, and its output does not list them, see deltachat/docs/peer.md.
type config struct {
	Kind string `json:"kind"` // local or claude
	Name string `json:"name"` // the name of the model
	// Address is where a local model takes chat completions.
	Address string `json:"address,omitempty"`
	// Program is the path of Claude Code, and KeyFile has the API key.
	Program string `json:"program,omitempty"`
	KeyFile string `json:"key_file,omitempty"`
}

// Load reads model.json in the folder of the bridge. With no file there is no model,
// and no error.
func Load(dir string, log *slog.Logger) (job.Model, error) {
	raw, err := strict.ReadFile(filepath.Join(dir, configFile), configFile, 64<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var c config
	if err == nil {
		err = strict.Decode(raw, &c)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", configFile, err)
	}
	wrong := func(text string) (job.Model, error) { return nil, errors.New(configFile + ": " + text) }
	// A name that begins with a hyphen would be a switch of the program.
	if c.Name == "" || strings.HasPrefix(c.Name, "-") {
		return wrong(`"name" must be the name of a model`)
	}
	switch c.Kind {
	case "local":
		u, err := url.Parse(c.Address)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil {
			return wrong(`"address" must be the http address of the chat completions, with no login in it`)
		}
		if c.Program+c.KeyFile != "" {
			return wrong(`a local model has no "program" and no "key_file"`)
		}
		return local{name: c.Name, address: c.Address, log: log}, nil
	case "claude":
		if !filepath.IsAbs(c.Program) || !filepath.IsAbs(c.KeyFile) || c.Address != "" {
			return wrong(`claude needs "program" and "key_file" as absolute paths, and no "address"`)
		}
		if _, err := readKey(c.KeyFile); err != nil {
			return nil, err
		}
		return claude{name: c.Name, program: c.Program, keyFile: c.KeyFile, dir: dir, log: log}, nil
	}
	return wrong(`"kind" must be local or claude`)
}
