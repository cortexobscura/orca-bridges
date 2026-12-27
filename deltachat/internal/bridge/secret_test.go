package bridge

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/cortexobscura/orca-bridges/core/bottext"
	"github.com/cortexobscura/orca-bridges/core/secret"
	"github.com/cortexobscura/orca-bridges/core/secret/secrettest"
)

const goodPAT = "kallisti_pat_abcdefgh12345678"

const removed = secret.Removed

// fakeSecrets has the shared forms, and those of Delta Chat.
func fakeSecrets() map[string]string {
	x := strings.Repeat("aB3", 40)
	print40 := strings.Repeat("0A1B2C3D", 5)
	all := secrettest.Secrets()
	maps.Copy(all, map[string]string{
		"invite, desktop":      "https://i.delta.chat/#" + print40 + "&v=3&i=" + x[:24] + "&s=" + x[:24] + "&a=me%40example.org&n=me",
		"invite, another host": "https://invite.example.org/#" + print40 + "&i=" + x[:11] + "&s=" + x[:11],
		"invite, no scheme":    "i.delta.chat/#" + print40 + "&i=" + x[:11] + "&s=" + x[:11],
		"invite, encoded":      "https://i.delta.chat/%23" + print40 + "%26i%3D" + x[:11],
		"invite, fragment":     "#" + print40 + "&a=me%40example.org&i=" + x[:11],
		"invite, code":         "OPENPGP4FPR:" + print40 + "#a=me%40example.org&n=me&i=" + x[:11] + "&s=" + x[:11],
		"invite, code encoded": "openpgp4fpr%3A" + print40 + "%23i%3D" + x[:11],
		"account with a token": "dcaccount:https://example.org/new_email?t=" + x[:20],
		"account, encoded":     "DCACCOUNT:https%3A%2F%2Fexample.org/new_email?t=" + x[:20],
		"login":                "dclogin:me@example.org?p=" + x[:12] + "&v=1",
		"login with slashes":   "dclogin://me@example.org/?p=" + x[:12] + "&v=1&ih=imap.example.org",
	})
	return all
}

func TestSecretsAreRemoved(t *testing.T) {
	for name, token := range fakeSecrets() {
		for _, around := range [][2]string{{"", ""}, {"it is ", " here"}, {"`X=", "`"}, {"\"", "\", ok"}, {"line\n", "\nline"}, {"(", ")"}} {
			text := around[0] + token + around[1]
			want := strings.TrimSpace(around[0] + removed + around[1])
			if got := strings.Join(split(text), "|"); got != want || !secrets.In(text) {
				t.Errorf("%s: got %q, want %q", name, got, want)
			}
		}
		if got := split(token + " and " + token); len(got) != 1 || got[0] != removed+" and "+removed {
			t.Errorf("%s, two times: got %q", name, got)
		}
	}
	// Characters that nobody sees hide nothing.
	for _, hidden := range []string{"\x00", "\u200b", "\u2060", "\ufeff", "\u00ad"} {
		if got := split(goodPAT[:9] + hidden + goodPAT[9:]); got[0] != removed {
			t.Errorf("%q: got %q", hidden, got)
		}
	}
	// They stay in a text with no secret.
	if got := split("a family 👨\u200d👩\u200d👧"); !strings.Contains(got[0], "\u200d") {
		t.Errorf("got %q", got)
	}
	if got := split("KALI_\u200bSILENT " + goodPAT); len(got) != 1 || bottext.FormWord.MatchString(got[0]) {
		t.Errorf("got %q", got)
	}
}

func TestSecretAtACut(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, name, token string, size, back int) {
		text := strings.Repeat("é", max(0, size-back-1)) + " " + token + " end"
		got := strings.Join(split(text), "")
		if strings.Contains(got, token[:12]) || strings.Contains(got, token[len(token)-8:]) {
			t.Errorf("%s, %d before the cut at %d: a piece is left", name, back, size)
		}
	}
	for name, token := range fakeSecrets() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The cut between two messages, and the one at the end.
			for _, back := range []int{0, 1, 4, 12, len(token) / 2, len(token) - 1, len(token), len(token) + 1} {
				check(t, name, token, partChars, back)
			}
			check(t, name, token, partChars*maxParts-len(cutNote), len(token)/2)
		})
	}
}

func TestNormalTextKeepsItsForm(t *testing.T) {
	for _, text := range append(secrettest.Harmless(),
		"OPENPGP4FPR: is the begin of an invite, i.delta.chat makes links, and dcaccount:relay.example.org has no secret",
		"see https://delta.chat/en/help#groups and https://example.org/#section&more",
	) {
		if got := split(text); len(got) != 1 || got[0] != text || secrets.In(text) {
			t.Errorf("got %q, want %q", got, text)
		}
	}
	// Words after the first line of a key are no key.
	if got := split("a key starts with -----BEGIN PRIVATE KEY----- and then has lines"); got[0] != "a key starts with "+removed+" and then has lines" {
		t.Errorf("got %q", got)
	}
}

// Many starts with no end must not make the search slow. It is not parallel: on
// one processor the time of the other tests would count too.
func TestSecretSearchIsFast(t *testing.T) {
	began := time.Now()
	for _, unit := range []string{"-----BEGIN PRIVATE KEY-----\n", "a://b:", "eyJ2Ijo", "Authorization: ", "aB3/", "dclogin:", "i.delta.chat/", "#0A1B2C3D", "https://"} {
		secrets.Redact(strings.Repeat(unit, (1<<17)/len(unit)))
	}
	if d := time.Since(began); d > 20*time.Second {
		t.Errorf("took %s", d)
	}
}

// Each text for the owner goes through the filter, also one that does not come
// from split.
func TestOutboxHasNoSecret(t *testing.T) {
	t.Parallel()
	var s state
	s.enqueue(0, time.Now(), "it is "+goodPAT)
	if s.Outbox[0].Text != "it is "+removed {
		t.Errorf("got %q", s.Outbox[0].Text)
	}
}
