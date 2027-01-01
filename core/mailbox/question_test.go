package mailbox

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"
)

// thought is a bridge's own question.
type thought struct {
	Message int `json:"message"`
	Question
}

func ids(qs []thought) []string {
	all := []string{}
	for _, q := range qs {
		all = append(all, q.ID)
	}
	return all
}

// The version before must be able to read the state file, and it refuses a name
// that it does not know. So this list is no place for a small change. The newest name,
// noted, is there only while a question with a note waits for a late reply.
func TestQuestionInTheStateFile(t *testing.T) {
	t.Parallel()
	var names []string
	for _, f := range reflect.VisibleFields(reflect.TypeFor[Question]()) {
		names = append(names, f.Tag.Get("json"))
	}
	if want := []string{"sent,omitzero", "question_id,omitempty", "chat_id,omitempty", "mailbox,omitempty", "ended,omitempty", "noted,omitempty"}; !slices.Equal(names, want) {
		t.Errorf("the names are %q", names)
	}
	noted := thought{7, Question{ID: "q", Ended: true, Noted: "p"}}
	full := thought{7, Question{Sent: time.Unix(0, 5).UTC(), ID: "q", Chat: chatA, Mailbox: "box", Ended: true}}
	for want, q := range map[string]thought{
		`{"message":7}`: {Message: 7},
		`{"message":7,"question_id":"q","ended":true,"noted":"p"}`:                                                                       noted,
		`{"message":7,"sent":"1970-01-01T00:00:00.000000005Z","question_id":"q","chat_id":"` + chatA + `","mailbox":"box","ended":true}`: full,
	} {
		if b, err := json.Marshal(q); err != nil || string(b) != want {
			t.Errorf("got %s, %v", b, err)
		}
	}
}

func TestSent(t *testing.T) {
	t.Parallel()
	late := []thought{{1, Question{ID: "a"}}, {2, Question{ID: "b", Ended: true}}}
	open := &thought{3, Question{ID: "c"}}
	for name, c := range map[string]struct {
		open *thought
		late []thought
		want []string
	}{
		"nothing":                 {nil, nil, []string{}},
		"open":                    {open, nil, []string{"c"}},
		"open before late":        {open, late, []string{"c", "a", "b"}},
		"late":                    {nil, late, []string{"a", "b"}},
		"the result is not known": {&thought{Message: 3}, late, []string{"a", "b"}},
	} {
		if got := ids(Sent(c.open, c.late)); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

func TestFindQuestion(t *testing.T) {
	t.Parallel()
	late := []thought{{1, Question{ID: "a"}}, {2, Question{ID: "b"}}}
	open := &thought{3, Question{ID: "c"}}
	for id, want := range map[string]*thought{"a": &late[0], "b": &late[1], "c": open, "d": nil, "": nil} {
		if got := Find(id, open, late); got != want {
			t.Errorf("%q: got %+v", id, got)
		}
	}
	if got := Find("b", nil, late); got != &late[1] {
		t.Errorf("with none open: got %+v", got)
	}
	// The result of its send is not known.
	if got := Find("", &thought{Message: 3}, late); got != nil {
		t.Errorf("with no id: got %+v", got)
	}
}

func TestSettle(t *testing.T) {
	t.Parallel()
	for id, c := range map[string]struct {
		open bool
		late []string
	}{
		"a": {true, []string{"b"}}, "b": {true, []string{"a"}}, "c": {false, []string{"a", "b"}}, "d": {true, []string{"a", "b"}},
	} {
		open, late := &thought{3, Question{ID: "c"}}, []thought{{1, Question{ID: "a"}}, {2, Question{ID: "b"}}}
		Settle(id, &open, &late)
		if (open != nil) != c.open || !slices.Equal(ids(late), c.late) {
			t.Errorf("%q: %+v is open, and %q are late", id, open, ids(late))
		}
	}
	open, late := &thought{Message: 3}, []thought(nil)
	if Settle("", &open, &late); open == nil {
		t.Error("a question with no id was settled")
	}
	open = nil
	Settle("a", &open, &late) // with nothing there
}

// The guides of the bridges name these times.
func TestTimes(t *testing.T) {
	t.Parallel()
	if AnswerWait != 600*time.Second || LateAge != 86400*time.Second || MaxLate != 20 {
		t.Errorf("got %v, %v and %d", AnswerWait, LateAge, MaxLate)
	}
}
