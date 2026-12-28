package matrix

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/id"
)

const good = `{"type":"x.good","event_id":"$good","sender":"@owner:example.org","content":{"a":1}}`

// junk is a value of each kind, and what makes a parser stop.
var junk = []string{
	`null`, `true`, `-1`, `1e999`, `0.5`, `99999999999999999999999`, `""`, `"x"`, `"\ud800"`, "\"\xff\"", `[]`, `[1]`, `[null]`, `{}`, `{"a":1,"a":2}`,
	`{"a":"\ud800"}`, "{\"a\":\"\xff\"}", `{"\ud800":1}`, `{"a":null}`,
	deepObject, deepArray, // the last two
}

var (
	deepObject = strings.Repeat(`{"a":`, 9990) + "1" + strings.Repeat("}", 9990)
	deepArray  = strings.Repeat("[", 11000) + strings.Repeat("]", 11000)
)

// badEvents has each kind of value as an event, and in the place of each field.
func badEvents(kind, sender string) (list []string) {
	list = slices.Clone(junk)
	fields := map[string]string{"type": `"` + kind + `"`, "event_id": `"$bad"`, "sender": `"` + sender + `"`, "origin_server_ts": "1",
		"content": "{}", "unsigned": "{}", "redacts": `"$x"`, "room_id": `"!x:example.org"`, "x.other": "1", "msc4354_sticky": "null"}
	for name := range fields {
		for _, value := range junk {
			var parts []string
			for other, was := range fields {
				if other != name {
					parts = append(parts, fmt.Sprintf("%q:%s", other, was))
				}
			}
			parts = append(parts, fmt.Sprintf("%q:%s", name, value))
			list = append(list, "{"+strings.Join(parts, ",")+"}")
		}
	}
	return list
}

// badClient has a homeserver with this answer to all questions.
func badClient(t *testing.T) (c *Client, answer *string) {
	answer = new(string)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(*answer))
	}))
	t.Cleanup(server.Close)
	c = openTest(t, server.URL)
	c.pairing = &Pairing{Room: testRoom}
	return c, answer
}

// takes runs one batch, as Next does with a homeserver that answers all else.
func (c *Client) takes(t *testing.T) (b Batch, err error) {
	resp, err := c.http.SyncRequest(t.Context(), 0, "", "", false, "")
	if err != nil {
		return b, err
	}
	if resp.NextBatch != "next" {
		return b, fmt.Errorf("the token is %q", resp.NextBatch)
	}
	if err = c.saveKeys(t.Context(), resp); err != nil {
		return b, err
	}
	return c.read(t.Context(), resp, true)
}

var places = map[string]string{
	"to-device":            `"to_device":{"events":[%s,{"type":"m.room.encrypted","sender":"@owner:example.org","content":{}}]}`,
	"timeline":             `"rooms":{"join":{"` + testRoom + `":{"timeline":{"events":[%s,` + good + `]}}}}`,
	"state":                `"rooms":{"join":{"` + testRoom + `":{"state":{"events":[%s]},"timeline":{"events":[` + good + `]}}}}`,
	"timeline of another":  `"rooms":{"join":{"!other:example.org":{"timeline":{"events":[%s]}},"` + testRoom + `":{"timeline":{"events":[` + good + `]}}}}`,
	"invite":               `"rooms":{"invite":{"!other:example.org":{"invite_state":{"events":[%s]}}},"join":{"` + testRoom + `":{"timeline":{"events":[` + good + `]}}}}`,
	"left room":            `"rooms":{"leave":{"!other:example.org":{"timeline":{"events":[%s]}}}}`,
	"knock":                `"rooms":{"knock":{"!other:example.org":{"knock_state":{"events":[%s]}}}}`,
	"account data":         `"account_data":{"events":[%s]}`,
	"presence":             `"presence":{"events":[%s]}`,
	"account data, a room": `"rooms":{"join":{"` + testRoom + `":{"account_data":{"events":[%s]}}}}`,
	"ephemeral":            `"rooms":{"join":{"` + testRoom + `":{"ephemeral":{"events":[%s]}}}}`,
	"unread":               `"rooms":{"join":{"` + testRoom + `":{"unread_notifications":%s}}}`,
	"summary":              `"rooms":{"join":{"` + testRoom + `":{"summary":%s}}}`,
	"device list":          `"device_lists":{"changed":["@a:example.org",%s],"left":[%[1]s]}`,
	"device lists":         `"device_lists":%s`,
	"all changed":          `"device_lists":{"changed":%s}`,
	"count of keys":        `"device_one_time_keys_count":{"signed_curve25519":%s}`,
	"counts of keys":       `"device_one_time_keys_count":%s`,
	"fallback keys":        `"device_unused_fallback_key_types":%s`,
	"all to-device":        `"to_device":%s`,
	"all to-device events": `"to_device":{"events":%s}`,
	"rooms":                `"rooms":%s`,
	"all joined":           `"rooms":{"join":%s}`,
	"a joined room":        `"rooms":{"join":{"` + testRoom + `":%s}}`,
	"a timeline":           `"rooms":{"join":{"` + testRoom + `":{"timeline":%s}}}`,
	"timeline events":      `"rooms":{"join":{"` + testRoom + `":{"timeline":{"events":%s}}}}`,
	"limited":              `"rooms":{"join":{"` + testRoom + `":{"timeline":{"limited":%s,"prev_batch":%[1]s}}}}`,
	"a state":              `"rooms":{"join":{"` + testRoom + `":{"state":%s}}}`,
	"all invites":          `"rooms":{"invite":%s}`,
	"an invite":            `"rooms":{"invite":{"!other:example.org":%s}}`,
	"another field":        `"x":%s`,
}

// No value at any place of a sync stops the loop, and what is beside it arrives.
func TestBadSync(t *testing.T) {
	for place, form := range places {
		t.Run(place, func(t *testing.T) {
			t.Parallel()
			c, answer := badClient(t)
			all := junk
			if strings.Contains(form, `"events":[%s`) {
				all = badEvents("m.room.encrypted", "@stranger:example.org")
			}
			for _, bad := range all {
				*answer = `{"next_batch":"next",` + fmt.Sprintf(form, bad) + `}`
				b, err := c.takes(t)
				if err != nil {
					t.Fatalf("%.300s: %v", bad, err)
				}
				if strings.Contains(form, good) && place != "to-device" && !slices.ContainsFunc(b.Refused, func(r Refusal) bool { return r.Event == "$good" }) {
					t.Fatalf("%.300s: the good event is gone", bad)
				}
			}
		})
	}
}

// Events that the library reads can have any content. The work on them must not
// fail either: an error of the store ends the program, and the same batch comes
// again after the next start.
func TestStrangeContent(t *testing.T) {
	kinds := []string{"m.room.encrypted", "m.room.member", "m.room.encryption", "m.room.power_levels", "m.room.create", "m.room.join_rules",
		"m.room.history_visibility", "m.room.redaction", "m.room.message", "m.room_key", "m.forwarded_room_key", "m.room_key_request",
		"m.room_key.withheld", "org.matrix.room_key.withheld", "m.secret.request", "m.secret.send", "m.dummy", "m.key.verification.request",
		"m.room.tombstone", "m.room.name", "com.beeper.room_key.ack", "m.room_key_bundle", unreadable, ""}
	fields := []string{"algorithm", "ciphertext", "sender_key", "session_id", "device_id", "membership", "users", "events", "users_default",
		"creator", "additional_creators", "room_version", "predecessor", "join_rule", "allow", "history_visibility", "redacts", "rotation_period_ms",
		"rotation_period_msgs", "code", "reason", "room_id", "action", "third_party_invite", "displayname", "m.relates_to", "body", "msgtype"}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			c, answer := badClient(t)
			var contents []string
			for _, value := range junk {
				contents = append(contents, value)
				if value == deepObject || value == deepArray {
					continue // TestBadSync has them at each place
				}
				for _, field := range fields {
					contents = append(contents, fmt.Sprintf(`{"algorithm":"m.megolm.v1.aes-sha2",%q:%s}`, field, value))
					if kind == "m.room.encrypted" {
						contents = append(contents, fmt.Sprintf(`{"algorithm":"m.olm.v1.curve25519-aes-sha2",%q:%s}`, field, value))
					}
				}
			}
			own := string(c.mach.OwnIdentity().IdentityKey)
			for _, value := range append(junk, `{"type":0,"body":"x"}`, `{"type":1,"body":"AwoA"}`, `{"type":0,"body":""}`, `{"type":7,"body":"AwoA"}`, `{"type":"0"}`) {
				contents = append(contents, fmt.Sprintf(`{"algorithm":"m.olm.v1.curve25519-aes-sha2","sender_key":%q,"ciphertext":{%[1]q:%s}}`, own, value))
			}
			var all []string
			for i, content := range contents {
				for _, key := range []string{"", `"state_key":"",`, `"state_key":"@b\u0000:example.org",`} {
					all = append(all, fmt.Sprintf(`{"type":%q,"event_id":"$%d","sender":"@owner:example.org",%s"content":%s}`, kind, i, key, content))
				}
			}
			for part := range slices.Chunk(all, 1000) {
				list := strings.Join(part, ",")
				*answer = fmt.Sprintf(`{"next_batch":"next","to_device":{"events":[%s]},"rooms":{"join":{%q:{"state":{"events":[%[1]s]},"timeline":{"events":[%[1]s]}}},"invite":{"!i:example.org":{"invite_state":{"events":[%[1]s]}}}}}`, list, testRoom)
				if _, err := c.takes(t); err != nil {
					t.Fatal(err)
				}
				*answer = "[" + list + "]"
				if _, err := c.Look(t.Context(), testRoom); err != nil {
					t.Fatal("the members:", err)
				}
				if err := c.check(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// Who is in the room after a batch, and if somebody else had to do with it.
func TestWhoIsThere(t *testing.T) {
	c, answer := badClient(t)
	c.owner, c.http.UserID = "@owner:example.org", "@bot:example.org"
	member := func(user, how string) string {
		return fmt.Sprintf(`{"type":"m.room.member","event_id":"$%s%s","state_key":%[1]q,"sender":%[1]q,"content":{"membership":%[2]q}}`, user, how)
	}
	const (
		text   = `{"type":"m.room.encrypted","event_id":"$t","sender":"@owner:example.org","content":{}}`
		sealed = `{"type":"m.room.encryption","event_id":"$s","state_key":"","sender":"@owner:example.org","content":{"algorithm":"%s"}}`
	)
	timeline := func(events ...string) string { return fmt.Sprintf(places["timeline"], strings.Join(events, ",")) }
	owner, bot, x, y := "@owner:example.org", "@bot:example.org", "@x:example.org", "@y:example.org"
	for _, one := range []struct {
		what, sync          string
		room, third, onlyUs bool
		at                  int
	}{
		{"both come", timeline(member(bot, "join"), member(owner, "join")), true, false, true, 2},
		{"only a text", timeline(text), false, false, false, 0},
		{"a new name of the owner", timeline(text, member(owner, "join")), true, false, true, 2},
		{"one comes", timeline(member(x, "join")), true, true, false, 1},
		{"an invite", timeline(member(x, "invite"), text), true, true, false, 1},
		{"it is taken back", timeline(text, member(x, "leave"), text), true, true, true, 2},
		{"two come, and one goes", timeline(member(x, "join"), member(y, "join"), member(x, "leave")), true, true, false, 3},
		{"the other one is banned", timeline(member(y, "ban")), true, true, true, 1},
		{"one comes and goes", timeline(member(x, "join"), text, member(x, "leave")), true, true, true, 3},
		{"the same in the state", fmt.Sprintf(places["state"], member(x, "leave")), true, true, true, 0},
		{"the owner goes", timeline(member(owner, "leave")), true, true, false, 1},
		{"and comes back", timeline(member(owner, "join")), true, false, true, 1},
		{"the encryption", timeline(fmt.Sprintf(sealed, id.AlgorithmMegolmV1)), true, false, true, 1},
		{"another encryption", timeline(fmt.Sprintf(sealed, "x")), true, true, true, 1},
		{"a change with a fault", timeline(`{"type":"m.room.member","state_key":"@x:example.org","sender":"@x:example.org","content":"x"}`), true, true, false, 1},
	} {
		*answer = `{"next_batch":"next",` + one.sync + `}`
		b, err := c.takes(t)
		if err != nil {
			t.Fatal(one.what, err)
		}
		if b.Room != one.room || b.Third != one.third || b.OnlyUs != one.onlyUs || b.RoomAt != one.at {
			t.Errorf("%s: %v %v %v %d", one.what, b.Room, b.Third, b.OnlyUs, b.RoomAt)
		}
	}
}

// Tuwunel sends a change again, as state of the next batch. Only the very same event
// is no news.
func TestChangeThatComesAgain(t *testing.T) {
	const leaves = `{"type":"m.room.member","event_id":%q,"state_key":"@x:example.org","sender":"@x:example.org","content":{"membership":"leave"}}`
	c, answer := badClient(t)
	c.owner, c.http.UserID = "@owner:example.org", "@bot:example.org"
	c.mach.GetAccount().Shared = true
	next := func(place, event string, fails error) (third bool) {
		*answer = `{"next_batch":"next",` + fmt.Sprintf(places[place], fmt.Sprintf(leaves, event)) + `}`
		err := c.Next(t.Context(), 0, func(b Batch) error { third = b.Third; return fails })
		if !errors.Is(err, fails) {
			t.Fatal(err)
		}
		return third
	}
	full := errors.New("the disk is full")
	for _, one := range []struct {
		what, place, event string
		fails              error
		third              bool
	}{
		{"a change that could not be saved", "timeline", "$1", full, true},
		{"the same one, as state", "state", "$1", nil, true},
		{"again", "state", "$1", nil, false},
		{"another one", "state", "$2", nil, true},
		{"in the timeline", "timeline", "$2", nil, true},
		{"with no name", "state", "", nil, true},
		{"with no name again", "state", "", nil, true},
	} {
		if got := next(one.place, one.event, one.fails); got != one.third {
			t.Errorf("%s: %v", one.what, got)
		}
	}
}

// The homeserver writes the time of an event. JSON has no form for a year after 9999,
// and then the bridge could not save its state.
func TestTimeOfAnEvent(t *testing.T) {
	c, answer := badClient(t)
	c.owner = "@owner:example.org"
	for _, at := range []string{"1", "-1", "0", "1e3", "253402300800000", "253402300799999", "9223372036854775807", "-9223372036854775808", "-62135596800001"} {
		text := `{"type":"m.room.encrypted","event_id":"$e","sender":"@owner:example.org","origin_server_ts":` + at +
			`,"content":{"algorithm":"m.megolm.v1.aes-sha2","session_id":"` + strings.Repeat("a", 43) + `","ciphertext":"AwgAEpAB"}}`
		*answer = `{"next_batch":"next",` + fmt.Sprintf(places["timeline"], text) + `}`
		b, err := c.takes(t)
		if err != nil {
			t.Fatal(at, err)
		}
		if len(b.Refused) == 0 {
			t.Errorf("%s: the event is gone", at)
		}
		for _, r := range b.Refused {
			for _, when := range []time.Time{r.Time, r.Time.UTC(), r.Time.In(time.FixedZone("", 14*3600))} {
				if _, err = json.Marshal(when); err != nil {
					t.Errorf("%s: %v", at, err)
				}
			}
		}
	}
}

// What a fault can hide, and what it cannot be.
func TestWhatAFaultHides(t *testing.T) {
	c, answer := badClient(t)
	for what, one := range map[string]struct {
		event   string
		message bool // a message of the owner can be lost
		members bool // somebody can have come
	}{
		"nothing is known":           {`"x"`, true, true},
		"null":                       {`null`, true, true},
		"a message of the owner":     {`{"type":"m.room.encrypted","sender":"@owner:example.org","event_id":"$e","content":"x"}`, true, false},
		"with no sender":             {`{"type":"m.room.encrypted","sender":5,"content":{}}`, true, false},
		"a message of a stranger":    {`{"type":"m.room.encrypted","sender":"@x:example.org","content":"x"}`, false, false},
		"no type":                    {`{"type":5,"sender":"@owner:example.org","content":{}}`, true, true},
		"no type, of a stranger":     {`{"type":5,"sender":"@x:example.org","content":{}}`, false, true},
		"a message that is not used": {`{"type":"m.room.message","sender":"@owner:example.org","content":"x"}`, false, false},
		"a member":                   {`{"type":"m.room.member","state_key":"@x:example.org","sender":"@x:example.org","content":"x"}`, false, true},
		"a member with no name":      {`{"type":"m.room.member","state_key":5,"sender":"@owner:example.org","content":{}}`, false, true},
		"the encryption":             {`{"type":"m.room.encryption","state_key":"","sender":"@owner:example.org","content":[]}`, false, true},
		"another state":              {`{"type":"m.room.name","state_key":"","sender":"@owner:example.org","content":[]}`, false, false},
	} {
		*answer = `{"next_batch":"next",` + fmt.Sprintf(places["timeline"], one.event) + `}`
		b, err := c.takes(t)
		if err != nil {
			t.Fatal(what, err)
		}
		lost := slices.ContainsFunc(b.Refused, func(r Refusal) bool { return r.Reason == NotReadable })
		if lost != one.message || b.Room != one.members || b.Unreadable == 0 && (lost || b.Room) {
			t.Errorf("%s: a message is lost: %v, the members can be others: %v, %d counted", what, lost, b.Room, b.Unreadable)
		}
		if b.Room != (b.RoomAt > 0) {
			t.Errorf("%s: the place of the change is %d", what, b.RoomAt)
		}
		*answer = "[" + one.event + "]"
		if r, err := c.Look(t.Context(), testRoom); err != nil || slices.Contains(r.Members, "") != one.members && (one.members || strings.Contains(one.event, "state_key")) {
			t.Errorf("%s, in the state: %v, %v", what, r.Members, err)
		}
	}
	// the name of the event stays, for the word to the owner.
	*answer = `{"type":"m.room.encrypted","sender":"@owner:example.org","event_id":"$e","content":"x"}`
	if r, err := c.Read(t.Context(), "$e"); err != nil || r.Reason != NotReadable || r.Event != "$e" {
		t.Errorf("one event: %+v, %v", r, err)
	}
	// an invite that does not say whose it is.
	*answer = `{"next_batch":"next","rooms":{"invite":{"!i:example.org":{"invite_state":{"events":[{"type":"m.room.member","state_key":"@bot:example.org","sender":5,"content":{}}]}}}}}`
	if b, err := c.takes(t); err != nil || len(b.Invites) != 1 || b.Invites[0] != (Invite{Room: "!i:example.org"}) {
		t.Errorf("the invites: %+v, %v", b.Invites, err)
	}
}

func TestLongNames(t *testing.T) {
	c, answer := badClient(t)
	long := strings.Repeat("x", maxID+1)
	*answer = fmt.Sprintf(`{"next_batch":"next","rooms":{"invite":{"!%s":{}},"join":{%q:{"timeline":{"events":[{"type":"m.room.encrypted","sender":"@owner:example.org","event_id":"$%[1]s","content":"x"}]}}}}}`, long, testRoom)
	b, err := c.takes(t)
	if err != nil || len(b.Invites) != 0 || len(b.Refused) != 1 || b.Refused[0].Event != "" {
		t.Errorf("%+v, %v", b, err)
	}
}

// A device with a fault must not hide the others of the same person.
func TestBadKeys(t *testing.T) {
	c, answer := badClient(t)
	for _, bad := range badEvents("x", "@owner:example.org") {
		for _, form := range []string{
			`{"device_keys":{"@owner:example.org":{"BAD":%s,"GOOD":{"device_id":"GOOD"}}}}`,
			`{"device_keys":{"@owner:example.org":{"GOOD":{"device_id":"GOOD"}},"@x:example.org":%s}}`,
			`{"device_keys":{"@owner:example.org":{"GOOD":{"device_id":"GOOD"}}},"failures":%s,"master_keys":%[1]s}`,
			`{"device_keys":{"@owner:example.org":{"GOOD":{"device_id":"GOOD"}}},"master_keys":{"@owner:example.org":%s},"self_signing_keys":{"@owner:example.org":%[1]s}}`,
		} {
			*answer = fmt.Sprintf(form, bad)
			got, err := c.query(t.Context(), c.owner)
			if err != nil || got.DeviceKeys[c.owner][id.DeviceID("GOOD")].DeviceID != "GOOD" {
				t.Fatalf("%.300s: %v", *answer, err)
			}
		}
	}
}

// What is before the word of the pairing in one batch is old, with a key or not. The
// members count all the same.
func TestBeforeTheWord(t *testing.T) {
	c, answer := badClient(t)
	c.pairing.Word = "$word"
	one := `{"type":"m.room.encrypted","sender":"@owner:example.org","event_id":%q,"content":"x"}`
	*answer = fmt.Sprintf(`{"next_batch":"next",`+places["timeline"]+`}`, fmt.Sprintf(one+`,{"type":"m.room.member","state_key":"@x:example.org","content":{}},`+one+","+one, "$old", "$word", "$new"))
	b, err := c.takes(t)
	if err != nil || !b.Room || slices.ContainsFunc(b.Refused, func(r Refusal) bool { return r.Event == "$old" }) ||
		!slices.ContainsFunc(b.Refused, func(r Refusal) bool { return r.Event == "$new" }) {
		t.Errorf("%+v, %v", b, err)
	}
}

// When nobody can say what a list of devices or a gap was, the bot asks.
func TestInDoubtAsk(t *testing.T) {
	c, answer := badClient(t)
	for _, part := range []string{`"device_lists":5`, `"device_lists":{"changed":5}`, `"device_lists":{"changed":["@a:example.org",5]}`} {
		*answer = `{"next_batch":"next",` + part + `}`
		if resp, err := c.http.SyncRequest(t.Context(), 0, "", "", false, ""); err != nil || !slices.Contains(resp.DeviceLists.Changed, c.owner) {
			t.Errorf("%s: %v", part, err)
		}
	}
	for value, want := range map[string]bool{`"x"`: true, "5": true, "true": true, "false": false, "null": false} {
		*answer = fmt.Sprintf(`{"next_batch":"next",`+places["limited"]+`}`, value)
		if b, err := c.takes(t); err != nil || b.Gap != want {
			t.Errorf("limited %s: %v, %v", value, b.Gap, err)
		}
	}
}
