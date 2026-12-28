package matrixtest

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

type obj = map[string]any

// server is a homeserver for tests that run with no network. It has what the
// proofs need, and trusts everyone. Tuwunel is what counts, see docs/facts.md.
type server struct {
	lock    sync.Mutex
	pos     int
	next    int
	devices map[string]*device // by token
	users   map[string]*user
	rooms   map[string]*room
	sent    map[string]string // transaction of a device, to its event
}

type user struct {
	password string
	keys     map[string]obj // of the devices
	cross    map[string]obj // master_key and so on
	changed  int
}

type device struct {
	user, id string
	once     map[string]obj
	inbox    []stamped
}

type stamped struct {
	pos int
	evt obj
}

type room struct {
	events  []stamped
	state   map[string]obj // type and state key
	joined  map[string]int // user, since
	invited map[string]int
	left    map[string]int
}

// maxLine is how many events of a room one sync has at most. The rest is a gap.
const maxLine = 20

// NewServer starts a homeserver in this process for example.org.
func NewServer() *httptest.Server {
	return httptest.NewServer(&server{
		devices: map[string]*device{}, users: map[string]*user{}, rooms: map[string]*room{}, sent: map[string]string{},
	})
}

func (s *server) id(prefix string) string {
	s.next++
	return fmt.Sprintf("%s%d", prefix, s.next)
}

func str(o obj, key string) string { v, _ := o[key].(string); return v }
func sub(o obj, key string) obj    { v, _ := o[key].(obj); return v }

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, _ := strings.CutPrefix(r.URL.Path, "/_matrix/client/")
	_, path, _ = strings.Cut(path, "/") // the version
	p := strings.Split(path, "/")
	body := obj{}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body)
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")

	if p[0] == "sync" {
		s.sync(w, r, token)
		return
	}
	s.lock.Lock()
	defer s.lock.Unlock()
	d := s.devices[token]
	if d == nil && p[0] != "register" && p[0] != "login" {
		fail(w, http.StatusUnauthorized, "M_UNKNOWN_TOKEN")
		return
	}
	var out any
	switch p[0] {
	case "register", "login":
		out = s.enter(p[0], body)
	case "keys":
		out = s.keyCall(d, strings.Join(p[1:], "/"), body)
	case "sendToDevice":
		s.toDevice(d, p[1], sub(body, "messages"))
		out = obj{}
	case "logout":
		s.remove(token)
		out = obj{}
	case "createRoom":
		out = s.create(d, body)
	case "devices":
		out = s.deviceCall(d, r, p, body)
	case "joined_rooms":
		in := []string{}
		for name, room := range s.rooms {
			if _, joined := room.joined[d.user]; joined {
				in = append(in, name)
			}
		}
		out = obj{"joined_rooms": in}
	case "rooms":
		out = s.roomCall(d, r, s.rooms[p[1]], p, body)
	}
	if out == askPassword {
		reply(w, http.StatusUnauthorized, obj{"session": "one", "flows": []obj{{"stages": []string{"m.login.password"}}}})
		return
	}
	if out == tooLarge {
		fail(w, http.StatusRequestEntityTooLarge, "M_TOO_LARGE")
		return
	}
	if out == nil {
		fail(w, http.StatusForbidden, "M_FORBIDDEN")
		return
	}
	reply(w, http.StatusOK, out)
}

func reply(w http.ResponseWriter, code int, out any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(out)
}

func fail(w http.ResponseWriter, code int, name string) {
	reply(w, code, obj{"errcode": name, "error": name})
}

func (s *server) enter(how string, body obj) any {
	name := str(body, "username")
	if how == "login" {
		name = str(sub(body, "identifier"), "user")
	}
	full := name
	if !strings.HasPrefix(name, "@") {
		full = "@" + name + ":example.org"
	}
	u := s.users[full]
	if how == "register" && u == nil {
		u = &user{password: str(body, "password"), keys: map[string]obj{}, cross: map[string]obj{}}
		s.users[full] = u
	} else if how == "register" || u == nil || u.password != str(body, "password") {
		return nil
	}
	token, id := s.id("a-long-token"), str(body, "device_id")
	if id == "" {
		id = s.id("DEVICE")
	}
	d := &device{user: full, id: id, once: map[string]obj{}}
	for old, other := range s.devices {
		if other.user == full && other.id == id {
			d = other // a new token for the same device, and the old one is gone
			delete(s.devices, old)
		}
	}
	s.devices[token] = d
	return obj{"user_id": full, "device_id": id, "access_token": token}
}

// remove ends a login. The homeserver forgets the keys of the device with it.
func (s *server) remove(token string) {
	d := s.devices[token]
	delete(s.devices, token)
	u := s.users[d.user]
	delete(u.keys, d.id)
	s.pos++
	u.changed = s.pos
}

func (s *server) deviceCall(d *device, r *http.Request, p []string, body obj) any {
	all := []obj{}
	for token, other := range s.devices {
		if other.user != d.user {
			continue
		}
		if r.Method == http.MethodDelete && other.id == p[1] {
			if str(sub(body, "auth"), "password") != s.users[d.user].password {
				return askPassword
			}
			s.remove(token)
			return obj{}
		}
		all = append(all, obj{"device_id": other.id})
	}
	if r.Method == http.MethodDelete {
		return nil
	}
	return obj{"devices": all}
}

// askPassword is the answer to a call that needs the password.
const askPassword = "password"

const (
	// maxEvent is the limit of a homeserver, less what it adds to an event.
	maxEvent = 65_000
	tooLarge = "too large"
)

func (s *server) keyCall(d *device, call string, body obj) any {
	u := s.users[d.user]
	touch := func() { s.pos++; u.changed = s.pos }
	switch call {
	case "upload":
		if keys := sub(body, "device_keys"); keys != nil {
			u.keys[d.id] = keys
			touch()
		}
		for name, key := range sub(body, "one_time_keys") {
			d.once[name], _ = key.(obj)
		}
		return obj{"one_time_key_counts": obj{"signed_curve25519": len(d.once)}}
	case "device_signing/upload":
		// only the first identity needs no password, as on tuwunel.
		if u.cross["master_key"] != nil && str(sub(body, "auth"), "password") != u.password {
			return askPassword
		}
		for _, name := range []string{"master_key", "self_signing_key", "user_signing_key"} {
			if key := sub(body, name); key != nil {
				u.cross[name] = key
			}
		}
		touch()
		return obj{}
	case "signatures/upload":
		for owner, things := range body {
			o := s.users[owner]
			all, _ := things.(obj)
			for name, signed := range all {
				thing := o.keys[name]
				if thing == nil {
					thing = o.cross["master_key"]
				}
				merge(thing, signed.(obj))
			}
			s.pos++
			o.changed = s.pos
		}
		return obj{}
	case "query":
		out := obj{"device_keys": obj{}, "master_keys": obj{}, "self_signing_keys": obj{}, "user_signing_keys": obj{}}
		for name := range sub(body, "device_keys") {
			o := s.users[name]
			if o == nil {
				continue
			}
			sub(out, "device_keys")[name] = o.keys
			for from, to := range map[string]string{
				"master_key": "master_keys", "self_signing_key": "self_signing_keys", "user_signing_key": "user_signing_keys",
			} {
				if o.cross[from] != nil {
					sub(out, to)[name] = o.cross[from]
				}
			}
		}
		return out
	case "claim":
		out := obj{}
		for name, wanted := range sub(body, "one_time_keys") {
			got := obj{}
			for _, other := range s.devices {
				if _, asked := wanted.(obj)[other.id]; !asked || other.user != name {
					continue
				}
				for id, key := range other.once {
					got[other.id] = obj{id: key}
					delete(other.once, id)
					break
				}
			}
			out[name] = got
		}
		return obj{"one_time_keys": out}
	}
	return nil
}

func merge(thing, signed obj) {
	all := sub(thing, "signatures")
	if all == nil {
		all = obj{}
		thing["signatures"] = all
	}
	for who, sigs := range sub(signed, "signatures") {
		if sub(all, who) == nil {
			all[who] = obj{}
		}
		maps.Copy(sub(all, who), sigs.(obj))
	}
}

func (s *server) toDevice(from *device, kind string, messages obj) {
	s.pos++
	for name, list := range messages {
		for _, d := range s.devices {
			for _, to := range []string{d.id, "*"} {
				if content, found := list.(obj)[to]; found && d.user == name {
					d.inbox = append(d.inbox, stamped{s.pos, obj{"type": kind, "sender": from.user, "content": content}})
				}
			}
		}
	}
}

func (s *server) create(d *device, body obj) any {
	id := "!" + s.id("room") + ":example.org"
	r := &room{state: map[string]obj{}, joined: map[string]int{}, invited: map[string]int{}, left: map[string]int{}}
	s.rooms[id] = r
	s.add(r, d.user, "m.room.create", new(""), obj{"room_version": "11"})
	s.member(r, d.user, d.user, "join")
	for _, one := range list(body["initial_state"]) {
		o := one.(obj)
		s.add(r, d.user, str(o, "type"), new(str(o, "state_key")), sub(o, "content"))
	}
	for _, name := range list(body["invite"]) {
		s.member(r, d.user, name.(string), "invite")
	}
	return obj{"room_id": id}
}

func list(v any) []any { l, _ := v.([]any); return l }

func (s *server) add(r *room, from, kind string, key *string, content obj) string {
	s.pos++
	id := "$" + s.id("event")
	evt := obj{"event_id": id, "type": kind, "sender": from, "content": content, "origin_server_ts": time.Now().UnixMilli()}
	if key != nil {
		evt["state_key"] = *key
		r.state[kind+"|"+*key] = evt
	}
	r.events = append(r.events, stamped{s.pos, evt})
	return id
}

func (s *server) member(r *room, from, who, how string) {
	s.add(r, from, "m.room.member", &who, obj{"membership": how})
	delete(r.joined, who)
	delete(r.invited, who)
	delete(r.left, who)
	switch how {
	case "join":
		r.joined[who] = s.pos
	case "invite":
		r.invited[who] = s.pos
	default:
		r.left[who] = s.pos
	}
}

func (s *server) roomCall(d *device, req *http.Request, r *room, p []string, body obj) any {
	if r == nil || len(p) < 3 {
		return nil
	}
	_, in := r.joined[d.user]
	_, asked := r.invited[d.user]
	if !in && (!asked || (p[2] != "join" && p[2] != "leave")) {
		return nil
	}
	switch p[2] {
	case "join", "leave":
		s.member(r, d.user, d.user, p[2])
		return obj{"room_id": p[1]}
	case "invite":
		s.member(r, d.user, str(body, "user_id"), "invite")
		return obj{}
	case "kick":
		s.member(r, d.user, str(body, "user_id"), "leave")
		return obj{}
	case "ban":
		s.member(r, d.user, str(body, "user_id"), "ban")
		return obj{}
	case "upgrade":
		// the same people are not in the new room.
		first := []any{}
		if sealed := r.state["m.room.encryption|"]; sealed != nil {
			first = append(first, sealed)
		}
		next := s.create(d, obj{"initial_state": first}).(obj)["room_id"].(string)
		s.add(r, d.user, "m.room.tombstone", new(""), obj{"body": "replaced", "replacement_room": next})
		return obj{"replacement_room": next}
	case "redact":
		for _, e := range r.events {
			if str(e.evt, "event_id") == p[3] {
				e.evt["content"] = obj{}
				e.evt["unsigned"] = obj{"redacted_because": obj{"type": "m.room.redaction", "sender": d.user}}
			}
		}
		return obj{"event_id": s.add(r, d.user, "m.room.redaction", nil, obj{"redacts": p[3]})}
	case "send":
		if b, err := json.Marshal(body); err != nil || len(b) > maxEvent {
			return tooLarge
		}
		transaction := d.id + "|" + p[4]
		if s.sent[transaction] == "" {
			s.sent[transaction] = s.add(r, d.user, p[3], nil, body)
		}
		return obj{"event_id": s.sent[transaction]}
	case "state":
		if req.Method == http.MethodGet {
			return slices.Collect(maps.Values(r.state))
		}
		return obj{"event_id": s.add(r, d.user, p[3], new(strings.Join(p[4:], "")), body)}
	case "event":
		for _, e := range r.events {
			if str(e.evt, "event_id") != p[3] {
				continue
			}
			evt := maps.Clone(e.evt)
			for transaction, event := range s.sent {
				if name, mine := strings.CutPrefix(transaction, d.id+"|"); mine && event == p[3] {
					evt["unsigned"] = obj{"transaction_id": name}
				}
			}
			return evt
		}
	case "messages":
		return r.messages(req.URL.Query())
	}
	return nil
}

// messages reads backwards, from a token up to another one.
func (r *room) messages(q url.Values) obj {
	from, to, limit := math.MaxInt, 0, 10
	_, _ = fmt.Sscanf(q.Get("from"), "s%d", &from)
	_, _ = fmt.Sscanf(q.Get("to"), "s%d", &to)
	_, _ = fmt.Sscanf(q.Get("limit"), "%d", &limit)
	all := []obj{}
	for _, e := range slices.Backward(r.events) {
		if e.pos > from || e.pos <= to {
			continue
		}
		if len(all) == limit {
			return obj{"chunk": all, "start": q.Get("from"), "end": fmt.Sprintf("s%d", e.pos)}
		}
		all = append(all, e.evt)
	}
	return obj{"chunk": all, "start": q.Get("from")}
}

func (s *server) sync(w http.ResponseWriter, r *http.Request, token string) {
	var since, wait int
	_, _ = fmt.Sscanf(r.URL.Query().Get("since"), "s%d", &since)
	_, _ = fmt.Sscanf(r.URL.Query().Get("timeout"), "%d", &wait)
	for end := time.Now().Add(time.Duration(wait) * time.Millisecond); ; time.Sleep(10 * time.Millisecond) {
		s.lock.Lock()
		d := s.devices[token]
		if d == nil {
			s.lock.Unlock()
			fail(w, http.StatusUnauthorized, "M_UNKNOWN_TOKEN")
			return
		}
		out, news := s.since(d, since)
		if news || since == 0 || time.Now().After(end) || r.Context().Err() != nil {
			reply(w, http.StatusOK, out)
			s.lock.Unlock()
			return
		}
		s.lock.Unlock()
	}
}

func (s *server) since(d *device, since int) (out obj, news bool) {
	// a client that comes with a token has what came before it.
	d.inbox = slices.DeleteFunc(d.inbox, func(e stamped) bool { return e.pos <= since })
	inbox := []obj{}
	for _, e := range d.inbox {
		inbox = append(inbox, e.evt)
	}
	changed := []string{}
	for name, u := range s.users {
		if u.changed > since {
			changed = append(changed, name)
		}
	}
	join, invite, leave := obj{}, obj{}, obj{}
	for id, r := range s.rooms {
		if at := r.invited[d.user]; at > since {
			invite[id] = obj{"invite_state": obj{"events": []obj{r.state["m.room.member|"+d.user]}}}
		}
		if at := r.left[d.user]; at > since && since > 0 {
			leave[id] = obj{"timeline": obj{"events": []obj{r.state["m.room.member|"+d.user]}}}
		}
		at, in := r.joined[d.user]
		if !in {
			continue
		}
		from, state := since, []obj{}
		if at > since {
			from, state = at-1, slices.Collect(maps.Values(r.state))
		}
		line, limited, back := []obj{}, false, 0
		for _, e := range slices.Backward(r.events) {
			if e.pos <= from {
				// tuwunel does this too: a change of the room that ended the last batch
				// comes again as state, although the client has it.
				if _, ok := e.evt["state_key"]; ok && at <= since {
					state = append(state, e.evt)
				}
				break
			}
			if len(line) == maxLine {
				limited, back = true, e.pos
				break
			}
			line = append(line, e.evt)
		}
		slices.Reverse(line)
		if len(line) > 0 {
			timeline := obj{"events": line, "limited": limited}
			if limited {
				timeline["prev_batch"] = fmt.Sprintf("s%d", back)
			}
			join[id] = obj{"state": obj{"events": state}, "timeline": timeline}
		}
	}
	return obj{
		"next_batch": fmt.Sprintf("s%d", s.pos), "to_device": obj{"events": inbox},
		"device_lists": obj{"changed": changed}, "rooms": obj{"join": join, "invite": invite, "leave": leave},
		"device_one_time_keys_count": obj{"signed_curve25519": len(d.once)},
	}, len(inbox)+len(changed)+len(join)+len(invite)+len(leave) > 0
}
