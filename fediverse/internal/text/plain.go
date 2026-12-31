// Package text changes the html of a post into plain text, and the text of an answer
// into a form that a server shows as it was written and that names nobody.
package text

import (
	"fmt"
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Plain gives the text of a post. It leaves out each mention of the bot, whose name and
// server these are. Line breaks, links and code stay.
//
// Servers write a mention in different ways, and some take away its class. So a mention
// is a link whose text is a name with an @, and the one of the bot has its name and goes
// to its server.
func Plain(content, name, server string) (string, error) {
	nodes, err := html.ParseFragment(strings.NewReader(content), &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div"})
	if err != nil {
		return "", err
	}
	w := &writer{name: name, server: server}
	for _, n := range nodes {
		w.node(n)
	}
	lines := strings.Split(w.out.String(), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n"), nil
}

type writer struct {
	out          strings.Builder
	name, server string
	fresh        bool // the last thing was a line break of the html
	cut          bool // the last thing was a mention that was left out
}

// lines ends the text with at least n line breaks, but not at the start.
func (w *writer) lines(n int) {
	s := w.out.String()
	if s == "" {
		return
	}
	for have := len(s) - len(strings.TrimRight(s, "\n")); have < n; have++ {
		w.out.WriteByte('\n')
	}
}

func attribute(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// raw is the text of a node as it is.
func raw(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	if n.DataAtom == atom.Br {
		return "\n"
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(raw(c))
	}
	return b.String()
}

func (w *writer) children(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.node(c)
	}
}

// inside writes the children of a block with this in front of each line.
func (w *writer) inside(n *html.Node, first, rest string) {
	in := &writer{name: w.name, server: w.server}
	in.children(n)
	text := strings.Trim(in.out.String(), "\n")
	w.out.WriteString(first + strings.ReplaceAll(text, "\n", "\n"+rest))
}

func (w *writer) node(n *html.Node) {
	if n.Type == html.TextNode {
		w.text(n)
		return
	}
	if n.Type != html.ElementNode {
		return
	}
	w.fresh = false
	switch n.DataAtom {
	case atom.Br:
		w.out.WriteByte('\n')
		w.fresh, w.cut = true, false
	case atom.P, atom.Div:
		w.lines(2)
		w.children(n)
		w.lines(2)
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		w.lines(2)
		w.out.WriteString(strings.Repeat("#", int(n.Data[1]-'0')) + " ")
		w.children(n)
		w.lines(2)
	case atom.Blockquote:
		w.lines(2)
		w.inside(n, "> ", "> ")
		w.lines(2)
	case atom.Ul, atom.Ol:
		w.lines(1)
		number := 0
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.DataAtom != atom.Li {
				continue
			}
			number++
			sign := "- "
			if n.DataAtom == atom.Ol {
				sign = fmt.Sprintf("%d. ", number)
			}
			w.lines(1)
			w.inside(c, sign, strings.Repeat(" ", len(sign)))
			w.lines(1)
		}
	case atom.Pre:
		w.lines(2)
		w.out.WriteString("```\n" + strings.Trim(raw(n), "\n") + "\n```")
		w.lines(2)
	case atom.Code:
		w.out.WriteString("`" + raw(n) + "`")
	case atom.A:
		w.link(n)
	case atom.Script, atom.Style:
	default:
		w.children(n)
	}
	if n.DataAtom != atom.A && n.DataAtom != atom.Span {
		w.cut = false
	}
}

func (w *writer) text(n *html.Node) {
	s := strings.ReplaceAll(strings.ReplaceAll(n.Data, "\r", ""), "\u00a0", " ")
	// a line break after <br>, or between two blocks, is only the layout of the html.
	if w.fresh {
		s = strings.TrimPrefix(s, "\n")
	}
	w.fresh = false
	if strings.TrimSpace(s) == "" && strings.Contains(s, "\n") {
		return
	}
	if so := w.out.String(); w.cut && (so == "" || strings.HasSuffix(so, "\n") || strings.HasSuffix(so, " ")) {
		s = strings.TrimLeft(s, " ")
	}
	w.cut = false
	w.out.WriteString(s)
}

func (w *writer) link(n *html.Node) {
	to, shown := attribute(n, "href"), raw(n)
	host := ""
	if u, err := url.Parse(to); err == nil {
		host = u.Hostname()
	}
	who, domain, _ := strings.Cut(strings.TrimPrefix(shown, "@"), "@")
	switch {
	case strings.HasPrefix(shown, "@") && host != "" && !strings.ContainsAny(shown, " \n"):
		if domain == "" {
			domain = host
		}
		if w.name != "" && strings.EqualFold(who, w.name) && strings.EqualFold(host, w.server) {
			w.cut = true
			return
		}
		w.out.WriteString("@" + who + "@" + domain)
	case strings.HasPrefix(shown, "#"), to == "", shown == to:
		w.out.WriteString(shown)
	case shown != "" && strings.HasPrefix(strings.TrimPrefix(strings.TrimPrefix(to, "https://"), "http://"), strings.TrimSuffix(shown, "…")):
		w.out.WriteString(to) // some servers show a short form of the address
	default:
		w.out.WriteString(shown + " (" + to + ")")
	}
}
