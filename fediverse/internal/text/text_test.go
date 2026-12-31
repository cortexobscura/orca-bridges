package text

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPlain(t *testing.T) {
	for _, one := range []struct{ name, html, want string }{
		{"a mention with a class", `<p><span class="h-card"><a href="https://one.test/@bot" class="u-url mention">@<span>bot</span></a></span> hello</p>`, "hello"},
		{"a mention with no class", `<p><span><a href="https://one.test/@bot" rel="nofollow">@<span>bot</span></a></span> hello</p>`, "hello"},
		{"a full address", `<p><a href="https://one.test/users/bot" class="mention">@bot@example.org</a> hello</p>`, "hello"},
		{"in the middle", `<p>hello <a href="https://one.test/@bot">@bot</a> and more</p>`, "hello and more"},
		{"the bot of another server", `<p><a href="https://two.test/@bot">@bot</a> hello</p>`, "@bot@two.test hello"},
		{"the bot in other letters", `<p><a href="https://One.test/@bot">@BOT</a> hello</p>`, "hello"},
		{"the bot two times", `<p><a href="https://one.test/@bot">@bot</a> <a href="https://one.test/@bot">@bot@one.test</a> hello</p>`, "hello"},
		{"the bot at the end", `<p>hello<br><a href="https://one.test/@bot">@bot</a></p>`, "hello"},
		{"the bot with no link", `<p>@bot hello</p>`, "@bot hello"},
		{"the bot as a link with another text", `<p><a href="https://one.test/@bot">you</a> hello</p>`, "you (https://one.test/@bot) hello"},
		{"a mention that lies", `<p><a href="https://bad.test/@carol">@owner</a> hello</p>`, "@owner@bad.test hello"},
		{"another name", `<p><a href="https://one.test/@carol">@<span>carol</span></a> hello</p>`, "@carol@one.test hello"},
		{"line breaks", "<p>one<br>two<br />\nthree</p><p>four</p>", "one\ntwo\nthree\n\nfour"},
		{"line breaks as they are", "<p>one\ntwo</p>\n<p>three</p>\n", "one\ntwo\n\nthree"},
		{"empty lines", "<p>one<br><br><br>two</p>", "one\n\n\ntwo"},
		{"a link", `<p>see <a href="https://a.test/b?c=1&amp;d=2">https://a.test/b?c=1&amp;d=2</a></p>`, "see https://a.test/b?c=1&d=2"},
		{"a link with a text", `<p><a href="https://a.test/">here</a></p>`, "here (https://a.test/)"},
		{"a short link", `<p><a href="https://a.test/long/way"><span class="invisible">https://</span><span class="ellipsis">a.test/long</span><span class="invisible">/way</span></a></p>`, "https://a.test/long/way"},
		{"a link with dots", `<p><a href="https://a.test/long/way">a.test/long…</a></p>`, "https://a.test/long/way"},
		{"a link that lies", `<p><a href="https://bad.test/">https://good.test/</a></p>`, "https://good.test/ (https://bad.test/)"},
		{"a tag", `<p><a href="https://one.test/tags/a">#<span>a</span></a></p>`, "#a"},
		{"code", "<p>use <code>a &lt; b</code></p><pre><code>if x {\n    y\n\n}\n</code></pre><p>end</p>", "use `a < b`\n\n```\nif x {\n    y\n\n}\n```\n\nend"},
		{"a list", "<ul>\n<li>one</li>\n<li>two<br>more</li>\n</ul><ol><li>a</li><li>b</li></ol>", "- one\n- two\n  more\n1. a\n2. b"},
		{"a quote", "<blockquote><p>one</p><p>two</p></blockquote><p>me</p>", "> one\n>\n> two\n\nme"},
		{"signs", "<p>1 &lt; 2 &amp;&amp; 3 &gt; 2&nbsp;x</p>", "1 < 2 && 3 > 2 x"},
		{"a script", "<p>a<script>b</script></p>", "a"},
		{"nothing", "", ""},
	} {
		if got, err := Plain(one.html, "bot", "one.test"); err != nil || got != one.want {
			t.Errorf("%s: %q and not %q, %v", one.name, got, one.want, err)
		}
	}
}

func TestMarkdown(t *testing.T) {
	for in, want := range map[string]string{
		"hi @carol@one.test":            `hi \@carol\@one.test`,
		"a\nb":                          "a\\\nb",
		"a\n\nb":                        "a\\\n\u200b\\\nb",
		"<b>x</b> & `y`":                "\\<b\\>x\\</b\\> \\& \\`y\\`",
		"1. one":                        `1\. one`,
		"  - x":                         "\u00a0\u00a0\\- x",
		"a  b":                          "a \u00a0b",
		"see https://one.test/@a_b.":    "see <https://one.test/%40a_b>.",
		"\"https://one.test/@carol\" x": "\"<https://one.test/%40carol>\" x",
		"a\r\nb\rc\x00":                 "a\\\nb\\\nc",
	} {
		if got := Markdown(in); got != want {
			t.Errorf("%q gives %q and not %q", in, got, want)
		}
	}
}

// names are texts of a bot that could name somebody. No server may see a mention in them.
var names = []string{
	"@carol", "@carol@one.test", "@CAROL@ONE.TEST", ".@carol", "(@carol)", "\"@carol\"", "/@carol", "**@carol**", "_@carol_", "> @carol", "- @carol", "1. @carol",
	"`@carol`", "```\n@carol\n```", "    @carol", "[@carol](https://one.test/@carol)", "[x]: https://one.test/@carol", "<a href=\"https://one.test/@carol\" class=\"mention\">@carol</a>",
	"https://one.test/@carol", "<https://one.test/@carol>", "\"https://one.test/@carol\"", "HTTPS://one.test/@carol", "https://@carol@one.test/", "https://one.test/\\@carol",
	"one.test/@carol", "acct:carol@one.test", "mailto:carol@one.test", "\\@carol", "\\\\@carol@one.test", "&#64;carol", "&commat;carol", "@\u200bcarol", "@\u00adcarol", "\u202e@carol", "a\u00a0@carol", "a\r@carol", "@", "@@carol", "https://a.test/`@carol`",
}

// TestNoNames: each @ has a backslash of its own in front of it, so markdown shows it as a
// sign. An @ in a link is written as %40.
func TestNoNames(t *testing.T) {
	bare := func(s string) bool {
		slashes := 0
		for _, r := range s {
			if r == '@' && slashes%2 == 0 {
				return true
			}
			if slashes++; r != '\\' {
				slashes = 0
			}
		}
		return false
	}
	if !bare(`\\@carol`) || !bare("@carol") || bare(`\@carol`) {
		t.Fatal("this test finds nothing")
	}
	for _, name := range names {
		if got := Markdown(name); bare(got) || strings.Contains(got, "&#64") {
			t.Errorf("%q gives %q", name, got)
		}
		// for plain text, no letter comes after an @.
		got := Guarded(name)
		if bare(got) || strings.Count(got, "@") != strings.Count(got, "@"+blank) {
			t.Errorf("%q gives %q", name, got)
		}
	}
}

func TestQuiet(t *testing.T) {
	for in, want := range map[string]string{
		"@carol":             "@\u200bcarol",
		"(@carol@one.test)":  "(@\u200bcarol@one.test)",
		"_@carol":            "_@\u200bcarol",
		"me@one.test":        "me@one.test",
		"https://x.test/@me": "https://x.test/@\u200bme",
		"the sign @":         "the sign @",
	} {
		if got := Quiet(in); got != want {
			t.Errorf("%q gives %q and not %q", in, got, want)
		}
	}
}

func TestSplit(t *testing.T) {
	same := func(s string) string { return s }
	for _, one := range []struct {
		text  string
		limit int
		want  []string
	}{
		{"", 5, nil},
		{"abc", 5, []string{"abc"}},
		{"abcdefgh", 5, []string{"abcde", "fgh"}},
		{"abc def", 5, []string{"abc", "def"}},
		{"abcd\n  ef", 6, []string{"abcd", "  ef"}},
		{"ééééé", 2, []string{"éé", "éé", "é"}},
		{"ab👍🏽", 3, []string{"ab", "👍🏽"}},
	} {
		got := Split(one.text, one.limit, same)
		if strings.Join(got, "|") != strings.Join(one.want, "|") {
			t.Errorf("%q: %q and not %q", one.text, got, one.want)
		}
	}
	if got := Split("@@", 1, Markdown); got != nil {
		t.Errorf("a limit that is too small gives %q", got)
	}
}

// FuzzSplit checks that nothing is lost but the spaces and line breaks at the cuts, and
// that each part has room.
func FuzzSplit(f *testing.F) {
	f.Add("a b\n\n\n    c @d https://one.test/@e_f <g> 😀", 12)
	f.Add(strings.Repeat("é", 50), 7)
	f.Add("x\n \n \n y", 5)
	f.Fuzz(func(t *testing.T, text string, limit int) {
		limit = 60 + (limit%100+100)%100
		if len(text) > 2000 {
			return
		}
		bare := func(s string) string {
			return strings.NewReplacer(" ", "", "\n", "", "\t", "").Replace(s)
		}
		for name, write := range map[string]func(string) string{"markdown": Markdown, "quiet": Quiet} {
			parts := Split(text, limit, write)
			if got, want := bare(strings.Join(parts, "")), bare(clean(text)); got != want {
				t.Fatalf("%s: %q becomes %q", name, want, got)
			}
			for _, p := range parts {
				if n := utf8.RuneCountInString(write(p)); n > limit || p == "" {
					t.Fatalf("%s: a part has %d characters of %d", name, n, limit)
				}
			}
		}
	})
}
