package orca

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// listLimit bounds a call that only lists things.
const listLimit = 30 * time.Second

// Bot is a bot of the Orca on this computer. Name is free text.
type Bot struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Paused bool   `json:"paused"`
}

// Workspace is a folder on this computer that Orca has as a workspace. Name is
// free text.
type Workspace struct {
	Path string `json:"path"`
	Name string `json:"displayName"`
	// Main is false for a further worktree of a repository, which can go away
	// when its work is done.
	Main bool `json:"isMainWorktree"`
}

// NotRunning reports whether err is Orca's own word that its app does not run.
func NotRunning(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == "runtime_unavailable"
}

// Bots lists the bots of this computer. Those of a paired server are left out,
// because "bot:" and an id does not reach them.
func (c *Client) Bots(ctx context.Context) ([]Bot, error) {
	ctx, cancel := context.WithTimeout(ctx, listLimit)
	defer cancel()
	raw, err := c.run(ctx, "bots", "", "bot", "list", "--json")
	if err != nil {
		return nil, err
	}
	return parseBots(raw)
}

func parseBots(raw []byte) ([]Bot, error) {
	var r struct {
		Bots *[]struct {
			Bot
			// Server is there only for a bot of a paired server.
			Server json.RawMessage `json:"server"`
		} `json:"bots"`
	}
	if err := parseResult(raw, &r); err != nil {
		return nil, err
	}
	if r.Bots == nil {
		return nil, errors.New("orca result has no bots field")
	}
	var bots []Bot
	for _, b := range *r.Bots {
		if ValidID(b.ID) && (len(b.Server) == 0 || string(b.Server) == "null") {
			bots = append(bots, b.Bot)
		}
	}
	return bots, nil
}

// Workspaces lists the workspaces of this computer, the main one of each
// repository first. more is true when Orca has others that it did not list.
func (c *Client) Workspaces(ctx context.Context) (_ []Workspace, more bool, _ error) {
	ctx, cancel := context.WithTimeout(ctx, listLimit)
	defer cancel()
	raw, err := c.run(ctx, "workspaces", "", "worktree", "list", "--limit", "1000", "--json")
	if err != nil {
		return nil, false, err
	}
	return parseWorkspaces(raw)
}

func parseWorkspaces(raw []byte) ([]Workspace, bool, error) {
	var r struct {
		Worktrees *[]struct {
			Workspace
			Host     string `json:"hostId"`
			Bare     bool   `json:"isBare"`
			Archived bool   `json:"isArchived"`
		} `json:"worktrees"`
		Truncated bool `json:"truncated"`
	}
	if err := parseResult(raw, &r); err != nil {
		return nil, false, err
	}
	if r.Worktrees == nil {
		return nil, false, errors.New("orca result has no worktrees field")
	}
	var list []Workspace
	for _, w := range *r.Worktrees {
		if (w.Host == "local" || w.Host == "") && !w.Bare && !w.Archived && filepath.IsAbs(w.Path) {
			list = append(list, w.Workspace)
		}
	}
	slices.SortStableFunc(list, func(a, b Workspace) int {
		if a.Main != b.Main {
			if a.Main {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Path, b.Path)
	})
	return list, r.Truncated, nil
}
