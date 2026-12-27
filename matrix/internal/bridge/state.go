package bridge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/cortexobscura/orca-bridges/core/statefile"
	"github.com/cortexobscura/orca-bridges/core/strict"
	"github.com/cortexobscura/orca-bridges/matrix/internal/matrix"
)

const stateFile = "state.json"

// state is state.json, the record of the bridge.
type state struct {
	Pairing *pairing `json:"pairing"` // nil before the first one
	// Leave has the rooms that the bot must leave, and the invites that it must
	// refuse. An invite is in it before the bot does anything with it, and until the
	// pairing is saved. So a kill leaves no room and no invite behind.
	Leave []string `json:"leave,omitempty"`
}

type pairing struct {
	matrix.Pairing
	// BotKey is the master key that the bot had. With another one, the bot has
	// not signed the owner, and the owner has not seen the bot.
	BotKey string    `json:"bot_key"`
	At     time.Time `json:"paired_at"`
}

func (f *Folder) loadState() (s state, err error) {
	b, found, err := statefile.Read(filepath.Join(f.dir, stateFile), stateFile)
	if err == nil && !found {
		return s, nil
	}
	if err == nil {
		err = strict.Decode(b, &s)
	}
	if p := s.Pairing; err == nil && p != nil && (p.Room == "" || p.Owner == "" || p.MasterKey == "" || p.BotKey == "") {
		err = errors.New("the pairing is not complete")
	}
	if err != nil {
		return state{}, fmt.Errorf("state.json: %w", err)
	}
	return s, nil
}

func (f *Folder) saveState(s state) error {
	return statefile.Writer{Sync: (*os.File).Sync, AllErrors: true}.Save(filepath.Join(f.dir, stateFile), s)
}

// mustLeave notes a room in the state.
func (s *state) mustLeave(room string) {
	if !slices.Contains(s.Leave, room) {
		s.Leave = append(slices.Clone(s.Leave), room)
	}
}

func (s *state) stays(room string) {
	s.Leave = slices.DeleteFunc(slices.Clone(s.Leave), func(r string) bool { return r == room })
}
