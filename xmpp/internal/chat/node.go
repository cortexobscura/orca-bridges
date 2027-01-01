package chat

import (
	"encoding/xml"
	"errors"
	"io"
	"strings"
)

// A Node is one element of xml. Attributes that have a namespace are not in it.
type Node struct {
	Name  xml.Name
	Attr  map[string]string
	Nodes []*Node
	Text  string
}

// deepest is how deep the elements of a stanza can be. What is deeper is left out: no
// message of a person has it, and this reader has no other limit of its own.
const deepest = 32

// Child gives the first child with this name, or nil.
func (n *Node) Child(space, local string) *Node {
	if n == nil {
		return nil
	}
	for _, c := range n.Nodes {
		if c.Name.Local == local && c.Name.Space == space {
			return c
		}
	}
	return nil
}

// Has says if a child has this namespace.
func (n *Node) Has(space string) bool {
	for _, c := range n.Nodes {
		if c.Name.Space == space {
			return true
		}
	}
	return false
}

// read reads the rest of an element whose start was read before.
func read(r xml.TokenReader, start xml.StartElement) (*Node, error) {
	top := node(start)
	open, skipped := []*Node{top}, 0
	for {
		t, err := r.Token()
		if t == nil {
			if err == nil {
				continue
			}
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		in := open[len(open)-1]
		switch t := t.(type) {
		case xml.StartElement:
			if skipped > 0 || len(open) == deepest {
				skipped++
				continue
			}
			n := node(t)
			in.Nodes = append(in.Nodes, n)
			open = append(open, n)
		case xml.EndElement:
			if skipped > 0 {
				skipped--
				continue
			}
			if open = open[:len(open)-1]; len(open) == 0 {
				return top, nil
			}
		case xml.CharData:
			if skipped == 0 {
				in.Text += string(t)
			}
		}
	}
}

func node(s xml.StartElement) *Node {
	n := &Node{Name: s.Name, Attr: map[string]string{}}
	for _, a := range s.Attr {
		if a.Name.Space == "" && a.Name.Local != "xmlns" {
			n.Attr[a.Name.Local] = a.Value
		}
	}
	return n
}

// Escape makes a text safe for a place in xml. A sign that xml cannot have becomes U+FFFD.
func Escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s)) // a strings.Builder gives no error
	return b.String()
}
