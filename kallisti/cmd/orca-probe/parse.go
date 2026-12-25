package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// orcaError is a failure the CLI reported. Only the code is printed: a message
// can repeat what was sent.
type orcaError struct{ Code string }

func (e *orcaError) Error() string { return "orca refused: " + e.Code }

type envelope struct {
	OK     *bool           `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code string `json:"code"`
	} `json:"error"`
}

func parseResult(raw []byte, into any) error {
	var e envelope
	if json.Unmarshal(raw, &e) != nil || e.OK == nil {
		return errors.New("orca output is not a result")
	}
	if !*e.OK {
		if e.Error == nil || e.Error.Code == "" {
			return &orcaError{Code: "unknown"}
		}
		return &orcaError{Code: e.Error.Code}
	}
	if len(e.Result) == 0 || json.Unmarshal(e.Result, into) != nil {
		return errors.New("orca result has an unexpected shape")
	}
	return nil
}

// message is one mailbox row as `check --json --full` prints it.
type message struct {
	ID       string `json:"id"`
	From     string `json:"from_handle"`
	Type     string `json:"type"`
	Subject  string `json:"subject"`
	Body     string `json:"body"`
	ThreadID string `json:"thread_id"`
	Payload  string `json:"payload"`
}

// endedWithoutReply reports whether m is Orca's own notice that the bot's turn
// ended with no mailed answer. It has the thread id and the sender of a real
// answer; only the payload tells them apart.
func endedWithoutReply(m message) bool {
	var p struct {
		Notice string `json:"botRequestNotice"`
	}
	return json.Unmarshal([]byte(m.Payload), &p) == nil && p.Notice != ""
}

func parseMessages(raw []byte) ([]message, error) {
	var r struct {
		Messages *[]message `json:"messages"`
	}
	if err := parseResult(raw, &r); err != nil {
		return nil, err
	}
	if r.Messages == nil {
		return nil, errors.New("orca result has no messages field")
	}
	return *r.Messages, nil
}

func parseSent(raw []byte) (string, error) {
	var r struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if err := parseResult(raw, &r); err != nil {
		return "", err
	}
	if r.Message.ID == "" {
		return "", errors.New("orca did not return a message id")
	}
	return r.Message.ID, nil
}

type chat struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Home   bool   `json:"home"`
	Closed bool   `json:"closed"`
}

func parseChats(raw []byte) ([]chat, error) {
	var r struct {
		Chats *[]chat `json:"chats"`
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

// checkChat refuses anything but a new chat or a known, open chat that is not
// the bot's Home Chat.
func checkChat(id string, chats []chat) error {
	if id == "new" {
		return nil
	}
	if !uuid.MatchString(id) {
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

// newChat returns the one chat that is in after and not in before.
func newChat(before, after []chat) (string, error) {
	known := map[string]bool{}
	for _, c := range before {
		known[c.ID] = true
	}
	found := ""
	for _, c := range after {
		if known[c.ID] || c.Home {
			continue
		}
		if found != "" {
			return "", errors.New("more than one new chat")
		}
		found = c.ID
	}
	if found == "" {
		return "", errors.New("no new chat")
	}
	return found, nil
}

// answerFor reports whether m answers the question with this id and comes from
// the chat the question went to. Other mail is never an answer.
func answerFor(m message, question, chat string) bool {
	return question != "" && chat != "" && m.ThreadID == question && m.ID != question &&
		m.From == "orca_session_id:"+chat
}

const noReply = "NO_REPLY"

type entry struct {
	Kind string `json:"kind"`
	Role string `json:"role"`
	Text string `json:"text"`
}

func parseTranscript(raw []byte) ([]entry, error) {
	var r struct {
		Entries *[]entry `json:"entries"`
	}
	if err := parseResult(raw, &r); err != nil {
		return nil, err
	}
	if r.Entries == nil {
		return nil, errors.New("orca result has no entries field")
	}
	return *r.Entries, nil
}

// transcriptAnswer returns the last thing the bot said in the turn that the
// question started. Orca ends a delivered question with its reply command; the
// id is looked for only there, because the text before it is not trusted.
func transcriptAnswer(entries []entry, question string) (string, error) {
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
