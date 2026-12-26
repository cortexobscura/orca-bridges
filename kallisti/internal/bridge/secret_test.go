package bridge

import (
	"strings"
	"testing"
	"time"
)

// fakeSecrets has a made-up text of each form. Each is put together here, so that
// no scanner takes it for a real one.
func fakeSecrets() map[string]string {
	x := strings.Repeat("aB3", 40)
	base32 := strings.Repeat("AB34", 20)
	jwt := "eyJ" + x[:20] + ".eyJ" + x[:40] + "." + x[:30] + "-_x"
	pair := "eyJ2Ijo" + x + "-_x"
	key := strings.Repeat(strings.Repeat("aB3/", 16)+"\n", 5)
	pem := func(kind, end string) string {
		return "-----BEGIN " + kind + "PRIVATE KEY" + end + "-----\n" + key + "aB3=\n-----END " + kind + "PRIVATE KEY" + end + "-----"
	}
	all := map[string]string{
		"kallisti":            goodPAT,
		"orca pairing":        "orca://pair?code=" + pair,
		"orca pairing, web":   "#pairing=orca%3A%2F%2Fpair%3Fcode%3D" + pair,
		"orca pairing, code":  pair,
		"orca, encoded":       "orca%3a%2f%2fpair%3fcode%3d" + pair,
		"orca access":         "orca://bot/access?t=" + x[:32],
		"github app, new":     "ghs_1_" + jwt,
		"github fine-grained": "github_pat_" + x[:22] + "_" + x[:59],
		"gitlab routable":     "glpat-" + x[:27] + ".01.0a1b2c3d4",
		"gitlab runner":       "glrt-t1_" + x[:27] + ".01.0a1b2c3d4",
		"gitlab old runner":   "GR1348941" + x[:20],
		"anthropic":           "sk-ant-api03-" + x[:93] + "AA",
		"openai":              "sk-" + x[:20] + "T3Blbk" + "FJ" + x[:20],
		"openrouter":          "sk-or-v1-" + strings.Repeat("0a1b", 16),
		"google":              "AI" + "za" + x[:35],
		"npm":                 "npm_" + x[:36],
		"hugging face":        "hf_" + strings.Repeat("aB", 17),
		"hugging face org":    "api_org_" + strings.Repeat("aB", 17),
		"stripe":              "sk_" + "live_" + x[:24],
		"stripe restricted":   "rk_" + "live_" + x[:99],
		"stripe org":          "sk_org_" + "live_" + x[:40],
		"slack bot":           "xoxb-123456789012-123456789012-" + x[:24],
		"slack user":          "xoxp-123456789012-123456789012-123456789012-" + x[:32],
		"slack app":           "xapp-1-A0-123-" + x,
		"slack webhook":       "hooks.slack.com/" + "services/T00000000/B00000000/" + x[:24],
		"jwt":                 jwt,
		"jwe":                 "eyJ" + x[:40] + ".." + x[:16] + "." + x[:40] + "." + x[:22],
		"age":                 "AGE-SECRET-" + "KEY-1" + base32[:58],
		"age, post quantum":   "AGE-SECRET-" + "KEY-PQ-1" + base32[:58],
		"pem":                 pem("", ""),
		"pem rsa":             pem("RSA ", ""),
		"pem openssh":         pem("OPENSSH ", ""),
		"pem encrypted":       strings.Replace(pem("RSA ", ""), "\n", "\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0A1B\n\n", 1),
		"pgp":                 pem("PGP ", " BLOCK"),
		"pem in json":         strings.ReplaceAll(pem("EC ", ""), "\n", `\n`),
		"pem with no end":     "-----BEGIN PRIVATE KEY-----\n" + strings.TrimSpace(key),
		"password in a url":   "//kali:" + x[:12] + "@",
		"token in a url":      "//:" + x[:12] + "@",
		"bearer":              "Authorization: Bearer " + x[:30],
		"bearer in json":      `authorization": "Bearer ` + x[:30],
		"basic":               "authorization: basic " + x[:20] + "==",
	}
	for _, p := range []string{"p", "o", "u", "s", "r"} {
		all["github "+p] = "gh" + p + "_" + x[:36]
	}
	for _, p := range []string{"pat", "oas", "dt", "rt", "rtr", "cbt", "jsrt", "ptt", "ft", "imt", "agent", "wt", "soat", "ffct", "hcat"} {
		all["gitlab "+p] = "gl" + p + "-" + x[:20]
	}
	for _, p := range []string{"proj", "svcacct", "admin"} {
		all["openai "+p] = "sk-" + p + "-" + x[:74] + "T3Blbk" + "FJ" + x[:74]
	}
	for _, p := range []string{"AKIA", "ASIA", "ABIA", "ACCA", "A3TX"} {
		all["aws "+p] = p + base32[:16]
	}
	return all
}

func TestSecretsAreRemoved(t *testing.T) {
	for name, token := range fakeSecrets() {
		for _, around := range [][2]string{{"", ""}, {"it is ", " here"}, {"`X=", "`"}, {"\"", "\", ok"}, {"line\n", "\nline"}, {"(", ")"}} {
			text := around[0] + token + around[1]
			want := strings.TrimSpace(around[0] + removed + around[1])
			if got := strings.Join(split(text, 6000), "|"); got != want || !hasSecret(text) {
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
	if got := split("KALI_\u200bSILENT @\u200beveryone "+goodPAT, 6000); len(got) != 1 || formWord.MatchString(got[0]) || pingAll.MatchString(got[0]) {
		t.Errorf("got %q", got)
	}
}

func TestSecretAtACut(t *testing.T) {
	for name, token := range fakeSecrets() {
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
	for _, text := range []string{
		"merged fdec892, full id fdec8923b1c4d5e6f708192a3b4c5d6e7f809102, image sha256:" + strings.Repeat("0a1b2c3d", 8),
		"see https://github.com/example/project/compare/77dd5b2ce225ea11469928ac317850245a74ae78...master?expand=1#diff-0123456789abcdef",
		"bot 00000000-0000-4000-8000-000000000001, mail msg_a1b2c3d4e5f6, term_00000000-0000-4000-8000-000000000004",
		"the config is in ~/.config/kali/config.json, and token_file=/Users/you/.config/kali/token",
		"set GITHUB_TOKEN=... first; a token starts with ghp_, github_pat_, kallisti_pat_, sk- or xoxb-",
		"branch task-list-for-the-next-release-of-the-bridge-2026 and risk-assessment-of-the-whole-new-deployment",
		"http://localhost:8080/a@b, http://localhost:8080?to=a@b.example, ssh://git@github.com/example/project.git, git@github.com:example/project, mail me@example.org",
		"https://$USER:$PASSWORD@example.org, https://user:<password>@example.org, http://[::1]:9/x, 12:30 @kali",
		"send Authorization: Bearer $TOKEN, or Authorization: Bearer <token>; basic authorization is off",
		"orca://bot/00000000-0000-4000-8000-000000000001?conversation=a:b, orca://pair?code=..., orca environment add --pairing-code <code>",
		"https://hooks.slack.com/services/..., eyJ is the start of a token, sk-learn and sk_test_ and npm_config_registry",
		"age1" + strings.Repeat("q0p9", 14) + "xy is a public key, and ssh-ed25519 AAAA" + strings.Repeat("aB3/", 16),
		"-----BEGIN CERTIFICATE-----\n" + strings.Repeat("aB3/", 16) + "\n-----END CERTIFICATE-----",
	} {
		if got := split(text, 6000); len(got) != 1 || got[0] != text || hasSecret(text) {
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
	if err = b.deliver(question{ID: "msg_q1", Message: 11}, goodPAT); err != nil {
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
		redact(strings.Repeat(unit, maxPostBytes/len(unit)))
	}
	if d := time.Since(began); d > 20*time.Second {
		t.Errorf("took %s", d)
	}
}
