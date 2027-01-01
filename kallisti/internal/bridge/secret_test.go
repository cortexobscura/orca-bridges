package bridge

import (
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/bottext"
	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/secret/secrettest"
)

const removed = secret.Removed

func TestSecretsAreRemoved(t *testing.T) {
	for name, token := range secrettest.Secrets() {
		for _, around := range [][2]string{{"", ""}, {"it is ", " here"}, {"`X=", "`"}, {"\"", "\", ok"}, {"line\n", "\nline"}, {"(", ")"}} {
			text := around[0] + token + around[1]
			want := strings.TrimSpace(around[0] + removed + around[1])
			if got := strings.Join(split(text, 6000), "|"); got != want || !secrets.In(text) {
				t.Errorf("%s: got %q, want %q", name, got, want)
			}
		}
		if got := split(token+" and "+token, 6000); len(got) != 1 || got[0] != removed+" and "+removed {
			t.Errorf("%s, two times: got %q", name, got)
		}
	}
	// Characters that nobody sees hide nothing.
	for _, hidden := range []string{"\x00", "\u200b", "\u2060", "\ufeff", "\u00ad"} {
		if got := split(goodPAT[:9]+hidden+goodPAT[9:], 6000); got[0] != removed {
			t.Errorf("%q: got %q", hidden, got)
		}
	}
	// They stay in a text with no secret.
	if got := split("a family 👨\u200d👩\u200d👧", 6000); !strings.Contains(got[0], "\u200d") {
		t.Errorf("got %q", got)
	}
	if got := split("KALI_\u200bSILENT @\u200beveryone "+goodPAT, 6000); len(got) != 1 || bottext.FormWord.MatchString(got[0]) || pingAll.MatchString(got[0]) {
		t.Errorf("got %q", got)
	}
}

func TestSecretAtACut(t *testing.T) {
	for name, token := range secrettest.Secrets() {
		for _, back := range []int{0, 1, 4, 12, len(token) / 2, len(token) - 1, len(token), len(token) + 1} {
			// The cut between two messages, and the one at the end.
			for _, x := range []struct{ size, limit int }{{partChars, 6000}, {100, 100}} {
				text := strings.Repeat("é", max(0, x.size-back-1)) + " " + token + " end"
				got := strings.Join(split(text, x.limit), "")
				if strings.Contains(got, token[:12]) || strings.Contains(got, token[len(token)-8:]) {
					t.Fatalf("%s, %d before the cut at %d: a piece is left in %q", name, back, x.size, got)
				}
			}
		}
	}
}

func TestNormalTextKeepsItsForm(t *testing.T) {
	for _, text := range secrettest.Harmless() {
		if got := split(text, 6000); len(got) != 1 || got[0] != text || secrets.In(text) {
			t.Errorf("got %q, want %q", got, text)
		}
	}
	// Words after the first line of a key are no key.
	if got := split("a key starts with -----BEGIN PRIVATE KEY----- and then has lines", 6000); got[0] != "a key starts with "+removed+" and then has lines" {
		t.Errorf("got %q", got)
	}
}

func TestSecretsStayOutOfTheChannelAndTheLog(t *testing.T) {
	t.Parallel()
	w := posting(t)
	w.set(func(o *orcaWorld) { o.Answers = []string{"it is " + goodPAT} })
	w.begin(w.bridge(false))
	w.server.say(message(11, owner, "@kali what is in the file?"))
	w.expect("it is " + removed)
	w.listens()
	if _, err := Post(w.cfg, "done, with "+goodPAT); err != nil {
		t.Fatal(err)
	}
	w.expect("it is "+removed, "done, with "+removed)
	log := w.log.String()
	if strings.Count(log, "a secret was removed") != 2 || strings.Contains(log, goodPAT) || strings.Contains(read(t, w.cfg.StateFile), goodPAT) {
		t.Errorf("log:\n%s", log)
	}
}

// The bot can write its answer only in its own chat.
func TestSecretInTheChatOfTheBot(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "answer")
	b := w.bridge(false)
	s, err := openStore(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	b.store = s
	if err = b.deliver(question{ID: "msg_q1", Message: 11}, goodPAT, ""); err != nil {
		t.Fatal(err)
	}
	if len(s.Outbox) != 1 || s.Outbox[0].Text != removed {
		t.Errorf("got %+v", s.Outbox)
	}
}

// These texts do not come from split.
func TestSecretOnTheOtherPaths(t *testing.T) {
	c := defaults()
	c.Offline = "Hey {user}, @everyone " + goodPAT
	if got := c.offlineText("mia"); got != "Hey mia, @\u200beveryone "+removed {
		t.Errorf("got %q", got)
	}
	if got := quoteTitle("fix " + goodPAT + " and " + strings.Repeat("x", titleChars)); !strings.HasPrefix(got, "`fix "+removed+" and x") {
		t.Errorf("got %q", got)
	}
}

// Many starts with no end must not make the search slow.
func TestSecretSearchIsFast(t *testing.T) {
	began := time.Now()
	for _, unit := range []string{"-----BEGIN PRIVATE KEY-----\n", "a://b:", "eyJ2Ijo", "Authorization: ", "aB3/"} {
		secrets.Redact(strings.Repeat(unit, maxPostBytes/len(unit)))
	}
	if d := time.Since(began); d > 20*time.Second {
		t.Errorf("took %s", d)
	}
}
