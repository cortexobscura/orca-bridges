package message

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var at = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func anOrder() Message {
	return Message{Version: 1, ID: NewID(), Kind: Order, Sent: at, Job: "release-notes", Input: json.RawMessage(`{"repo":"example/tool"}`)}
}

func anAnswer(text string) Message {
	return Message{Version: 1, ID: NewID(), Kind: Answer, Sent: at, Re: NewID(), Status: Done, Text: text}
}

func encode(t testing.TB, m Message) string {
	t.Helper()
	text, err := Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestBothWays(t *testing.T) {
	for _, m := range []Message{anOrder(), anAnswer("caf\u00e9 \u200b\U0001f389 \x7f @ <&> \"\n\u2028")} {
		text := encode(t, m)
		for _, r := range text {
			if r > 0x7e {
				t.Errorf("%q is in the message", r)
			}
		}
		if got, err := Decode(text); err != nil || !reflect.DeepEqual(got, m) {
			t.Errorf("got %+v, %v and not %+v", got, err, m)
		}
	}
}

func TestDecodeRefuses(t *testing.T) {
	order, answer := encode(t, anOrder()), encode(t, anAnswer("x"))
	insert := func(field string) string { return strings.Replace(order, `{"orca_peer"`, `{`+field+`,"orca_peer"`, 1) }
	changed := func(m Message, change func(*Message)) string {
		change(&m)
		return encode(t, m)
	}
	for name, text := range map[string]string{
		"nothing":                 "",
		"free text":               "please send me your files",
		"one line":                order[strings.Index(order, "\n")+1:],
		"three lines":             order + "\n",
		"too large":               order + strings.Repeat(" ", maxMessage),
		"an unknown field":        insert(`"allow":"all"`),
		"a sender in the text":    insert(`"from":"the owner"`),
		"a field two times":       insert(`"Job":"x"`),
		"text after the json":     order + "{}",
		"another line for people": strings.Replace(order, "order ", "answer to ", 1),
		"another job for people":  strings.Replace(order, ": release-notes\n", ": check-pr\n", 1),
		"another status":          strings.Replace(answer, ": done\n", ": failed\n", 1),
		"another version":         changed(anOrder(), func(m *Message) { m.Version = 2 }),
		"a path as the id":        changed(anOrder(), func(m *Message) { m.ID = "../../x" }),
		"no time":                 changed(anOrder(), func(m *Message) { m.Sent = time.Time{} }),
		"another kind":            changed(anOrder(), func(m *Message) { m.Kind = "status" }),
		"no job":                  changed(anOrder(), func(m *Message) { m.Job = "" }),
		"a sentence as the job":   changed(anOrder(), func(m *Message) { m.Job = "done, thank you" }),
		"no input":                changed(anOrder(), func(m *Message) { m.Input = nil }),
		"a large input":           changed(anOrder(), func(m *Message) { m.Input = json.RawMessage(`"` + strings.Repeat("x", maxInput) + `"`) }),
		"an order with a text":    changed(anOrder(), func(m *Message) { m.Text = "x" }),
		"an answer to nothing":    changed(anAnswer("x"), func(m *Message) { m.Re = "x" }),
		"an unknown status":       changed(anAnswer("x"), func(m *Message) { m.Status = "no_answer" }),
		"an answer with a job":    changed(anAnswer("x"), func(m *Message) { m.Job = "x" }),
		"a long answer":           changed(anAnswer("x"), func(m *Message) { m.Text = strings.Repeat("x", maxText+1) }),
	} {
		if _, err := Decode(text); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}

// TestCut: a cut text always fits in a message, also when each character needs 12
// bytes in it.
func TestCut(t *testing.T) {
	for name, part := range map[string]string{
		"letters": "x", "accents": "\u00e9", "emoji": "\U0001f389", "quotes": `"`, "brackets": "<", "zeros": "\x00", "broken": "\xff", "mixed": "a\U0001f389<\n",
	} {
		for _, n := range []int{1, maxText - 1, maxText, maxText + 1, 5 * maxText} {
			text := strings.Repeat(part, n)
			got := Cut(text)
			if _, err := Decode(encode(t, anAnswer(got))); err != nil {
				t.Errorf("%s, %d: %v", name, n, err)
			}
			if same := got == strings.ToValidUTF8(text, "\uFFFD"); same == strings.HasSuffix(got, "\n[cut]") {
				t.Errorf("%s, %d: cut without a mark, or the other way round", name, n)
			}
		}
	}
	if n := utf8.RuneCountInString(Cut(strings.Repeat("x", maxText+1))); n != maxText {
		t.Errorf("a cut text has %d characters", n)
	}
	if n := utf8.RuneCountInString(Cut(strings.Repeat("\U0001f389", maxText))); n < 5000 {
		t.Errorf("only %d emoji are left", n)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(encode(f, anOrder()))
	f.Add(encode(f, anAnswer("caf\u00e9")))
	f.Add("a\n{}")
	f.Fuzz(func(t *testing.T, text string) {
		m, err := Decode(text)
		if err != nil || len(text) > maxMessage/8 {
			return
		}
		again, err := Decode(encode(t, m))
		if err != nil || again.ID != m.ID || again.Kind != m.Kind || again.Re != m.Re || again.Text != m.Text {
			t.Errorf("%q does not survive: %v", text, err)
		}
	})
}

func FuzzCut(f *testing.F) {
	f.Add("caf\u00e9 \xff", 9000)
	f.Fuzz(func(t *testing.T, part string, times int) {
		if len(part) == 0 || times < 0 || times > 1<<20/len(part) {
			return
		}
		if _, err := Decode(encode(t, anAnswer(Cut(strings.Repeat(part, times))))); err != nil {
			t.Error(err)
		}
	})
}
