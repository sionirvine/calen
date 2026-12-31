package dav

import (
	"encoding/xml"
	"io"
	"strings"
)

// node is a namespace-agnostic XML element for WebDAV multistatus replies.
type node struct {
	name     string
	attrs    map[string]string
	text     string
	children []*node
}

func parseXML(r io.Reader) (*node, error) {
	d := xml.NewDecoder(r)
	d.Strict = false
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	root := &node{}
	stack := []*node{root}
	for {
		t, err := d.Token()
		if err == io.EOF {
			return root, nil
		}
		if err != nil {
			return nil, err
		}
		cur := stack[len(stack)-1]
		switch t := t.(type) {
		case xml.StartElement:
			n := &node{name: t.Name.Local, attrs: map[string]string{}}
			for _, a := range t.Attr {
				n.attrs[a.Name.Local] = a.Value
			}
			cur.children = append(cur.children, n)
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			cur.text += string(t)
		}
	}
}

func (n *node) named(name string) []*node {
	var out []*node
	if n != nil {
		for _, c := range n.children {
			if c.name == name {
				out = append(out, c)
			}
		}
	}
	return out
}

func (n *node) child(name string) *node {
	if l := n.named(name); len(l) > 0 {
		return l[0]
	}
	return nil
}

// find returns the first descendant with this name, depth first.
func (n *node) find(name string) *node {
	if n == nil {
		return nil
	}
	for _, c := range n.children {
		if c.name == name {
			return c
		}
		if f := c.find(name); f != nil {
			return f
		}
	}
	return nil
}

func (n *node) all(name string) []*node {
	var out []*node
	if n != nil {
		for _, c := range n.children {
			if c.name == name {
				out = append(out, c)
			}
			out = append(out, c.all(name)...)
		}
	}
	return out
}

// textOf is the trimmed text of the first descendant with this name.
func (n *node) textOf(name string) string {
	if f := n.find(name); f != nil {
		return strings.TrimSpace(f.text)
	}
	return ""
}

// ok is the propstat holding the values that were found.
func (n *node) ok() *node {
	for _, ps := range n.named("propstat") {
		if strings.Contains(ps.textOf("status"), " 200") {
			return ps
		}
	}
	return nil
}

func esc(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}
