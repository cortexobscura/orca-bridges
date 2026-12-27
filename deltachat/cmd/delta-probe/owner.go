package main

import (
	"context"
	"errors"
	"slices"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/bridge"
	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

// reader is the part of the client that reading needs.
type reader interface {
	Message(ctx context.Context, account, id uint32) (deltachat.Message, error)
	MessageIDs(ctx context.Context, account, chat uint32) ([]uint32, error)
}

// inbox finds the new messages of the owner. The list of the chat is the
// source of truth, not the events.
type inbox struct {
	bridge.Owner
	handled map[uint32]bool
}

type incoming struct {
	id uint32
	deltachat.Message
}

// look returns each message of the owner one time, in the order of the ids.
func (b *inbox) look(ctx context.Context, c reader, account uint32) ([]incoming, error) {
	ids, err := c.MessageIDs(ctx, account, b.Chat)
	if err != nil {
		return nil, err
	}
	slices.Sort(ids)
	var found []incoming
	for _, id := range ids {
		if id <= b.Floor || b.handled[id] {
			continue
		}
		m, err := c.Message(ctx, account, id)
		if _, ok := errors.AsType[*deltachat.RPCError](err); ok {
			continue // tried again at the next look, if it is still in the list
		}
		if err != nil {
			return found, err
		}
		if m.DownloadState != deltachat.DownloadDone {
			continue
		}
		b.handled[id] = true
		if m.FromID == b.Contact && m.ChatID == b.Chat && !m.IsInfo {
			found = append(found, incoming{id, m})
		}
	}
	return found, nil
}
