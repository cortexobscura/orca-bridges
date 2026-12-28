package deltachat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Values of core that the bridge compares with.
const (
	SelfID = 1 // the contact id of the account itself
	// InfoID is the sender of the notes that core itself writes. No person can have it:
	// core gives them the ids from 10 on.
	InfoID = 2

	StateFresh     = 10 // it came in, and no timer of it runs
	StatePending   = 20 // core has the message, the relay does not
	StateFailed    = 24 // core gave up
	StateDelivered = 26 // the relay has it. 28 is read by the other person

	DownloadDone = "Done"

	ViewCall = "Call" // the view type of a call. Its text is one of core

	MemberAdded = "MemberAddedToGroup" // the kind of a note about a new member
)

// ErrAnswer says that core works, and that its answer to this one call does not have
// what the client needs, or is over MaxLine.
var ErrAnswer = errors.New("the answer of core cannot be used")

// Message has only the fields that the bridge uses.
type Message struct {
	ChatID        uint32 `json:"chatId"`
	FromID        uint32 `json:"fromId"`
	Text          string `json:"text"`
	ViewType      string `json:"viewType"`
	IsInfo        bool   `json:"isInfo"`
	IsForwarded   bool   `json:"isForwarded"`
	IsEdited      bool   `json:"isEdited"`
	DownloadState string `json:"downloadState"`
	Timestamp     int64  `json:"timestamp"`
	State         uint32 `json:"state"`
	Quote         *Quote `json:"quote"`
	// Kind says what an info message is about, and About names the contact of it, or
	// is 0. For a new member, FromID added About.
	Kind  string `json:"systemMessageType"`
	About uint32 `json:"infoContactId"`
}

// Quote is the message that a reply answers.
type Quote struct {
	Text string `json:"text"`
}

// Event is one of the few events that the bridge uses. The other fields are for
// a message or a reaction.
type Event struct {
	Kind      string `json:"kind"`
	ChatID    uint32 `json:"chatId"`
	MsgID     uint32 `json:"msgId"`
	ContactID uint32 `json:"contactId"` // of a reaction only
	Reaction  string `json:"reaction"`  // IncomingReaction only
}

// The kinds of Event.
const (
	IncomingMsg      = "IncomingMsg"
	IncomingReaction = "IncomingReaction"
	// ReactionsChanged comes for each change of a reaction, before the
	// IncomingReaction of a new one. When a reaction is taken back, it is the
	// only event.
	ReactionsChanged = "ReactionsChanged"
	// ImapInboxIdle comes when core has read the inbox and waits for more. Before
	// the first one, a new account loses the mail that arrives: at its first
	// connection core starts at the end of the inbox. So a new account must not
	// show an invite link before it, or the handshake can stop for good.
	ImapInboxIdle = "ImapInboxIdle"
	// ChatModified comes for a change of the members, the name and more, also when its
	// note was deleted. It is lost when nobody listens.
	ChatModified = "ChatModified"
)

var eventFields = map[string][]string{
	IncomingMsg:      {"chatId", "msgId"},
	IncomingReaction: {"chatId", "msgId", "contactId", "reaction"},
	ReactionsChanged: {"chatId", "msgId", "contactId"},
	ImapInboxIdle:    {},
	ChatModified:     {"chatId"},
}

// decode reads a value of core. A required field that is missing or null is an
// error, because Go would read it as a zero value.
func decode(raw json.RawMessage, into any, required ...string) error {
	if string(raw) == "null" {
		return fmt.Errorf("got null and not a value")
	}
	if len(required) > 0 {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
		}
		for _, name := range required {
			if v, ok := fields[name]; !ok || string(v) == "null" {
				return fmt.Errorf("the field %q is missing", name)
			}
		}
	}
	return json.Unmarshal(raw, into)
}

// get makes a call that must answer with a value.
func get[T any](ctx context.Context, c *Client, method string, params ...any) (T, error) {
	var v T
	raw, err := c.call(ctx, c.callDeadline, method, params...)
	if err != nil {
		return v, err
	}
	if err := decode(raw, &v); err != nil {
		return v, fmt.Errorf("%s: %w", method, err)
	}
	return v, nil
}

// do makes a call whose answer has no meaning.
func (c *Client) do(ctx context.Context, method string, params ...any) error {
	_, err := c.call(ctx, c.callDeadline, method, params...)
	return err
}

// AccountIDs lists the accounts of the folder.
func (c *Client) AccountIDs(ctx context.Context) ([]uint32, error) {
	return get[[]uint32](ctx, c, "get_all_account_ids")
}

// AddAccount makes an empty account.
func (c *Client) AddAccount(ctx context.Context) (uint32, error) {
	return get[uint32](ctx, c, "add_account")
}

// IsConfigured tells if the account has an address on a relay.
func (c *Client) IsConfigured(ctx context.Context, account uint32) (bool, error) {
	return get[bool](ctx, c, "is_configured", account)
}

// SetConfig sets one config key.
func (c *Client) SetConfig(ctx context.Context, account uint32, key, value string) error {
	return c.do(ctx, "set_config", account, key, value)
}

// UnsetConfig takes the value of a config key away.
func (c *Client) UnsetConfig(ctx context.Context, account uint32, key string) error {
	return c.do(ctx, "set_config", account, key, nil)
}

// Config reads one config key. It is "" when the key has no value. The
// selfavatar is the path of the copy that core made.
func (c *Client) Config(ctx context.Context, account uint32, key string) (string, error) {
	const method = "get_config"
	raw, err := c.call(ctx, c.callDeadline, method, account, key)
	if err != nil || string(raw) == "null" {
		return "", err
	}
	var value string
	if err := decode(raw, &value); err != nil {
		return "", fmt.Errorf("%s: %w", method, err)
	}
	return value, nil
}

// AddTransport makes the address on the relay that the account link names, and
// goes online. Set the config "bot" before it.
func (c *Client) AddTransport(ctx context.Context, account uint32, link string) error {
	return c.do(ctx, "add_transport_from_qr", account, link)
}

// StartIO goes online. It returns before there is a connection.
func (c *Client) StartIO(ctx context.Context, account uint32) error {
	return c.do(ctx, "start_io", account)
}

// Connected is the least value of Connectivity with a connection to the relay.
const Connected = 3000

// Connectivity says how well core is connected now. After the end of a network, core needs
// some time to see it.
func (c *Client) Connectivity(ctx context.Context, account uint32) (uint32, error) {
	return get[uint32](ctx, c, "get_connectivity", account)
}

// MaybeNetwork makes core test its connections now, for example after a sleep.
func (c *Client) MaybeNetwork(ctx context.Context) error {
	return c.do(ctx, "maybe_network")
}

// MessageIDs lists all messages of a chat. A late message can have a high id
// and an early place, so the order says nothing about what is new.
func (c *Client) MessageIDs(ctx context.Context, account, chat uint32) ([]uint32, error) {
	return get[[]uint32](ctx, c, "get_message_ids", account, chat, false, false)
}

// Message reads one message.
func (c *Client) Message(ctx context.Context, account, id uint32) (Message, error) {
	const method = "get_message"
	raw, err := c.call(ctx, c.callDeadline, method, account, id)
	if err != nil {
		return Message{}, err
	}
	var m Message
	err = decode(raw, &m, "chatId", "fromId", "text", "viewType", "isInfo",
		"isForwarded", "isEdited", "downloadState", "timestamp", "state", "systemMessageType")
	if err == nil && m.Quote != nil {
		var q struct{ Quote json.RawMessage }
		if err = json.Unmarshal(raw, &q); err == nil {
			err = decode(q.Quote, m.Quote, "text")
		}
	}
	if err != nil {
		return Message{}, fmt.Errorf("%s: %w: %w", method, ErrAnswer, err)
	}
	return m, nil
}

// messageInfo is what core says about a message besides the message.
type messageInfo struct {
	EphemeralTimestamp int64 `json:"ephemeralTimestamp"` // null with no timer
}

// Expiry returns when core deletes a message that disappears, in unix seconds. It
// is 0 when the message has no timer, or one that did not start.
func (c *Client) Expiry(ctx context.Context, account, id uint32) (int64, error) {
	info, err := get[messageInfo](ctx, c, "get_message_info_object", account, id)
	return info.EphemeralTimestamp, err
}

// Notice marks all messages of a chat as noticed. This starts the timers of the
// ones that disappear, and sends no read receipt.
func (c *Client) Notice(ctx context.Context, account, chat uint32) error {
	return c.do(ctx, "marknoticed_chat", account, chat)
}

// Send gives a text to core, as a reply when quoted is not 0, and returns the
// id of the message. The end of ctx does not stop a send that has begun.
//
// After an error that is not an RPCError nobody knows if core has the message,
// and core can still finish it later. End the child, then look in the chat for
// a message of SelfID with the same text, and only then send again.
func (c *Client) Send(ctx context.Context, account, chat uint32, text string, quoted uint32) (uint32, error) {
	c.send.Lock()
	defer c.send.Unlock()
	if c.stopping {
		return 0, fmt.Errorf("send_msg: the client is stopping")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	data := map[string]any{"text": text}
	if quoted != 0 {
		data["quotedMessageId"] = quoted
	}
	return get[uint32](context.WithoutCancel(ctx), c, "send_msg", account, chat, data)
}

// Resend makes core send its own messages again. The other side sees one copy.
func (c *Client) Resend(ctx context.Context, account uint32, ids ...uint32) error {
	return c.do(ctx, "resend_messages", account, ids)
}

// Delete removes messages here, and what still waits to go out of them. The others
// keep what they have.
func (c *Client) Delete(ctx context.Context, account uint32, ids ...uint32) error {
	return c.do(ctx, "delete_messages", account, ids)
}

// React sets the reaction of the account on a message.
func (c *Client) React(ctx context.Context, account, id uint32, emoji string) error {
	return c.do(ctx, "send_reaction", account, id, []string{emoji})
}

// Chat returns the 1:1 chat with a contact. It is the same one each time.
func (c *Client) Chat(ctx context.Context, account, contact uint32) (uint32, error) {
	return get[uint32](ctx, c, "create_chat_by_contact_id", account, contact)
}

// Accept takes a chat that somebody else began. An account that is no bot cannot
// write in it before.
func (c *Client) Accept(ctx context.Context, account, chat uint32) error {
	return c.do(ctx, "accept_chat", account, chat)
}

// CreateGroup makes an encrypted group that has only the account itself.
func (c *Client) CreateGroup(ctx context.Context, account uint32, name string) (uint32, error) {
	return get[uint32](ctx, c, "create_group_chat", account, name, false)
}

// Members lists the contacts of a group. SelfID is one of them while the account
// is in the group.
func (c *Client) Members(ctx context.Context, account, chat uint32) ([]uint32, error) {
	return get[[]uint32](ctx, c, "get_chat_contacts", account, chat)
}

// PastMembers lists the contacts that were removed from a group in the last 60 days,
// also when the notes about it are gone. It does not say how often.
func (c *Client) PastMembers(ctx context.Context, account, chat uint32) ([]uint32, error) {
	return get[[]uint32](ctx, c, "get_past_chat_contacts", account, chat)
}

// AddMember adds a contact to a group. Each member can do that.
func (c *Client) AddMember(ctx context.Context, account, chat, contact uint32) error {
	return c.do(ctx, "add_contact_to_chat", account, chat, contact)
}

// RemoveMember removes a contact from a group. Each member can do that.
func (c *Client) RemoveMember(ctx context.Context, account, chat, contact uint32) error {
	return c.do(ctx, "remove_contact_from_chat", account, chat, contact)
}

type contactInfo struct {
	IsBot bool `json:"isBot"`
}

// IsBot tells if the last message of a contact was marked as one of a bot.
func (c *Client) IsBot(ctx context.Context, account, contact uint32) (bool, error) {
	const method = "get_contact"
	raw, err := c.call(ctx, c.callDeadline, method, account, contact)
	if err != nil {
		return false, err
	}
	var info contactInfo
	if err := decode(raw, &info, "isBot"); err != nil {
		return false, fmt.Errorf("%s: %w", method, err)
	}
	return info.IsBot, nil
}

// InviteLink makes a link that lets anyone who has it write to the account,
// until WithdrawInvites. It is a secret.
func (c *Client) InviteLink(ctx context.Context, account uint32) (string, error) {
	return get[string](ctx, c, "get_chat_securejoin_qr_code", account, nil)
}

// WithdrawInvites removes all invites of the account. It always withdraws a new
// link: the same call on a link that was withdrawn before opens it again.
func (c *Client) WithdrawInvites(ctx context.Context, account uint32) error {
	link, err := c.InviteLink(ctx, account)
	return c.withdraw(ctx, account, link, err)
}

// GroupLink makes a link that adds anyone who has it to the group, until
// WithdrawGroup. It is a secret.
func (c *Client) GroupLink(ctx context.Context, account, chat uint32) (string, error) {
	return get[string](ctx, c, "get_chat_securejoin_qr_code", account, chat)
}

// WithdrawGroup removes all links of a group. It withdraws a new link too, one time, so
// after a crash it can run again.
func (c *Client) WithdrawGroup(ctx context.Context, account, chat uint32) error {
	link, err := c.GroupLink(ctx, account, chat)
	return c.withdraw(ctx, account, link, err)
}

func (c *Client) withdraw(ctx context.Context, account uint32, link string, err error) error {
	if err != nil {
		return err
	}
	return Hide(c.do(ctx, "set_config_from_qr", account, link), link)
}

type hidden struct {
	error
	text string
}

func (h hidden) Error() string { return h.text }
func (h hidden) Unwrap() error { return h.error }

var linkParts = regexp.MustCompile(`[#&=?/:]+`)

// Hide takes secrets out of the text of an error. Core can repeat a link, or
// one of its parts, in an error or in its log.
func Hide(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	for _, secret := range secrets {
		text = strings.ReplaceAll(text, secret, "[hidden]")
		for _, part := range linkParts.Split(secret, -1) {
			if len(part) >= 8 {
				text = strings.ReplaceAll(text, part, "[hidden]")
			}
		}
	}
	return hidden{err, text}
}

// Join opens an invite link and returns the chat, before the other side has answered.
func (c *Client) Join(ctx context.Context, account uint32, link string) (uint32, error) {
	return get[uint32](ctx, c, "secure_join", account, link)
}

// Fingerprints returns the key fingerprints of the account and of the contact,
// in the order of their value, so the result is the same on both sides.
func (c *Client) Fingerprints(ctx context.Context, account, contact uint32) ([2]string, error) {
	const method = "get_contact_encryption_info"
	text, err := get[string](ctx, c, method, account, contact)
	if err != nil {
		return [2]string{}, err
	}
	prints, err := parseFingerprints(text)
	if err != nil {
		return [2]string{}, fmt.Errorf("%s: %w: %w", method, ErrAnswer, err)
	}
	return prints, nil
}

var hexLine = regexp.MustCompile(`^[0-9A-F]{4}( [0-9A-F]{4})*$`)

// parseFingerprints reads only the lines of hex. The other lines have names,
// which the contact chooses, but such a line always ends with a colon.
func parseFingerprints(text string) ([2]string, error) {
	var found []string
	inBlock := false
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if !hexLine.MatchString(line) {
			inBlock = false
			continue
		}
		if !inBlock {
			found = append(found, "")
			inBlock = true
		}
		found[len(found)-1] += strings.ReplaceAll(line, " ", "")
	}
	// A fingerprint has 40 digits, or 64 for a key of version 6.
	if len(found) != 2 || len(found[0]) < 40 || len(found[1]) < 40 || found[0] == found[1] {
		return [2]string{}, fmt.Errorf("the text does not have two key fingerprints")
	}
	return [2]string{found[0], found[1]}, nil
}

// Events waits for the next events and returns the ones that the bridge uses.
// It has no deadline, because a quiet chat has no events. An event only means
// "look now": it can be lost, and it does not come again after a restart.
func (c *Client) Events(ctx context.Context, account uint32) ([]Event, error) {
	const method = "get_next_event_batch"
	raw, err := c.call(ctx, 0, method)
	if err != nil {
		return nil, err
	}
	var batch []json.RawMessage
	if err := decode(raw, &batch); err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	var events []Event
	for _, item := range batch {
		var outer struct {
			ContextID uint32          `json:"contextId"`
			Event     json.RawMessage `json:"event"`
		}
		var kind struct {
			Kind string `json:"kind"`
		}
		err := decode(item, &outer, "contextId", "event")
		if err == nil {
			err = decode(outer.Event, &kind, "kind")
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		required, ours := eventFields[kind.Kind]
		if !ours || outer.ContextID != account {
			continue
		}
		var e Event
		if err := decode(outer.Event, &e, required...); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", method, kind.Kind, err)
		}
		events = append(events, e)
	}
	return events, nil
}
