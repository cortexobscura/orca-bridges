package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/bridge"
	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

// fakeCore has messages by id.
type fakeCore struct {
	messages map[uint32]deltachat.Message
	errors   map[uint32]error
}

func (f fakeCore) Message(_ context.Context, _, id uint32) (deltachat.Message, error) {
	if err := f.errors[id]; err != nil {
		return deltachat.Message{}, err
	}
	m, ok := f.messages[id]
	if !ok {
		return m, &deltachat.RPCError{Code: -1, Message: "does not exist"}
	}
	return m, nil
}

func (f fakeCore) MessageIDs(_ context.Context, _, chat uint32) ([]uint32, error) {
	var ids []uint32
	for id, m := range f.messages {
		if m.ChatID == chat {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func message(chat, from uint32, text string) deltachat.Message {
	return deltachat.Message{ChatID: chat, FromID: from, Text: text, DownloadState: deltachat.DownloadDone}
}

func TestInbox(t *testing.T) {
	info, partial := message(111, 11, "info"), message(111, 11, "partial")
	info.IsInfo = true
	partial.DownloadState = "Available"
	f := fakeCore{errors: map[uint32]error{}, messages: map[uint32]deltachat.Message{
		5: message(111, 11, "before the pairing"),
		6: message(111, 11, "the code"),
		7: message(111, 11, "a"),
		8: message(111, deltachat.SelfID, "of the bot"),
		9: message(111, 12, "of another contact"),
		// 10 is in another chat, so it is not in the list.
		10: message(112, 11, "in another chat"),
		11: info,
		12: partial,
		13: message(111, 11, "b"),
		14: message(111, 11, "an error"),
	}}
	f.errors[14] = &deltachat.RPCError{Code: -1}
	in := inbox{bridge.Owner{Contact: 11, Chat: 111, Floor: 6}, map[uint32]bool{}}
	look := func(want ...string) {
		t.Helper()
		found, err := in.look(t.Context(), f, 1)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range found {
			got = append(got, m.Text)
		}
		if !slices.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	look("a", "b")
	look()
	partial.DownloadState = deltachat.DownloadDone
	f.messages[12] = partial
	delete(f.errors, 14)
	look("partial", "an error")
	look()
}

func TestEchoText(t *testing.T) {
	for want, m := range map[string]deltachat.Message{
		"echo: hi":                       {Text: "hi"},
		"echo: hi\n\nyou replied to: ho": {Text: "hi", Quote: &deltachat.Quote{Text: "ho"}},
		"echo: no text, only Image":      {ViewType: "Image"},
		"echo: " + strings.Repeat("é", maxEcho-6) + " [cut]": {Text: strings.Repeat("é", maxEcho)},
	} {
		if got := echoText(m); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
