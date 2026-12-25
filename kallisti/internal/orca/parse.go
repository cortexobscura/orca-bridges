package orca

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Error is a failure the CLI reported. Only the code is printed: a message can
// repeat what was sent.
type Error struct {
	Code string
	// Unsent is true when Orca says that the request had no effect.
	Unsent bool
}

func (e *Error) Error() string { return "orca refused: " + e.Code }

// NotSent reports whether a failed Send surely did not reach the bot. Any
// failure that does not prove this counts as uncertain.
func NotSent(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Unsent || e.Code == "invalid_argument")
}

type envelope struct {
	OK     *bool           `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code string `json:"code"`
		Data struct {
			RequestSent    *bool `json:"requestSent"`
			EffectsApplied *bool `json:"effectsApplied"`
		} `json:"data"`
	} `json:"error"`
}

func parseResult(raw []byte, into any) error {
	var e envelope
	if json.Unmarshal(raw, &e) != nil || e.OK == nil {
		return errors.New("orca output is not a result")
	}
	if !*e.OK {
		if e.Error == nil || e.Error.Code == "" {
			return &Error{Code: "unknown"}
		}
		said := func(b *bool) bool { return b != nil && !*b }
		return &Error{Code: e.Error.Code, Unsent: said(e.Error.Data.RequestSent) || said(e.Error.Data.EffectsApplied)}
	}
	if len(e.Result) == 0 || json.Unmarshal(e.Result, into) != nil {
		return errors.New("orca result has an unexpected shape")
	}
	return nil
}

// Message is one mailbox row as `check --json --full` prints it.
type Message struct {
	ID       string `json:"id"`
	From     string `json:"from_handle"`
	Type     string `json:"type"`
	Subject  string `json:"subject"`
	Body     string `json:"body"`
	ThreadID string `json:"thread_id"`
	Payload  string `json:"payload"`
}

// EndedWithoutReply reports whether m is Orca's own notice that the bot's turn
// ended with no mailed answer. It has the thread id and the sender of a real
// answer; only the payload tells them apart.
func EndedWithoutReply(m Message) bool {
	var p struct {
		Notice string `json:"botRequestNotice"`
	}
	return json.Unmarshal([]byte(m.Payload), &p) == nil && p.Notice != ""
}

func parseMessages(raw []byte) ([]Message, error) {
	var r struct {
		Messages *[]Message `json:"messages"`
	}
	if err := parseResult(raw, &r); err != nil {
		return nil, err
	}
	if r.Messages == nil {
		return nil, errors.New("orca result has no messages field")
	}
	return *r.Messages, nil
}

// Sent is a question Orca accepted, and the chat it went to.
type Sent struct{ ID, Chat string }

const session = "orca_session_id:"

func parseSent(raw []byte) (Sent, error) {
	var r struct {
		Message struct {
			ID string `json:"id"`
			To string `json:"to_handle"`
		} `json:"message"`
	}
	if err := parseResult(raw, &r); err != nil {
		return Sent{}, err
	}
	chat, ok := strings.CutPrefix(r.Message.To, session)
	if r.Message.ID == "" || !ok || !ValidID(chat) {
		return Sent{}, errors.New("orca did not return a message id and chat")
	}
	return Sent{ID: r.Message.ID, Chat: chat}, nil
}

func parseTerminal(raw []byte) error {
	var r struct {
		Terminal struct {
			Connected bool `json:"connected"`
			Orphaned  bool `json:"orphaned"`
		} `json:"terminal"`
	}
	if err := parseResult(raw, &r); err != nil {
		return err
	}
	if !r.Terminal.Connected || r.Terminal.Orphaned {
		return errors.New("the mailbox terminal is closed")
	}
	return nil
}

// Chat is one chat of a bot.
type Chat struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Home   bool   `json:"home"`
	Closed bool   `json:"closed"`
}

func parseChats(raw []byte) ([]Chat, error) {
	var r struct {
		Chats *[]Chat `json:"chats"`
	}
	if err := parseResult(raw, &r); err != nil {
		return nil, err
	}
	if r.Chats == nil {
		return nil, errors.New("orca result has no chats field")
	}
	return *r.Chats, nil
}

var uuid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// NewChat asks Send to start a chat.
const NewChat = "new"

// ValidID reports whether s has the form of a bot or chat id.
func ValidID(s string) bool { return uuid.MatchString(s) }

// ValidTerminal reports whether s has the form of a terminal handle.
func ValidTerminal(s string) bool {
	return ValidID(strings.TrimPrefix(s, "term_")) && strings.HasPrefix(s, "term_")
}

// CheckChat refuses anything but a new chat or a known, open chat that is not
// the bot's Home Chat.
func CheckChat(id string, chats []Chat) error {
	if id == NewChat {
		return nil
	}
	if !ValidID(id) {
		return errors.New("chat must be new or a chat id")
	}
	for _, c := range chats {
		if c.ID != id {
			continue
		}
		if c.Home {
			return errors.New("refusing the bot's home chat")
		}
		if c.Closed {
			return errors.New("chat is closed")
		}
		return nil
	}
	return fmt.Errorf("chat %s is not one of this bot's chats", id)
}

// AnswerFor reports whether m answers the question with this id and comes from
// the chat the question went to. Other mail is never an answer.
func AnswerFor(m Message, question, chat string) bool {
	return question != "" && chat != "" && m.ThreadID == question && m.ID != question &&
		m.From == session+chat
}

const noReply = "NO_REPLY"

// Entry is one line of a chat transcript.
type Entry struct {
	Kind string `json:"kind"`
	Role string `json:"role"`
	Text string `json:"text"`
}

func parseTranscript(raw []byte) ([]Entry, error) {
	var r struct {
		Entries *[]Entry `json:"entries"`
	}
	if err := parseResult(raw, &r); err != nil {
		return nil, err
	}
	if r.Entries == nil {
		return nil, errors.New("orca result has no entries field")
	}
	return *r.Entries, nil
}

// TranscriptAnswer returns the last thing the bot said in the turn that the
// question started. Orca ends a delivered question with its reply command; the
// id is looked for only there, because the text before it is not trusted.
func TranscriptAnswer(entries []Entry, question string) (string, error) {
	marker := "\n[Reply: orca orchestration reply --id " + question + " "
	answer, inTurn := "", false
	for _, e := range entries {
		if e.Kind != "message" {
			continue
		}
		switch e.Role {
		case "user":
			at := strings.LastIndex(e.Text, "\n[Reply: ")
			inTurn = question != "" && at >= 0 && strings.HasPrefix(e.Text[at:], marker)
		case "assistant":
			// The bot closes a turn it has nothing to add to with noReply.
			if t := strings.TrimSpace(e.Text); inTurn && t != "" && t != noReply {
				answer = e.Text
			}
		}
	}
	if answer == "" {
		return "", errors.New("no answer in the transcript")
	}
	return answer, nil
}
