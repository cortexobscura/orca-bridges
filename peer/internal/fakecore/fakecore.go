// Package fakecore is a small Delta Chat in memory: accounts with their database, a relay
// between them, and groups. It is only for tests. It does what docs of the real core say,
// with their traps: a link that is withdrawn two times is open again, an unknown chat is an
// empty one, and a deleted note leaves nothing. A text can have any length, and the client
// gives none that is over its limit.
package fakecore

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/cortexobscura/orca-bridges/core/deltachat"
)

// Net is the relay with all accounts.
type Net struct {
	mu       sync.Mutex
	accounts []*Account
	links    int
}

// Account is what survives an end of core.
type Account struct {
	net        *Net
	Key        string
	down       bool // there is no way to the relay
	made       bool
	configured bool
	config     map[string]string
	contacts   []string // keys. the id is the place and 10
	chats      map[uint32]*chat
	last       uint32
	messages   map[uint32]*message
	tokens     map[string]string // the link of a group, or of "" for the account
	inbox      []packet
	conn       *Conn
	online     bool
	// Fail gives the error of a call, or nil. id is the message, or 0.
	Fail func(method string, id uint32) error
	// Sent has the texts that went to the relay, one for each copy of a text.
	Sent []string
	// Calls has the names of the calls.
	Calls []string
}

type chat struct {
	group   string // "" for a chat with one contact
	members []string
	past    []string
	started bool // the others know the group
}

type message struct {
	deltachat.Message
	mid     string
	waiting *packet
}

type packet struct {
	kind    string // text, ask, welcome, member, gone, delete
	from    string
	to      []string
	group   string
	about   string // a key
	text    string // or a token
	mid     string
	members []string
}

// New makes a relay.
func New() *Net { return &Net{} }

// Account makes an empty accounts folder. Its first core makes the account in it.
func (n *Net) Account(name string) *Account {
	n.mu.Lock()
	defer n.mu.Unlock()
	a := &Account{net: n, Key: fmt.Sprintf("%X", sha256.Sum256([]byte(name)))[:40], config: map[string]string{},
		chats: map[uint32]*chat{}, last: 100, messages: map[uint32]*message{}, tokens: map[string]string{}}
	n.accounts = append(n.accounts, a)
	return a
}

// Person makes an account that is ready and online.
func (n *Net) Person(name string) (*Account, *Conn) {
	a := n.Account(name)
	a.made, a.configured = true, true
	c := a.Start()
	_ = c.StartIO(context.Background(), 1)
	return a, c
}

// SetDown cuts an account from the relay, or connects it again.
func (a *Account) SetDown(down bool) {
	a.net.mu.Lock()
	defer a.net.mu.Unlock()
	a.down = down
	a.net.pump()
	if !down && a.online {
		a.event(deltachat.Event{Kind: deltachat.ImapInboxIdle})
	}
}

// Cut is SetDown for Fail, which runs while the relay is locked.
func (a *Account) Cut() { a.down = true }

// Conn is one running core.
type Conn struct {
	*Account
	done   chan struct{}
	events chan deltachat.Event
}

// Start starts core on the account. The one before must have ended.
func (a *Account) Start() *Conn {
	a.net.mu.Lock()
	defer a.net.mu.Unlock()
	if a.conn != nil {
		panic("a second core on one folder")
	}
	a.conn = &Conn{Account: a, done: make(chan struct{}), events: make(chan deltachat.Event, 10_000)}
	return a.conn
}

// Running tells if core runs.
func (a *Account) Running() bool {
	a.net.mu.Lock()
	defer a.net.mu.Unlock()
	return a.conn != nil
}

var errEnded = errors.New("core ended: signal: killed")

// enter locks the net, or gives the error of a call.
func (c *Conn) enter(ctx context.Context, method string, id uint32) error {
	c.net.mu.Lock()
	c.Calls = append(c.Calls, method)
	err := ctx.Err()
	if c.conn != c {
		err = errEnded
	}
	if err == nil && c.Fail != nil {
		err = c.Fail(method, id)
	}
	if err != nil {
		c.net.mu.Unlock()
	}
	return err
}

func (c *Conn) leave() { c.net.pump(); c.net.mu.Unlock() }

func refuse(format string, args ...any) error {
	return fmt.Errorf("call: %w", &deltachat.RPCError{Code: -1, Message: fmt.Sprintf(format, args...)})
}

// Kill ends core.
func (c *Conn) Kill() {
	c.net.mu.Lock()
	defer c.net.mu.Unlock()
	if c.conn == c {
		c.conn, c.online = nil, false
		close(c.done)
	}
}

// Stop ends core.
func (c *Conn) Stop() { c.Kill() }

// Done is closed when core has ended.
func (c *Conn) Done() <-chan struct{} { return c.done }

func (a *Account) event(e deltachat.Event) {
	if a.conn != nil {
		a.conn.events <- e
	}
}

// Events waits for an event.
func (c *Conn) Events(ctx context.Context, _ uint32) ([]deltachat.Event, error) {
	select {
	case e := <-c.events:
		return []deltachat.Event{e}, nil
	case <-c.done:
		return nil, errEnded
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// contact returns the id of a key.
func (a *Account) contact(key string) uint32 {
	if key == a.Key {
		return deltachat.SelfID
	}
	i := slices.Index(a.contacts, key)
	if i < 0 {
		i = len(a.contacts)
		a.contacts = append(a.contacts, key)
	}
	return uint32(i) + 10 // #nosec G115 -- a small number
}

func (a *Account) keyOf(contact uint32) string {
	if contact == deltachat.SelfID {
		return a.Key
	}
	if i := int(contact) - 10; i >= 0 && i < len(a.contacts) {
		return a.contacts[i]
	}
	return ""
}

func (a *Account) ids(keys []string) (ids []uint32) {
	for _, key := range keys {
		ids = append(ids, a.contact(key))
	}
	return ids
}

func (a *Account) find(group, with string) (uint32, *chat) {
	for id, c := range a.chats {
		if c.group == group && (group != "" || slices.Contains(c.members, with)) {
			return id, c
		}
	}
	return 0, nil
}

func (a *Account) newChat(c chat) (uint32, *chat) {
	id := uint32(len(a.chats)) + 20 // #nosec G115 -- a small number
	a.chats[id] = &c
	return id, &c
}

func (a *Account) add(chat uint32, from, mid, text string) *message {
	a.last += 2 // other chats use ids too
	m := &message{mid: mid, Message: deltachat.Message{ChatID: chat, FromID: a.contact(from), Text: text, ViewType: "Text",
		DownloadState: deltachat.DownloadDone, State: deltachat.StateFresh, Kind: "Unknown"}}
	if from == a.Key {
		m.State = deltachat.StateDelivered
	}
	a.messages[a.last] = m
	return m
}

func (a *Account) note(chat uint32, by, mid, kind, about string) *message {
	m := a.add(chat, by, mid, kind)
	m.IsInfo, m.Kind = true, kind
	if about != "" {
		m.About = a.contact(about)
	}
	a.event(deltachat.Event{Kind: deltachat.ChatModified, ChatID: chat})
	return m
}

func (a *Account) mid() string { a.net.links++; return fmt.Sprint("mid", a.net.links) }

// post gives a packet to the relay, or keeps it with the message.
func (a *Account) post(m *message, p packet) {
	p.from, p.to = a.Key, slices.Clone(p.to)
	if m == nil {
		m = &message{}
		a.last++
		a.messages[a.last] = m // hidden: it is in no chat
	}
	m.State, m.waiting = deltachat.StatePending, &p
}

// pump moves all that can move.
func (n *Net) pump() {
	for moved := true; moved; {
		moved = false
		for _, a := range n.accounts {
			if a.conn == nil || !a.online || a.down {
				continue
			}
			for _, id := range slices.Sorted(maps.Keys(a.messages)) {
				m := a.messages[id]
				if m.waiting == nil {
					continue
				}
				p := *m.waiting
				m.waiting, m.State, moved = nil, deltachat.StateDelivered, true
				if p.kind == "text" {
					a.Sent = append(a.Sent, p.text)
				}
				for _, other := range n.accounts {
					if other != a && slices.Contains(p.to, other.Key) {
						other.inbox = append(other.inbox, p)
					}
				}
			}
			for len(a.inbox) > 0 {
				p := a.inbox[0]
				a.inbox, moved = a.inbox[1:], true
				a.receive(p)
			}
		}
	}
}

func (a *Account) receive(p packet) {
	switch p.kind {
	case "ask": // a join by a link
		if a.tokens[p.group] != p.text || p.text == "" {
			return
		}
		if p.group == "" {
			a.newChat(chat{members: []string{p.from}})
			a.post(nil, packet{kind: "welcome", to: []string{p.from}})
			return
		}
		if id, c := a.find(p.group, ""); c != nil {
			c.started = true
			a.join(id, c, p.from)
		}
	case "welcome":
		a.newChat(chat{members: []string{p.from}})
	case "text":
		id, c := a.find(p.group, p.from)
		if c == nil {
			return
		}
		for _, m := range a.messages {
			if m.mid == p.mid {
				return
			}
		}
		a.add(id, p.from, p.mid, p.text)
		a.event(deltachat.Event{Kind: deltachat.IncomingMsg, ChatID: id, MsgID: a.last})
	case "member":
		id, c := a.find(p.group, "")
		if c == nil {
			id, c = a.newChat(chat{group: p.group})
		}
		c.started = true
		c.members = slices.Clone(p.members)
		c.past = slices.DeleteFunc(c.past, func(key string) bool { return key == p.about })
		a.note(id, p.from, p.mid, deltachat.MemberAdded, p.about)
	case "gone":
		if id, c := a.find(p.group, ""); c != nil {
			c.leave(p.about)
			a.note(id, p.from, p.mid, "MemberRemovedFromGroup", p.about)
		}
	case "name":
		if id, c := a.find(p.group, ""); c != nil {
			a.note(id, p.from, p.mid, "GroupNameChanged", "")
		}
	case "delete":
		maps.DeleteFunc(a.messages, func(_ uint32, m *message) bool { return m.mid == p.mid })
	}
}

func (c *chat) leave(key string) {
	if i := slices.Index(c.members, key); i >= 0 {
		c.members = slices.Delete(c.members, i, i+1)
		c.past = append(c.past, key)
	}
}

func (a *Account) join(id uint32, c *chat, key string) {
	if slices.Contains(c.members, key) {
		return
	}
	c.members = append(c.members, key)
	c.past = slices.DeleteFunc(c.past, func(k string) bool { return k == key })
	if c.started {
		mid := a.mid()
		a.post(a.note(id, a.Key, mid, deltachat.MemberAdded, key),
			packet{kind: "member", to: c.members, group: c.group, about: key, mid: mid, members: slices.Clone(c.members)})
	}
}

// AccountIDs has 1 when there is an account.
func (c *Conn) AccountIDs(ctx context.Context) ([]uint32, error) {
	if err := c.enter(ctx, "AccountIDs", 0); err != nil {
		return nil, err
	}
	defer c.leave()
	if !c.made {
		return nil, nil
	}
	return []uint32{1}, nil
}

// AddAccount makes the account.
func (c *Conn) AddAccount(ctx context.Context) (uint32, error) {
	if err := c.enter(ctx, "AddAccount", 0); err != nil {
		return 0, err
	}
	defer c.leave()
	c.made = true
	return 1, nil
}

// IsConfigured tells if there was an AddTransport.
func (c *Conn) IsConfigured(ctx context.Context, _ uint32) (bool, error) {
	if err := c.enter(ctx, "IsConfigured", 0); err != nil {
		return false, err
	}
	defer c.leave()
	return c.configured, nil
}

// SetConfig sets a key.
func (c *Conn) SetConfig(ctx context.Context, _ uint32, key, value string) error {
	if err := c.enter(ctx, "SetConfig", 0); err != nil {
		return err
	}
	defer c.leave()
	c.config[key] = value
	return nil
}

// Config reads a key.
func (c *Conn) Config(ctx context.Context, _ uint32, key string) (string, error) {
	if err := c.enter(ctx, "Config", 0); err != nil {
		return "", err
	}
	defer c.leave()
	return c.config[key], nil
}

// AddTransport makes the address.
func (c *Conn) AddTransport(ctx context.Context, _ uint32, link string) error {
	if err := c.enter(ctx, "AddTransport", 0); err != nil {
		return err
	}
	defer c.leave()
	c.config["link"], c.configured = link, true
	return nil
}

// StartIO goes online.
func (c *Conn) StartIO(ctx context.Context, _ uint32) error {
	if err := c.enter(ctx, "StartIO", 0); err != nil {
		return err
	}
	defer c.leave()
	c.online = true
	if !c.down {
		c.net.pump()
		c.event(deltachat.Event{Kind: deltachat.ImapInboxIdle})
	}
	return nil
}

// Connectivity is 4000 with a way to the relay, and 1000 with none.
func (c *Conn) Connectivity(ctx context.Context, _ uint32) (uint32, error) {
	if err := c.enter(ctx, "Connectivity", 0); err != nil {
		return 0, err
	}
	defer c.leave()
	if !c.online || c.down {
		return 1000, nil
	}
	return 4000, nil
}

// MessageIDs lists a chat, and nothing for an unknown one.
func (c *Conn) MessageIDs(ctx context.Context, _, chat uint32) ([]uint32, error) {
	if err := c.enter(ctx, "MessageIDs", 0); err != nil {
		return nil, err
	}
	defer c.leave()
	ids := []uint32{}
	for id, m := range c.messages {
		if m.ChatID == chat {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// Message reads a message.
func (c *Conn) Message(ctx context.Context, account, id uint32) (deltachat.Message, error) {
	if err := c.enter(ctx, "Message", id); err != nil {
		return deltachat.Message{}, err
	}
	defer c.leave()
	m, there := c.messages[id]
	if !there {
		return deltachat.Message{}, refuse("Message Msg#%d does not exist for account %d", id, account)
	}
	if len(m.Text) > deltachat.MaxLine {
		return deltachat.Message{}, fmt.Errorf("get_message: %w: too long", deltachat.ErrAnswer)
	}
	return m.Message, nil
}

// Chat is the one with a contact.
func (c *Conn) Chat(ctx context.Context, _, contact uint32) (uint32, error) {
	if err := c.enter(ctx, "Chat", 0); err != nil {
		return 0, err
	}
	defer c.leave()
	id, found := c.find("", c.keyOf(contact))
	if found == nil {
		id, _ = c.newChat(chat{members: []string{c.keyOf(contact)}})
	}
	return id, nil
}

// Members lists the contacts of a chat.
func (c *Conn) Members(ctx context.Context, _, id uint32) ([]uint32, error) {
	if err := c.enter(ctx, "Members", 0); err != nil {
		return nil, err
	}
	defer c.leave()
	if found := c.chats[id]; found != nil {
		return c.ids(found.members), nil
	}
	return nil, nil
}

// PastMembers lists the former ones.
func (c *Conn) PastMembers(ctx context.Context, _, id uint32) ([]uint32, error) {
	if err := c.enter(ctx, "PastMembers", 0); err != nil {
		return nil, err
	}
	defer c.leave()
	if found := c.chats[id]; found != nil {
		return c.ids(found.past), nil
	}
	return nil, nil
}

// Fingerprints returns two keys in the order of their value.
func (c *Conn) Fingerprints(ctx context.Context, _, contact uint32) ([2]string, error) {
	if err := c.enter(ctx, "Fingerprints", contact); err != nil {
		return [2]string{}, err
	}
	defer c.leave()
	key := c.keyOf(contact)
	if key == "" || key == c.Key {
		return [2]string{}, refuse("contact Contact#%d not found", contact)
	}
	return [2]string{min(key, c.Key), max(key, c.Key)}, nil
}

func (c *Conn) link(group string) string {
	if c.tokens[group] == "" {
		c.net.links++
		c.tokens[group] = fmt.Sprintf("secret%08d", c.net.links)
	}
	return "https://i.delta.chat/#" + c.Key + "&v=3&x=" + group + "&s=" + c.tokens[group]
}

// InviteLink is the link of the account.
func (c *Conn) InviteLink(ctx context.Context, _ uint32) (string, error) {
	if err := c.enter(ctx, "InviteLink", 0); err != nil {
		return "", err
	}
	defer c.leave()
	return c.link(""), nil
}

// GroupLink is the link of a group.
func (c *Conn) GroupLink(ctx context.Context, _, id uint32) (string, error) {
	if err := c.enter(ctx, "GroupLink", 0); err != nil {
		return "", err
	}
	defer c.leave()
	found := c.chats[id]
	if found == nil || found.group == "" {
		return "", refuse("chat %d is no group", id)
	}
	return c.link(found.group), nil
}

// WithdrawInvites closes the link of the account.
func (c *Conn) WithdrawInvites(ctx context.Context, _ uint32) error {
	if err := c.enter(ctx, "WithdrawInvites", 0); err != nil {
		return err
	}
	defer c.leave()
	delete(c.tokens, "")
	return nil
}

// WithdrawGroup closes the link of a group.
func (c *Conn) WithdrawGroup(ctx context.Context, _, id uint32) error {
	if err := c.enter(ctx, "WithdrawGroup", 0); err != nil {
		return err
	}
	defer c.leave()
	found := c.chats[id]
	if found == nil || found.group == "" {
		return refuse("chat %d is no group", id)
	}
	delete(c.tokens, found.group)
	return nil
}

// Open tells if somebody could join with a link of a group now. 0 is the account itself.
func (a *Account) Open(id uint32) bool {
	a.net.mu.Lock()
	defer a.net.mu.Unlock()
	if id == 0 {
		return a.tokens[""] != ""
	}
	c := a.chats[id]
	return c != nil && a.tokens[c.group] != ""
}

// Join opens a link. The chat of a group is there at once, with no member.
func (c *Conn) Join(ctx context.Context, _ uint32, link string) (uint32, error) {
	if err := c.enter(ctx, "Join", 0); err != nil {
		return 0, err
	}
	defer c.leave()
	key, rest, ok := strings.Cut(strings.TrimPrefix(link, "https://i.delta.chat/#"), "&v=3&x=")
	group, token, ok2 := strings.Cut(rest, "&s=")
	if !ok || !ok2 {
		return 0, refuse("bad link %s", link)
	}
	c.post(nil, packet{kind: "ask", to: []string{key}, group: group, text: token})
	c.contact(key)
	if group == "" {
		c.net.pump()
		id, _ := c.find("", key)
		return id, nil
	}
	id, found := c.find(group, "")
	if found == nil {
		id, _ = c.newChat(chat{group: group})
	}
	return id, nil
}

// CreateGroup makes a group that nobody else knows yet.
func (c *Conn) CreateGroup(ctx context.Context, _ uint32, _ string) (uint32, error) {
	if err := c.enter(ctx, "CreateGroup", 0); err != nil {
		return 0, err
	}
	defer c.leave()
	id, _ := c.newChat(chat{group: "group" + c.mid(), members: []string{c.Key}})
	return id, nil
}

// AddMember adds a contact.
func (c *Conn) AddMember(ctx context.Context, _, id, contact uint32) error {
	if err := c.enter(ctx, "AddMember", 0); err != nil {
		return err
	}
	defer c.leave()
	found, key := c.chats[id], c.keyOf(contact)
	if found == nil || !slices.Contains(found.members, c.Key) || key == "" {
		return refuse("cannot add")
	}
	c.join(id, found, key)
	return nil
}

// RemoveMember removes one.
func (c *Conn) RemoveMember(ctx context.Context, _, id, contact uint32) error {
	if err := c.enter(ctx, "RemoveMember", 0); err != nil {
		return err
	}
	defer c.leave()
	found, key := c.chats[id], c.keyOf(contact)
	to := slices.Clone(found.members)
	found.leave(key)
	mid := c.mid()
	c.post(c.note(id, c.Key, mid, "MemberRemovedFromGroup", key), packet{kind: "gone", to: to, group: found.group, about: key, mid: mid})
	return nil
}

// Note writes a note that is about no member, like a new name of the group.
func (c *Conn) Note(id uint32) {
	c.net.mu.Lock()
	defer c.leave()
	mid := c.mid()
	c.post(c.note(id, c.Key, mid, "GroupNameChanged", ""), packet{kind: "name", to: c.chats[id].members, group: c.chats[id].group, mid: mid})
}

// CoreNote is a note that core writes for its own user only, such as one about encryption.
// The relay does not know it, and its sender is no contact.
func (a *Account) CoreNote(id uint32) {
	a.net.mu.Lock()
	defer a.net.mu.Unlock()
	m := a.add(id, a.Key, a.mid(), "a note of core")
	m.FromID, m.IsInfo, m.State = deltachat.InfoID, true, deltachat.StateFresh
}

// Unsay deletes the own notes of a chat for everyone.
func (c *Conn) Unsay(id uint32) {
	c.net.mu.Lock()
	defer c.leave()
	for _, n := range slices.Sorted(maps.Keys(c.messages)) {
		if m := c.messages[n]; m.ChatID == id && m.IsInfo && m.FromID == deltachat.SelfID {
			delete(c.messages, n)
			c.post(nil, packet{kind: "delete", to: c.chats[id].members, mid: m.mid})
		}
	}
}

// Send gives a text to core.
func (c *Conn) Send(ctx context.Context, _, id uint32, text string, _ uint32) (uint32, error) {
	if err := c.enter(ctx, "Send", 0); err != nil {
		return 0, err
	}
	defer c.leave()
	found := c.chats[id]
	if found == nil {
		return 0, refuse("no chat")
	}
	found.started = true
	mid := c.mid()
	c.post(c.add(id, c.Key, mid, text), packet{kind: "text", to: found.members, group: found.group, text: text, mid: mid})
	return c.last, nil
}

// Resend sends an own message again. The others keep one copy.
func (c *Conn) Resend(ctx context.Context, _ uint32, ids ...uint32) error {
	if err := c.enter(ctx, "Resend", 0); err != nil {
		return err
	}
	defer c.leave()
	for _, id := range ids {
		m := c.messages[id]
		if m == nil {
			return refuse("Message Msg#%d does not exist", id)
		}
		found := c.chats[m.ChatID]
		c.post(m, packet{kind: "text", to: found.members, group: found.group, text: m.Text, mid: m.mid})
	}
	return nil
}

// Delete removes messages here, with what still waits of them.
func (c *Conn) Delete(ctx context.Context, _ uint32, ids ...uint32) error {
	if err := c.enter(ctx, "Delete", 0); err != nil {
		return err
	}
	defer c.leave()
	for _, id := range ids {
		if c.messages[id] == nil {
			return refuse("Message Msg#%d does not exist", id)
		}
		delete(c.messages, id)
	}
	return nil
}

// Texts are the texts that this account got from another one in a chat.
func (a *Account) Texts(from *Account) (texts []string) {
	a.net.mu.Lock()
	defer a.net.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(a.messages)) {
		if m := a.messages[id]; !m.IsInfo && m.ChatID != 0 && a.keyOf(m.FromID) == from.Key {
			texts = append(texts, m.Text)
		}
	}
	return texts
}

// Contact is the id of another account here.
func (a *Account) Contact(of *Account) uint32 {
	a.net.mu.Lock()
	defer a.net.mu.Unlock()
	return a.contact(of.Key)
}

// Group is the only group of the account, or the one that was made last.
func (a *Account) Group() (id uint32) {
	a.net.mu.Lock()
	defer a.net.mu.Unlock()
	for n, c := range a.chats {
		if c.group != "" {
			id = max(id, n)
		}
	}
	return id
}

// Change lets a test change a message in place.
func (a *Account) Change(id uint32, change func(*deltachat.Message)) {
	a.net.mu.Lock()
	defer a.net.mu.Unlock()
	change(&a.messages[id].Message)
}

// Conn is the core that runs, or nil.
func (a *Account) Conn() *Conn {
	a.net.mu.Lock()
	defer a.net.mu.Unlock()
	return a.conn
}
