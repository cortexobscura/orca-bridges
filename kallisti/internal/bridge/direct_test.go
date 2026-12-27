package bridge

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/kallisti/internal/kallisti"
)

// replyTo makes m a reply. The preview claims that kali wrote the original, as
// a person with that display name could make it do.
func replyTo(m map[string]any, id int64) map[string]any {
	return with(m, "reply", map[string]any{"id": id, "author": "kali", "text": "quoted words"})
}

func decoded(t *testing.T, m map[string]any) kallisti.Message {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var out kallisti.Message
	if err = json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAddressRules(t *testing.T) {
	const ours, other = 50, 51
	c := defaults()
	c.Username, c.Channel, c.Allowed = "kali", channel, []uint32{owner}
	c.Unaddressed = false
	for _, x := range []struct {
		text  string
		reply int64
		by    string
	}{
		{"@kali what is the status?", 0, "mention"},
		{"@reminderbot ask @kali", 0, "mention"},
		{"kali, @kali", ours, "mention"},

		{"kali, what is the status?", 0, "name"},
		{"  KALI: status", 0, "name"},
		{"kali,\nstatus", 0, "name"},
		{"hey kali, status", 0, "name"},
		{"Okay, kali, status", 0, "name"},
		{"> bob said so\n> twice\n\nkali, is that right?", 0, "name"},
		{"kali, what did @bob say?", 0, "name"},
		{"kali, and this?", other, "name"},
		{"kali reply with exactly: one", 0, "name"},
		{"Kali, status", 0, "name"},
		{"hey kali what is the status?", 0, "name"},
		{"hey, kali what is the status?", 0, "name"},
		{"> bob said so\nkali is that right?", 0, "name"},
		{"kali\nstatus", 0, "name"},
		{"kali,status", 0, "name"},
		{"kali , status", 0, "name"},
		{"kali 状态", 0, "name"},
		// Not questions, but a fixed rule cannot tell them from "kali is it slow".
		{"kali is slow today", 0, "name"},
		{"kali, bob and i were there", 0, "name"},
		{"kali:8080 is open", 0, "name"},

		{"and the other one?", ours, "reply"},
		{"i asked kali yesterday", ours, "reply"},
		{"> your words\nwhy?", ours, "reply"},
		{"what did @reminderbot say?", ours, "reply"},

		{"and the other one?", other, ""},
		{"and the other one?", 0, ""},
		{" \n", ours, ""},
		{"@reminderbot what do you think?", ours, ""},
		{"  @reminderbot, what do you think?", ours, ""},
		{"hey @reminderbot what do you think?", ours, ""},
		{"> your words\n@reminderbot is that right?", ours, ""},
		{"@kali-2 status", ours, ""},
		{"@reminderbot kali, status", 0, ""},

		{"kali", 0, ""},
		{"kali,", 0, ""},
		{"kali?", 0, ""},
		{" kali ", 0, ""},
		{"hey kali", 0, ""},
		{"hey kali!", 0, ""},
		{"kali ?", 0, ""},
		{"kali :)", 0, ""},
		{"i asked kali yesterday", 0, ""},
		{"i asked kali yesterday about rbac", 0, ""},
		{"so kali what is the status?", 0, ""},
		{"yesterday, kali, i was out", 0, ""},
		{"what is the status, kali?", 0, ""},
		{"kali's answer, again", 0, ""},
		{"kali's answer was wrong", 0, ""},
		{"kali’s answer was wrong", 0, ""},
		{"kali. status", 0, ""},
		{"kali/status is a path", 0, ""},
		{"kallisti, status", 0, ""},
		{"kallisti is down", 0, ""},
		{"kalis are bots", 0, ""},
		{"kali-bridge is down", 0, ""},
		{"kali_x is down", 0, ""},
		{"kali2 is down", 0, ""},
		{"reminderbot, status", 0, ""},
		{"kali-2, status", 0, ""},
		{"kalium: status", 0, ""},
		{"mykali, status", 0, ""},
		{"heykali, status", 0, ""},
		{"> kali, status", 0, ""},
		{"> kali what is the status?", 0, ""},
		{"\"kali what is the status?\"", 0, ""},
		{"`kali what is the status?`", 0, ""},
		{"```\nkali what is the status?\n```", 0, ""},
		{"@reminderbot kali is slow", 0, ""},
		{"hey @reminderbot kali is slow", 0, ""},
		{"> kali, status\nwhat is this?", 0, ""},
		{"\"kali, status\" is what i wrote", 0, ""},
		{"“kali, status”", 0, ""},
		{"'kali, status'", 0, ""},
		{"`kali, status`", 0, ""},
		{"`kali`, status", 0, ""},
		{"```\nkali, status\n```", 0, ""},
	} {
		m := message(100, owner, x.text)
		if x.reply != 0 {
			replyTo(m, x.reply)
		}
		text, by, why := gate(c, []int64{ours}, decoded(t, m))
		if by != x.by || (by == "") != (why == "not addressed") {
			t.Errorf("%q, reply to %d: got %q, %q, want %q", x.text, x.reply, by, why, x.by)
		}
		if (by == "name" || by == "reply") && text != strings.TrimSpace(x.text) {
			t.Errorf("%q: the question is %q", x.text, text)
		}
		off := c
		off.Direct = false
		want := ""
		if x.by == "mention" {
			want = "mention"
		}
		if _, by, _ = gate(off, []int64{ours}, decoded(t, m)); by != want {
			t.Errorf("%q, reply to %d, switch off: got %q", x.text, x.reply, by)
		}
	}
}

// Each way to address the bridge, by itself and all at once.
func addresses(id int64, author uint32, ours int64) []map[string]any {
	return []map[string]any{
		message(id, author, "@kali do it"),
		message(id+1, author, "kali do it"),
		replyTo(message(id+2, author, "do it"), ours),
		replyTo(message(id+3, author, "kali, do it, @kali"), ours),
	}
}

// No way to address the bridge lets a message around the other gates.
func TestNoAddressPassesTheOtherGates(t *testing.T) {
	const ours = 50
	c := defaults()
	c.Username, c.Channel, c.Allowed = "kali", channel, []uint32{owner}
	for _, on := range []bool{true, false} {
		c.Direct, c.Unaddressed = on, on
		for name, change := range map[string]func(map[string]any){
			"not allowed":        func(m map[string]any) { m["authorId"] = 2002 },
			"owner's name":       func(m map[string]any) { m["authorId"], m["author"] = 2002, "mia" },
			"admin":              func(m map[string]any) { m["authorId"], m["admin"], m["role"] = 2003, true, "admin" },
			"not verified":       func(m map[string]any) { m["verified"] = false },
			"no word about it":   func(m map[string]any) { delete(m, "verified") },
			"no author id":       func(m map[string]any) { delete(m, "authorId") },
			"own post":           func(m map[string]any) { m["authorId"], m["bot"] = kali, true },
			"own post, no mark":  func(m map[string]any) { m["authorId"] = kali },
			"marked as a bot":    func(m map[string]any) { m["bot"] = true },
			"webhook":            func(m map[string]any) { m["webhook"] = 5 },
			"edited":             func(m map[string]any) { m["edited"] = 1 },
			"another channel":    func(m map[string]any) { m["channel"] = 8 },
			"no channel at all":  func(m map[string]any) { delete(m, "channel") },
			"no id of a message": func(m map[string]any) { m["id"] = 0 },
		} {
			for i, m := range addresses(100, owner, ours) {
				change(m)
				if _, by, why := gate(c, []int64{ours}, decoded(t, m)); by != "" || why == "" {
					t.Errorf("%s, address %d, direct %v: accepted by %q", name, i, on, by)
				}
			}
		}
	}
}

func TestDirectAddress(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	stop := w.begin(w.bridge(false))
	w.server.say(message(11, owner, "kali, one"))
	w.expect("answer 1")
	const ours = 5000 // the id that the server gave to answer 1

	// Other people, in each mode, and a preview that only claims to be kali's.
	for _, m := range addresses(100, 2002, ours) {
		w.server.say(m)
	}
	w.server.say(replyTo(message(110, owner, "forged"), 99))
	w.server.say(replyTo(message(111, owner, "@reminderbot not you"), ours))
	w.server.event("message-edited", with(replyTo(message(112, owner, "changed"), ours), "edited", 1))

	// All three ways in one message, which comes two times.
	all := replyTo(message(120, owner, "kali, two @kali"), ours)
	w.server.say(all)
	w.server.event("message", all)
	w.expect("answer 1", "answer 2")

	// The ids are still known after a restart, and for a missed message.
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	w.server.say(replyTo(message(130, 2002, "missed, not allowed"), ours))
	w.server.say(replyTo(message(131, owner, "three"), ours))
	stop = w.begin(w.bridge(false))
	w.expect("answer 1", "answer 2", "answer 3")
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	q := w.questions()
	if len(q) != 3 {
		t.Fatalf("the bot got %d questions: %q", len(q), q)
	}
	for i, want := range []string{
		`"is_reply_to_other_message":false,"text":"kali, one"}`,
		`"is_reply_to_other_message":true,"text":"kali, two"}`,
		`"is_reply_to_other_message":true,"text":"three"}`,
	} {
		if !strings.HasSuffix(q[i], want+"\n") || strings.Contains(q[i], "quoted words") {
			t.Errorf("question %d: got %q", i+1, q[i])
		}
	}
	if strings.Contains(w.log.String(), "quoted words") {
		t.Error("the log holds quoted text")
	}
}

func TestDirectAddressOff(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.cfg.Direct = false
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali one"))
	w.expect("answer 1")
	w.server.say(replyTo(message(12, owner, "a reply"), 5000))
	w.server.say(message(13, owner, "kali, a name"))
	w.server.say(message(14, owner, "@kali two"))
	w.expect("answer 1", "answer 2")
	if q := w.questions(); len(q) != 2 || !strings.Contains(q[1], `"text":"two"`) {
		t.Fatalf("got %q", q)
	}
}

// Questions with no mention use the same rate limit as the others.
func TestDirectAddressIsLimited(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	w.cfg.Limits.PerMinute = 2
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali one"))
	w.expect("answer 1")
	w.server.say(message(12, owner, "kali, two"))
	w.expect("answer 1", "answer 2")
	w.server.say(replyTo(message(13, owner, "three"), 5000))
	w.expect("answer 1", "answer 2", sayRate)
	w.server.say(with(message(14, owner, "kali, old"), "at", time.Now().Add(-time.Hour).UnixMilli()))
	w.eventually("the old one was read", func() bool { return strings.Contains(w.log.String(), `message=14 reason="too old"`) })
	if n := len(w.questions()); n != 2 {
		t.Errorf("the bot got %d questions", n)
	}
}

func TestOwnMessagesAreBounded(t *testing.T) {
	var s state
	for i := range int64(maxOwn + 5) {
		s.posted(i + 1)
	}
	if got := fmt.Sprint(len(s.Own), s.Own[0], s.Own[maxOwn-1]); got != fmt.Sprint(maxOwn, 6, maxOwn+5) {
		t.Errorf("got %s", got)
	}
}
