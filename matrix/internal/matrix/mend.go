package matrix

import (
	"bytes"
	"cmp"
	"context"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
)

// The library reads an answer as a whole, and one event in it that it cannot read
// makes all of it fail. The homeserver sends such an event again until the token
// after it is saved. A stranger with any account can send one to the device of the
// bot, and also so many that the answer has no end. So the bot reads each answer
// first, as a stream, takes out what the library cannot read, and hands on only the
// parts that the bridge uses.
//
// An event that could have been a message of the owner, or could say who is in the
// room, leaves a stand-in with the type unreadable. So nobody can hide one of these
// behind a fault.
//
// What strangers can write, and what stays of it:
//
//   - A message to the device of the bot stays only when it is m.room.encrypted,
//     the homeserver says that it is from the owner, and it is not bigger than
//     maxValue. That loses no key: a room key comes in no other type, the library
//     refuses it when the sender in the encryption is not the sender outside of it,
//     and the gate wants one from a device of the owner. The owner is known from
//     config.json, also before the pairing.
//   - Of an invite, the room and who sent it stay. Of the invites that are not from
//     the owner, maxInvites of one answer stay, and as many of the owner.
//   - Of the keys of the owner and the bot, only the signatures of these two stay.

const (
	unreadable = "orca.unreadable"
	maxInvites = 100
)

type (
	raw    = jsonv1.RawMessage
	object = map[string]raw
)

// mended reads the answers before the library does. It hands on only answers that
// are there as a whole.
type mended struct {
	owner, bot string
	room       string        // of the pairing
	still      time.Duration // how long an answer can stand still, or 0 for answerTime
	most       int           // how much of an answer can stay, or 0 for maxKept
}

// wanted has the name of a room in a context. An invite to it stays in any case.
type wanted struct{}

var errStill = fmt.Errorf("the homeserver sends nothing: %w", context.DeadlineExceeded)

// RoundTrip ends a request when nothing comes for some time. How long the whole
// answer takes does not matter: strangers can make it big, and a line can be slow.
func (m mended) RoundTrip(ask *http.Request) (*http.Response, error) {
	m.still, m.most = cmp.Or(m.still, answerTime), cmp.Or(m.most, maxKept)
	ctx, cancel := context.WithCancelCause(ask.Context())
	defer cancel(nil)
	wait, _ := strconv.Atoi(ask.URL.Query().Get("timeout")) // the one of a sync
	timer := time.AfterFunc(time.Duration(wait)*time.Millisecond+m.still, func() { cancel(errStill) })
	defer timer.Stop()
	r, err := http.DefaultTransport.RoundTrip(ask.WithContext(ctx))
	if err != nil {
		return nil, why(ctx, err)
	}
	timer.Reset(m.still)
	from := &coming{from: r.Body, came: func() { timer.Reset(m.still) }}
	body, err := m.read(ask, r.StatusCode, from)
	_ = r.Body.Close()
	if from.err != nil {
		err = from.err // the line, and not what is in the answer
	}
	if err != nil {
		return nil, why(ctx, err)
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return r, nil
}

func why(ctx context.Context, err error) error {
	if context.Cause(ctx) == errStill {
		return errStill
	}
	return err
}

// coming calls came each time that something comes.
type coming struct {
	from io.Reader
	came func()
	err  error
}

func (w *coming) Read(p []byte) (int, error) {
	n, err := w.from.Read(p)
	if n > 0 {
		w.came()
	}
	if err != nil && err != io.EOF {
		w.err = err
	}
	return n, err
}

func (m mended) read(ask *http.Request, status int, from io.Reader) ([]byte, error) {
	room, _ := ask.Context().Value(wanted{}).(string)
	work := &mending{mended: m, stream: newStream(from, m.most), wanted: room}
	mend := work.of(ask.URL.Path)
	if mend == nil || status != http.StatusOK {
		body, err := io.ReadAll(io.LimitReader(from, int64(m.most)+1))
		if err == nil && len(body) > m.most {
			err = ErrBig
		}
		return body, err
	}
	out := mend()
	if err := work.end(); err == ErrBig {
		return nil, err
	} else if err != nil || out == nil {
		return nil, ErrAnswer
	}
	return out, nil
}

type mending struct {
	mended
	*stream
	wanted string
}

// of returns nil for an answer that nobody but the homeserver writes. The function
// that it returns gives nil when the answer is of no use.
func (m *mending) of(path string) func() raw {
	switch {
	case strings.HasSuffix(path, "/sync"):
		return m.sync
	case strings.HasSuffix(path, "/keys/query"):
		return m.keys
	case !strings.Contains(path, "/rooms/"):
		return nil
	case strings.HasSuffix(path, "/messages"):
		return m.messages
	case strings.HasSuffix(path, "/state"):
		return m.state
	case strings.Contains(path, "/event/"):
		return m.one
	}
	return nil
}

// fields returns nil for anything but an object. Of two fields with one name the
// last one counts.
func fields(b raw) (o object) {
	if jsonv1.Unmarshal(b, &o) != nil {
		return nil
	}
	return o
}

func text(b raw) (s string) {
	if jsonv1.Unmarshal(b, &s) != nil {
		return ""
	}
	return s
}

func none(b raw) bool { return len(b) == 0 || string(b) == "null" }

// reads reports whether the library can read this value as a T. It uses the same
// parser with the same rules.
func reads[T any](b raw) bool {
	var v T
	return !none(b) && json.Unmarshal(b, &v) == nil
}

func pack(v any) raw {
	b, err := jsonv1.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

// event returns the event itself, or what must stand in its place: nothing, or one
// or two that say what it could have been.
func (m *mending) event(b raw) []raw {
	if reads[event.Event](b) {
		return []raw{b}
	}
	all := fields(b)
	kind, name, sender := text(all["type"]), text(all["event_id"]), text(all["sender"])
	_, state := all["state_key"]
	if sender == "" {
		sender = m.owner
	}
	if len(name) > maxID {
		name = ""
	}
	stand := func(more map[string]any) raw {
		more["type"], more["event_id"], more["sender"], more["content"] = unreadable, name, sender, map[string]bool{"unreadable": true}
		return pack(more)
	}
	var list []raw
	if kind == "" || state && (kind == event.StateMember.Type || kind == event.StateEncryption.Type) {
		list = append(list, stand(map[string]any{"state_key": ""}))
	}
	if !state && (kind == "" || kind == event.EventEncrypted.Type) {
		list = append(list, stand(map[string]any{}))
	}
	return list
}

// events reads a list of events. Each one that is not there leaves a stand-in, and
// so does a value that is no list.
func (m *mending) events() []raw {
	list := []raw{}
	add := func(b raw) {
		for _, one := range m.event(b) {
			m.count(len(one))
			list = append(list, one)
		}
	}
	if m.kind() == 'n' {
		m.skip()
	} else if !m.array(func() { add(m.value(maxValue)) }) {
		add(nil)
	}
	return list
}

// inside reads the events in a part of a room, and gives the other fields to more.
func (m *mending) inside(more func(name string)) []raw {
	list := []raw{}
	if m.kind() == 'n' {
		m.skip()
		return list
	}
	if !m.object(func(name string) {
		if name == "events" {
			list = append(list, m.events()...)
		} else {
			more(name)
		}
	}) {
		list = m.event(nil)
	}
	return list
}

func (m *mending) other(string) { m.skip() }

func (m *mending) one() raw {
	b := m.value(maxValue)
	if list := m.event(b); len(list) > 0 {
		return list[len(list)-1]
	}
	return b
}

func (m *mending) messages() raw {
	out := map[string]any{"chunk": []raw{}}
	if !m.object(func(name string) {
		switch name {
		case "start", "end":
			out[name] = text(m.value(maxValue))
		case "chunk":
			out[name] = m.events()
		default:
			m.skip()
		}
	}) {
		return nil
	}
	return pack(out)
}

func (m *mending) state() raw {
	if m.kind() != '[' {
		m.skip()
		return nil
	}
	// the library panics when an event has no state_key, and makes a wrong query
	// when nobody was ever in the room.
	list := []raw{raw(`{"type":"m.room.member","state_key":"","content":{"membership":"leave"}}`)}
	for _, one := range m.events() {
		if none(fields(one)["state_key"]) {
			one = raw(`{"type":"` + unreadable + `","state_key":"","content":{}}`)
		}
		list = append(list, one)
	}
	return pack(list)
}

func (m *mending) sync() raw {
	out := map[string]any{}
	join, invite, leave := map[string]any{}, map[string]any{}, map[string]any{}
	private, left := []raw{}, 0
	changed := false
	strange, own := 0, 0

	part := map[string]func(name string){
		"join": func(name string) {
			m.count(len(name))
			join[name] = m.joined()
		},
		"invite": func(name string) {
			events, mine := m.invited()
			n := &strange
			if mine {
				n = &own
			}
			if *n >= maxInvites && name != m.wanted {
				left++
				return
			}
			*n++
			m.count(len(name))
			invite[name] = map[string]any{"invite_state": map[string]any{"events": events}}
		},
		"leave": func(name string) {
			if m.skip(); name == m.room {
				leave[name] = map[string]any{}
			}
		},
	}
	whole := m.object(func(name string) {
		switch name {
		case "next_batch":
			out[name] = text(m.value(maxValue))
		case "device_one_time_keys_count":
			if count := m.value(maxValue); reads[mautrix.OTKCount](count) {
				out[name] = count
			}
		case "device_lists":
			changed = m.changed() || changed
		case "to_device":
			m.object(func(name string) {
				if name != "events" {
					m.skip()
					return
				}
				m.array(func() {
					if one := m.value(maxValue); m.isKey(one) {
						m.count(len(one))
						private = append(private, one)
					} else {
						left++
					}
				})
			})
		case "rooms":
			m.object(func(name string) {
				if each := part[name]; each != nil {
					m.object(each)
				} else {
					m.skip()
				}
			})
		default:
			m.skip()
		}
	})
	if !whole {
		return nil
	}
	if left > 0 {
		private = append(private, pack(map[string]any{"type": unreadable, "content": map[string]int{"left_out": left}}))
	}
	if changed {
		out["device_lists"] = map[string]any{"changed": []string{m.owner}}
	}
	out["to_device"] = map[string]any{"events": private}
	out["rooms"] = map[string]any{"join": join, "invite": invite, "leave": leave}
	return pack(out)
}

// isKey reports whether a message to the device can be a key of the owner.
func (m *mending) isKey(b raw) bool {
	all := fields(b)
	return m.owner != "" && text(all["sender"]) == m.owner && text(all["type"]) == event.ToDeviceEncrypted.Type && reads[event.Event](b)
}

// changed reports whether the devices of the owner can have changed. In doubt they
// have, because a new question is right in any case.
func (m *mending) changed() (is bool) {
	if m.kind() == 'n' {
		m.skip()
		return false
	}
	whole := m.object(func(name string) {
		if name != "changed" || m.kind() == 'n' {
			m.skip()
		} else if !m.array(func() {
			if user := text(m.value(maxValue)); user == "" || user == m.owner {
				is = true
			}
		}) {
			is = true
		}
	})
	return is || !whole
}

func (m *mending) joined() any {
	if m.kind() == 'n' {
		m.skip()
		return map[string]any{}
	}
	room, line := map[string]any{}, map[string]any{}
	if !m.object(func(name string) {
		switch name {
		case "state":
			room[name] = map[string]any{"events": m.inside(m.other)}
		case "timeline":
			line["events"] = m.inside(func(name string) {
				switch name {
				case "limited":
					line[name] = m.kind() != 'n' && m.kind() != 'f'
					m.skip()
				case "prev_batch":
					line[name] = text(m.value(maxValue))
				default:
					m.skip()
				}
			})
		case "state_after":
			if m.kind() != 'n' {
				room[name] = map[string]any{} // saveKeys refuses it
			}
			m.skip()
		default:
			m.skip()
		}
	}) {
		line["events"] = m.event(nil)
	}
	room["timeline"] = line
	return room
}

// invited reads an invite, and keeps from whom it is. mine says that it is from the
// owner. It can have two events for the bot.
func (m *mending) invited() (events []raw, mine bool) {
	stranger := ""
	some := false
	m.object(func(name string) {
		if name != "invite_state" {
			m.skip()
			return
		}
		m.object(func(name string) {
			if name != "events" {
				m.skip()
				return
			}
			m.array(func() {
				b := m.value(maxValue)
				all := fields(b)
				if text(all["type"]) != event.StateMember.Type || text(all["state_key"]) != m.bot || !reads[event.Event](b) {
					return
				}
				if from := text(all["sender"]); from == m.owner {
					mine = true
				} else if some = true; len(from) <= maxID {
					stranger = from
				}
			})
		})
	})
	add := func(from string) {
		events = append(events, pack(map[string]any{"type": event.StateMember.Type, "state_key": m.bot, "sender": from, "content": map[string]any{}}))
	}
	if mine {
		add(m.owner)
	}
	if some {
		add(stranger)
	}
	return events, mine
}

// keys takes out the devices and the keys that the library cannot read, and those of
// other people. A device that is taken out counts as one that is not there.
func (m *mending) keys() raw {
	devices, out := map[string]object{}, map[string]any{}
	us := func(user string) bool { return user == m.owner || user == m.bot }
	whole := m.object(func(name string) {
		switch name {
		case "failures":
			if failed := m.value(maxValue); reads[map[string]any](failed) {
				out[name] = failed
			}
		case "device_keys":
			m.object(func(user string) {
				if !us(user) {
					m.skip()
					return
				}
				devices[user] = object{}
				m.object(func(name string) {
					if one := m.key(us); reads[mautrix.DeviceKeys](one) {
						devices[user][name] = one
					}
				})
			})
		case "master_keys", "self_signing_keys", "user_signing_keys":
			good := object{}
			m.object(func(user string) {
				if !us(user) {
					m.skip()
				} else if one := m.key(us); reads[mautrix.CrossSigningKeys](one) {
					good[user] = one
				}
			})
			out[name] = good
		default:
			m.skip()
		}
	})
	if !whole {
		return nil
	}
	out["device_keys"] = devices
	return pack(out)
}

// key reads one key with the signatures of some people, or returns nil. Anybody can
// sign a key, and a homeserver can show that.
func (m *mending) key(from func(user string) bool) raw {
	out, bad := object{}, false
	add := func(to object, name string) {
		b := m.value(maxValue)
		m.count(len(name) + len(b))
		_, twice := to[name]
		bad = bad || b == nil || twice
		to[name] = b
	}
	if !m.object(func(name string) {
		if name != "signatures" || m.kind() != '{' {
			add(out, name)
			return
		}
		signed := object{}
		m.object(func(user string) {
			if from(user) {
				add(signed, user)
			} else {
				m.skip()
			}
		})
		_, twice := out[name]
		bad, out[name] = bad || twice, pack(signed)
	}) || bad {
		return nil
	}
	return pack(out)
}
