package orca

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Error is a failure the CLI reported. Only the code is printed: a message can
// repeat what was sent.
type Error struct {
	Code string
	// Unsent is true when Orca says that the request had no effect.
	Unsent bool
}

func (e *Error) Error() string {
	code := strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, e.Code)
	return "orca refused: " + code[:min(len(code), 100)]
}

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

// ErrClosed says that the mailbox terminal exists no more.
var ErrClosed = errors.New("the mailbox terminal is closed")

// Gone reports whether err proves that a terminal is closed or unknown. Any
// other failure, such as an Orca that does not run, proves nothing.
func Gone(err error) bool {
	var e *Error
	return errors.Is(err, ErrClosed) || errors.As(err, &e) &&
		slices.Contains([]string{"terminal_handle_stale", "terminal_not_found", "stable_pane_required"}, e.Code)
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

// noticeOf returns the id of the question that a notice is about. A notice is
// Orca's own word that the bot's turn ended with no mailed answer.
func noticeOf(m Message) string {
	var p struct {
		Notice string `json:"botRequestNotice"`
	}
	if json.Unmarshal([]byte(m.Payload), &p) != nil {
		return ""
	}
	return p.Notice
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

var messageID = regexp.MustCompile(`^msg_[0-9A-Za-z_-]+$`)

// parseSent reads the receipt of a question for the chat asked, which can be
// NewChat. Orca addresses a chat that belongs to a run as "run:<id>", so for a
// known chat only another chat's address is an error. A message id proves that
// the question was accepted, and an answer still has to come from that chat.
func parseSent(raw []byte, asked string) (Sent, error) {
	var r struct {
		Message struct {
			ID string `json:"id"`
			To any    `json:"to_handle"`
		} `json:"message"`
	}
	if err := parseResult(raw, &r); err != nil {
		return Sent{}, err
	}
	if !messageID.MatchString(r.Message.ID) {
		return Sent{}, errors.New("orca did not return a message id")
	}
	to, _ := r.Message.To.(string)
	chat, isChat := strings.CutPrefix(to, session)
	switch {
	case asked == NewChat && (!isChat || !ValidID(chat)):
		return Sent{}, errors.New("orca did not return the id of the new chat")
	case asked == NewChat:
		return Sent{ID: r.Message.ID, Chat: chat}, nil
	case isChat && chat != asked:
		return Sent{}, errors.New("orca sent the question to another chat")
	}
	return Sent{ID: r.Message.ID, Chat: asked}, nil
}

func parseTerminal(raw []byte) error {
	var r struct {
		Terminal *struct {
			Connected bool `json:"connected"`
			Orphaned  bool `json:"orphaned"`
		} `json:"terminal"`
	}
	if err := parseResult(raw, &r); err != nil {
		return err
	}
	// An answer of another shape is no proof of an end.
	if r.Terminal == nil {
		return errors.New("orca did not describe the terminal")
	}
	if !r.Terminal.Connected || r.Terminal.Orphaned {
		return ErrClosed
	}
	return nil
}

func parseCreated(raw []byte) (string, error) {
	var r struct {
		Terminal struct {
			Handle string `json:"handle"`
		} `json:"terminal"`
	}
	if err := parseResult(raw, &r); err != nil {
		return "", err
	}
	if !ValidTerminal(r.Terminal.Handle) {
		return "", errors.New("orca did not return a terminal handle")
	}
	return r.Terminal.Handle, nil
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
//
// Orca marks an answer to a bot request in its payload, and so must the answer
// here. When an answer follows a notice, Orca clears the payload of the notice,
// and a later look at old mail shows it with nothing that says what it is.
func AnswerFor(m Message, question, chat string) bool {
	var p struct {
		Request string          `json:"requestId"`
		Answer  json.RawMessage `json:"botAnswer"`
	}
	return fromChat(m, question, chat) && json.Unmarshal([]byte(m.Payload), &p) == nil &&
		p.Request == question && len(p.Answer) > 0 && string(p.Answer) != "null"
}

func fromChat(m Message, question, chat string) bool {
	return question != "" && chat != "" && m.ThreadID == question && m.ID != question &&
		m.From == session+chat
}

// NoticeFor reports whether m is Orca's notice that the turn for this question
// ended with no mailed answer. Orca sends it from the address the question had,
// which is a run when the chat belongs to one. That does not prove who wrote
// it, and Orca can send it while the bot still works on the question. So a
// notice only starts a look at the chat, and its text is never used.
// Mail from the chat that says nothing about itself is handled the same way: it
// is a notice that Orca cleared, or an answer that Orca did not mark.
func NoticeFor(m Message, question, chat string) bool {
	if noticeOf(m) == "" {
		return fromChat(m, question, chat) && !AnswerFor(m, question, chat)
	}
	return question != "" && chat != "" && m.ThreadID == question && m.ID != question &&
		noticeOf(m) == question && (m.From == session+chat || strings.HasPrefix(m.From, "run:"))
}

// These are the words of Orca 1.4.323 in a notice about a turn that failed, with
// or without a reason. A turn that stopped at a usage limit, and that Orca
// continues by itself, has the same start and another end.
var (
	failedForGood = regexp.MustCompile(`(?s)'s turn failed(?: with an error\.|: .*) It ended without answering your question\b`)
	// The name of the bot comes before it.
	failedStart = regexp.MustCompile(`^[^\n]*'s turn failed(?: with an error\.|: )`)
)

// TurnFailed reports whether a notice says that the turn failed for good, and
// did not only end. A turn that stopped at a usage limit does not count. Nothing
// but the text of the notice has this. A notice that Orca cleared has an answer,
// so it never counts.
func TurnFailed(m Message) bool { return noticeOf(m) != "" && failedForGood.MatchString(m.Body) }

// TurnFailedOrPaused is TurnFailed that is also true for a turn that stopped at
// a usage limit. It looks only at how the text of the notice starts.
func TurnFailedOrPaused(m Message) bool { return noticeOf(m) != "" && failedStart.MatchString(m.Body) }

const noReply = "NO_REPLY"

// Entry is one line of a chat transcript.
type Entry struct {
	Kind string `json:"kind"`
	Role string `json:"role"`
	Text string `json:"text"`
	// Pending is true for an approval or a question that waits for a person.
	Pending bool `json:"pending"`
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

// Turn is what a chat says about a question.
type Turn struct {
	// Text is the last thing the bot said in the turn of the question, or "".
	Text string
	// Found is true when the entries that Orca gave have the question. It gives
	// 100 at most, and each tool call is one, so a long turn pushes it out.
	Found bool
	// Done is true when the chat has the question and its newest turn ended
	// well. Working is true while a turn runs or waits for a person. Orca gives a
	// state only when it knows one, so both can be false: after a failed turn,
	// for example.
	Done, Working bool
}

// parseTurn reads the state of the newest turn and the answer to a question.
func parseTurn(raw []byte, question string) (Turn, error) {
	entries, err := parseTranscript(raw)
	if err != nil {
		return Turn{}, err
	}
	var r struct {
		State string `json:"state"`
	}
	if err = parseResult(raw, &r); err != nil {
		return Turn{}, err
	}
	asked := slices.ContainsFunc(entries, func(e Entry) bool { return asks(e, question) })
	// No text is no error here: the caller sees that the turn ended.
	text, _ := TranscriptAnswer(entries, question)
	// Orca gives no state while an approval is open.
	waits := slices.ContainsFunc(entries, func(e Entry) bool { return e.Pending })
	return Turn{Text: text, Found: asked, Done: asked && r.State == "done", Working: r.State == "working" || waits}, nil
}

// asks reports whether an entry is the delivery of a question.
func asks(e Entry, question string) bool {
	at := strings.LastIndex(e.Text, "\n[Reply: ")
	return question != "" && e.Kind == "message" && e.Role == "user" && at >= 0 &&
		strings.HasPrefix(e.Text[at:], "\n[Reply: orca orchestration reply --id "+question+" ")
}

// TranscriptAnswer returns the last thing the bot said in the turn that the
// question started. Orca ends a delivered question with its reply command; the
// id is looked for only there, because the text before it is not trusted.
func TranscriptAnswer(entries []Entry, question string) (string, error) {
	answer, inTurn := "", false
	for _, e := range entries {
		if e.Kind != "message" {
			continue
		}
		switch e.Role {
		case "user":
			inTurn = asks(e, question)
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
