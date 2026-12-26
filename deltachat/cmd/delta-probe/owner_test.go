package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/kali-delta/internal/deltachat"
)

// fakeCore has messages by id. The 1:1 chat of a contact is its id plus 100.
type fakeCore struct {
	messages map[uint32]deltachat.Message
	errors   map[uint32]error
	key      string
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

func (f fakeCore) Chat(_ context.Context, _, contact uint32) (uint32, error) {
	return contact + 100, nil
}

func (f fakeCore) Fingerprints(_ context.Context, _, _ uint32) ([2]string, error) {
	return [2]string{"bot", f.key}, nil
}

func message(chat, from uint32, text string) deltachat.Message {
	return deltachat.Message{ChatID: chat, FromID: from, Text: text, DownloadState: deltachat.DownloadDone}
}

func TestPair(t *testing.T) {
	const code = "ABCD2345"
	info := message(111, 11, code)
	info.IsInfo = true
	f := fakeCore{key: "key", messages: map[uint32]deltachat.Message{
		1: message(112, 12, "I am the owner"),
		2: message(112, 12, "ABCD2346"),
		3: message(50, 12, code), // in a group
		4: info,
		6: message(111, 11, " abcd2345\n"),
		7: message(112, 12, code), // too late
	}}
	events := make(chan deltachat.Event, 10)
	events <- deltachat.Event{Kind: deltachat.IncomingReaction, MsgID: 6}
	for id := range uint32(7) { // 5 was deleted
		events <- deltachat.Event{Kind: deltachat.IncomingMsg, MsgID: id + 1}
	}
	got, err := pair(t.Context(), f, 1, code, events)
	want := owner{contact: 11, chat: 111, floor: 6, prints: [2]string{"bot", "key"}}
	if err != nil || got != want {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}

	if err := got.check(t.Context(), f, 1); err != nil {
		t.Error(err)
	}
	f.key = "another key"
	if err := got.check(t.Context(), f, 1); err == nil {
		t.Error("another key was accepted")
	}
}

func TestPairEnds(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	events := make(chan deltachat.Event)
	if _, err := pair(ctx, fakeCore{}, 1, "x", events); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
	close(events)
	if _, err := pair(t.Context(), fakeCore{}, 1, "x", events); err == nil {
		t.Error("the end of core was not noticed")
	}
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
	in := inbox{owner{contact: 11, chat: 111, floor: 6}, map[uint32]bool{}}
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
