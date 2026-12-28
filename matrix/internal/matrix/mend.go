package matrix

import (
	"bytes"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"io"
	"net/http"
	"strconv"
	"strings"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
)

// The library reads an answer as a whole, and one event in it that it cannot read
// makes all of it fail. The homeserver sends such an event again until the token
// after it is saved. A stranger with any account can send one to the device of the
// bot. So the bot reads each answer first, takes out what the library cannot read,
// and hands on only the parts that the bridge uses.
//
// An event that could have been a message of the owner, or could say who is in the
// room, leaves a stand-in with the type unreadable. So nobody can hide one of these
// behind a fault.

const (
	unreadable = "orca.unreadable"
	// maxDepth is how deep a value can be. The parsers have a limit for the whole
	// answer, and one event must not reach it.
	maxDepth = 200
	// maxAnswer is the limit of the library too.
	maxAnswer = 512 << 20
)

type (
	raw    = jsonv1.RawMessage
	object = map[string]raw
)

// mended changes the answers that have events or keys of other people in them.
type mended struct{ owner string }

func (m mended) RoundTrip(ask *http.Request) (*http.Response, error) {
	r, err := http.DefaultTransport.RoundTrip(ask)
	if err != nil {
		return nil, err
	}
	mend := mender(ask.URL.Path, m.owner)
	if mend == nil || r.StatusCode != http.StatusOK {
		return r, nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxAnswer))
	_ = r.Body.Close()
	if err != nil {
		return nil, err
	}
	body = mend(shallow(body))
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return r, nil
}

// mender returns nil for an answer that nobody but the homeserver writes.
func mender(path, owner string) func([]byte) []byte {
	m := mending{owner}
	switch {
	case strings.HasSuffix(path, "/sync"):
		return m.sync
	case strings.HasSuffix(path, "/keys/query"):
		return m.keys
	case !strings.Contains(path, "/rooms/"):
		return nil
	case strings.HasSuffix(path, "/messages"):
		return func(b []byte) []byte {
			all := fields(b)
			if all == nil {
				return b
			}
			return pack(map[string]any{"start": text(all["start"]), "end": text(all["end"]), "chunk": m.events(all["chunk"])}, b)
		}
	case strings.HasSuffix(path, "/state"):
		return func(b []byte) []byte {
			if elements(b) == nil {
				return b
			}
			// the library panics when an event has no state_key, and makes a wrong query
			// when nobody was ever in the room.
			list := []raw{raw(`{"type":"m.room.member","state_key":"","content":{"membership":"leave"}}`)}
			for _, one := range m.events(b) {
				if none(fields(one)["state_key"]) {
					one = raw(`{"type":"` + unreadable + `","state_key":"","content":{}}`)
				}
				list = append(list, one)
			}
			return pack(list, b)
		}
	case strings.Contains(path, "/event/"):
		return func(b []byte) []byte {
			if list := m.event(b); len(list) > 0 {
				return pack(list[len(list)-1], b)
			}
			return b
		}
	}
	return nil
}

// shallow puts null in the place of each value that is too deep.
func shallow(b []byte) []byte {
	out := make([]byte, 0, len(b))
	depth, inside, escaped := 0, false, false
	for _, c := range b {
		opens, closes := !inside && (c == '{' || c == '['), !inside && (c == '}' || c == ']')
		if opens {
			if depth++; depth == maxDepth+1 {
				out = append(out, "null"...)
			}
		}
		if depth <= maxDepth {
			out = append(out, c)
		}
		if closes {
			depth--
		}
		switch {
		case escaped:
			escaped = false
		case inside && c == '\\':
			escaped = true
		case c == '"':
			inside = !inside
		}
	}
	return out
}

// fields returns nil for anything but an object. Of two fields with one name the
// last one counts.
func fields(b raw) (o object) {
	if jsonv1.Unmarshal(b, &o) != nil {
		return nil
	}
	return o
}

// elements returns nil for anything but an array.
func elements(b raw) (list []raw) {
	if jsonv1.Unmarshal(b, &list) != nil {
		return nil
	}
	return list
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

func pack(v any, or []byte) []byte {
	b, err := jsonv1.Marshal(v)
	if err != nil {
		return or
	}
	return b
}

type mending struct{ owner string }

// event returns the event itself, or what must stand in its place: nothing, or one
// or two that say what it could have been.
func (m mending) event(b raw) []raw {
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
		return pack(more, nil)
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

func (m mending) events(b raw) []raw {
	list := []raw{}
	if none(b) {
		return list
	}
	all := elements(b)
	if all == nil {
		return m.event(b)
	}
	for _, one := range all {
		list = append(list, m.event(one)...)
	}
	return list
}

// inside is the list of events in a part of a room.
func (m mending) inside(b raw) []raw {
	if all := fields(b); all != nil || none(b) {
		return m.events(all["events"])
	}
	return m.event(b)
}

func (m mending) sync(b []byte) []byte {
	all := fields(b)
	if all == nil {
		return b
	}
	out := map[string]any{"next_batch": text(all["next_batch"])}

	// a stand-in here only says that there was something.
	private := []raw{}
	for _, one := range elements(fields(all["to_device"])["events"]) {
		if !reads[event.Event](one) {
			one = raw(`{"type":"` + unreadable + `","content":{}}`)
		}
		private = append(private, one)
	}
	out["to_device"] = map[string]any{"events": private}

	lists := fields(all["device_lists"])
	changed := []string{}
	for _, one := range elements(lists["changed"]) {
		if user := text(one); user != "" {
			changed = append(changed, user)
		} else {
			changed = append(changed, m.owner)
		}
	}
	if !none(all["device_lists"]) && lists == nil || !none(lists["changed"]) && elements(lists["changed"]) == nil {
		changed = append(changed, m.owner) // a new question is right in any case
	}
	out["device_lists"] = map[string]any{"changed": changed}

	if count := all["device_one_time_keys_count"]; reads[mautrix.OTKCount](count) {
		out["device_one_time_keys_count"] = count
	}

	rooms := fields(all["rooms"])
	join, invite, leave := map[string]any{}, map[string]any{}, map[string]any{}
	for name, b := range fields(rooms["join"]) {
		room := fields(b)
		if room == nil && !none(b) {
			join[name] = map[string]any{"timeline": map[string]any{"events": m.event(b)}}
			continue
		}
		line := fields(room["timeline"])
		limited := !none(line["limited"]) && string(line["limited"]) != "false"
		one := map[string]any{
			"state": map[string]any{"events": m.inside(room["state"])},
			"timeline": map[string]any{
				"limited": limited, "prev_batch": text(line["prev_batch"]), "events": m.inside(room["timeline"]),
			},
		}
		if !none(room["state_after"]) {
			one["state_after"] = map[string]any{} // saveKeys refuses it
		}
		join[name] = one
	}
	for name, b := range fields(rooms["invite"]) {
		invite[name] = map[string]any{"invite_state": map[string]any{"events": m.inside(fields(b)["invite_state"])}}
	}
	for name := range fields(rooms["leave"]) {
		leave[name] = map[string]any{}
	}
	out["rooms"] = map[string]any{"join": join, "invite": invite, "leave": leave}
	return pack(out, b)
}

// keys takes out the devices and the keys that the library cannot read. A device
// that is taken out counts as one that is not there.
func (m mending) keys(b []byte) []byte {
	all := fields(b)
	if all == nil {
		return b
	}
	out := map[string]any{}
	if failed := all["failures"]; reads[map[string]any](failed) {
		out["failures"] = failed
	}
	devices := map[string]object{}
	for user, b := range fields(all["device_keys"]) {
		devices[user] = object{}
		for name, one := range fields(b) {
			if reads[mautrix.DeviceKeys](one) {
				devices[user][name] = one
			}
		}
	}
	out["device_keys"] = devices
	for _, kind := range []string{"master_keys", "self_signing_keys", "user_signing_keys"} {
		good := object{}
		for user, one := range fields(all[kind]) {
			if reads[mautrix.CrossSigningKeys](one) {
				good[user] = one
			}
		}
		out[kind] = good
	}
	return pack(out, b)
}
