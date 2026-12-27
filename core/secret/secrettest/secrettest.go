// Package secrettest has texts for the tests of a filter for secrets.
package secrettest

import "strings"

// Secrets has a made-up text of each form. Each is put together here, so that
// no scanner takes it for a real one.
func Secrets() map[string]string {
	x := strings.Repeat("aB3", 40)
	base32 := strings.Repeat("AB34", 20)
	jwt := "eyJ" + x[:20] + ".eyJ" + x[:40] + "." + x[:30] + "-_x"
	pair := "eyJ2Ijo" + x + "-_x"
	key := strings.Repeat(strings.Repeat("aB3/", 16)+"\n", 5)
	pem := func(kind, end string) string {
		return "-----BEGIN " + kind + "PRIVATE KEY" + end + "-----\n" + key + "aB3=\n-----END " + kind + "PRIVATE KEY" + end + "-----"
	}
	all := map[string]string{
		"kallisti":            "kallisti_pat_abcdefgh12345678",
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

// Harmless has texts that look like a secret, and are none.
func Harmless() []string {
	return []string{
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
	}
}
