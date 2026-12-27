// Package secret takes credentials out of the texts that a bridge sends.
package secret

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Removed is in the place of each secret.
const Removed = "[removed]"

// Filter finds secrets by their public, fixed forms. It is against accidents
// only. The order counts: the longer form goes first. A list is some times faster
// than one long pattern.
type Filter []*regexp.Regexp

// New returns the filter for the forms that each bridge must know, and then for
// those of one network.
func New(network ...string) Filter { return append(slices.Clone(common), patterns(network...)...) }

var common = patterns(
	`kallisti_pat_[\w-]{8,}`,
	// Orca: a pairing link, also in the address of the web client, the code
	// alone, which is JSON that starts with {"v":, and other links with a token.
	`[?#]pairing=[\w.%-]{20,}`,
	`orca://[\w/-]+\?(?:code|t)=[\w.%-]{8,}`,
	`(?i:orca%3A%2F%2Fpair%3Fcode%3D)[\w-]{8,}`,
	`eyJ2Ijo[\w-]{40,}`,
	// GitHub. The newest form of ghs_ holds a JSON web token.
	`gh[pousr]_[\w-]{20,}(?:\.[\w-]+)*`,
	`github_pat_\w{20,}`,
	// GitLab.
	`gl(?:pat|oas|dt|rt|rtr|cbt|jsrt|ptt|ft|imt|agent|wt|soat|ffct|hcat)-[\w-]{20,}(?:\.[\w-]+)*`,
	`GR1348941[\w-]{20,}`,
	// Anthropic, OpenAI and OpenRouter.
	`sk-(?:ant|proj|svcacct|admin|or)-[\w-]{20,}`,
	`\bsk-[A-Za-z0-9]{32,}`,
	// Google, npm, Hugging Face and Stripe.
	`AIza[\w-]{35}`,
	`npm_[A-Za-z0-9]{36}`,
	`\b(?:hf|api_org)_[A-Za-z0-9]{34}`,
	`[sr]k_(?:org_)?live_[A-Za-z0-9]{10,}`,
	// Slack.
	`xox[a-z]-[\w-]{10,}`,
	`xapp-[\w-]{10,}`,
	`hooks\.slack\.com/(?:services|workflows|triggers)/[\w+/-]{20,}`,
	// Key ids of AWS.
	`(?:A3T[A-Z0-9]|AKIA|ASIA|ABIA|ACCA)[A-Z2-7]{16}`,
	// JSON web tokens.
	`eyJ[\w-]{10,}(?:\.[\w-]*){2,4}`,
	// Private keys, up to the end line or, when that is missing, as far as the
	// lines of the key go. No body has two hyphens, so a search ends soon.
	`-----BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-----(?:`+
		`(?:[^-]|-[^-])*-----END [A-Z ]*PRIVATE KEY(?: BLOCK)?-----`+
		`|(?:(?:\s|>|\\[nr])+[A-Za-z0-9+/=]{16,})*)`,
	`AGE-SECRET-KEY-[0-9A-Z-]{40,}`,
	// A password in an address, and a header. A name such as $TOKEN is neither.
	`//[^\s/:@"'<>]*:[^\s/?#@"'<>${][^\s/?#@"'<>]*@`,
	`(?i:authorization["']?\s*[:=]\s*["']?(?:bearer|basic)\s+)[\w.~+/=-]{8,}`,
)

func patterns(all ...string) Filter {
	var out Filter
	for _, p := range all {
		out = append(out, regexp.MustCompile(p))
	}
	return out
}

// Redact replaces each secret. Characters that nobody sees must not hide one, so
// a text with a secret loses them.
func (f Filter) Redact(text string) string {
	bare := strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, text)
	clear := bare
	for _, s := range f {
		clear = s.ReplaceAllString(clear, Removed)
	}
	if clear == bare {
		return text
	}
	return clear
}

// In reports whether a text has a secret after Clean, for the log.
func (f Filter) In(text string) bool { return f.Redact(Clean(text)) != Clean(text) }

// Clean removes what no chat message needs.
func Clean(text string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, "\uFFFD"))
}
