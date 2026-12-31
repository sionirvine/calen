// Package cal is the calendar core: lossless iCalendar, events, recurrence,
// quick add, link detection and edits. It is a port of crates/calen-core (and
// app/src/edit.rs), so the web and desktop apps read and write events the same
// way. The desktop uses the PC's zone; here every function that needs "local
// time" takes an explicit *time.Location.
package cal

import (
	"errors"
	"fmt"
	"strings"
)

// Param is one property parameter, e.g. TZID=Europe/Berlin.
type Param struct{ Name, Value string }

// Property is one content line. Unknown properties are kept verbatim.
type Property struct {
	Name   string
	Params []Param
	Value  string
}

func NewProp(name, value string) Property {
	return Property{Name: strings.ToUpper(name), Value: value}
}

func (p Property) With(name, value string) Property {
	p.Params = append(append([]Param(nil), p.Params...), Param{strings.ToUpper(name), value})
	return p
}

// Param returns the named parameter, or "".
func (p Property) Param(name string) string {
	for _, x := range p.Params {
		if strings.EqualFold(x.Name, name) {
			return x.Value
		}
	}
	return ""
}

// Text is the value with TEXT escapes removed.
func (p Property) Text() string { return UnescapeText(p.Value) }

// Component is a BEGIN/END block.
type Component struct {
	Name     string
	Props    []Property
	Children []*Component
}

func NewComponent(name string) *Component { return &Component{Name: strings.ToUpper(name)} }

func (c *Component) Clone() *Component {
	out := &Component{Name: c.Name, Props: make([]Property, len(c.Props))}
	for i, p := range c.Props {
		p.Params = append([]Param(nil), p.Params...)
		out.Props[i] = p
	}
	for _, ch := range c.Children {
		out.Children = append(out.Children, ch.Clone())
	}
	return out
}

func (c *Component) Prop(name string) *Property {
	for i := range c.Props {
		if strings.EqualFold(c.Props[i].Name, name) {
			return &c.Props[i]
		}
	}
	return nil
}

func (c *Component) PropsNamed(name string) []Property {
	var out []Property
	for _, p := range c.Props {
		if strings.EqualFold(p.Name, name) {
			out = append(out, p)
		}
	}
	return out
}

func (c *Component) Text(name string) string {
	if p := c.Prop(name); p != nil {
		return p.Text()
	}
	return ""
}

// Set replaces (or appends) the single property p.Name.
func (c *Component) Set(p Property) {
	out := c.Props[:0:0]
	done := false
	for _, q := range c.Props {
		if q.Name != p.Name {
			out = append(out, q)
		} else if !done {
			out = append(out, p)
			done = true
		}
	}
	if !done {
		out = append(out, p)
	}
	c.Props = out
}

func (c *Component) SetText(name, value string) {
	if value == "" {
		c.Remove(name)
	} else {
		c.Set(NewProp(name, EscapeText(value)))
	}
}

func (c *Component) Remove(name string) {
	out := c.Props[:0:0]
	for _, p := range c.Props {
		if !strings.EqualFold(p.Name, name) {
			out = append(out, p)
		}
	}
	c.Props = out
}

func (c *Component) ChildrenNamed(name string) []*Component {
	var out []*Component
	for _, ch := range c.Children {
		if strings.EqualFold(ch.Name, name) {
			out = append(out, ch)
		}
	}
	return out
}

// ICS serializes the component with CRLF line ends, folded at 75 bytes.
func (c *Component) ICS() string {
	var b strings.Builder
	c.write(&b)
	return b.String()
}

func (c *Component) write(b *strings.Builder) {
	foldLine(b, "BEGIN:"+c.Name)
	for _, p := range c.Props {
		var l strings.Builder
		l.WriteString(p.Name)
		for _, x := range p.Params {
			if strings.ContainsAny(x.Value, ":;,") {
				fmt.Fprintf(&l, ";%s=\"%s\"", x.Name, x.Value)
			} else {
				fmt.Fprintf(&l, ";%s=%s", x.Name, x.Value)
			}
		}
		l.WriteByte(':')
		l.WriteString(p.Value)
		foldLine(b, l.String())
	}
	for _, ch := range c.Children {
		ch.write(b)
	}
	foldLine(b, "END:"+c.Name)
}

var ErrNoCalendar = errors.New("no calendar data")

// Parse reads an iCalendar stream and returns the top-level component.
func Parse(input string) (*Component, error) {
	var stack []*Component
	for _, line := range unfold(input) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		p := parseLine(line)
		switch p.Name {
		case "BEGIN":
			stack = append(stack, NewComponent(p.Value))
		case "END":
			if len(stack) == 0 {
				return nil, fmt.Errorf("unbalanced component: %s", p.Value)
			}
			done := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if !strings.EqualFold(done.Name, p.Value) {
				return nil, fmt.Errorf("unbalanced component: %s", p.Value)
			}
			if len(stack) == 0 {
				return done, nil
			}
			parent := stack[len(stack)-1]
			parent.Children = append(parent.Children, done)
		default:
			if len(stack) > 0 {
				cur := stack[len(stack)-1]
				cur.Props = append(cur.Props, p)
			}
		}
	}
	return nil, ErrNoCalendar
}

func unfold(input string) []string {
	var lines []string
	for _, raw := range strings.Split(input, "\n") {
		raw = strings.TrimSuffix(raw, "\r")
		if raw != "" && (raw[0] == ' ' || raw[0] == '\t') && len(lines) > 0 {
			lines[len(lines)-1] += raw[1:]
		} else {
			lines = append(lines, raw)
		}
	}
	return lines
}

func parseLine(line string) Property {
	// The first ':' outside a quoted parameter value ends the name part.
	inQuote, colon := false, len(line)
scan:
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"':
			inQuote = !inQuote
		case ':':
			if !inQuote {
				colon = i
				break scan
			}
		}
	}
	head, value := line, ""
	if colon < len(line) {
		head, value = line[:colon], line[colon+1:]
	}
	parts := splitUnquoted(head, ';')
	p := Property{Name: strings.ToUpper(parts[0]), Value: value}
	for _, s := range parts[1:] {
		if k, v, ok := strings.Cut(s, "="); ok {
			p.Params = append(p.Params, Param{strings.ToUpper(k), strings.Trim(v, `"`)})
		}
	}
	return p
}

func splitUnquoted(s string, sep byte) []string {
	var out []string
	inQuote, from := false, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '"' {
			inQuote = !inQuote
		} else if s[i] == sep && !inQuote {
			out = append(out, s[from:i])
			from = i + 1
		}
	}
	return append(out, s[from:])
}

func foldLine(b *strings.Builder, line string) {
	count := 0
	for _, ch := range line {
		n := len(string(ch))
		if count+n > 75 {
			b.WriteString("\r\n ")
			count = 1
		}
		b.WriteRune(ch)
		count += n
	}
	b.WriteString("\r\n")
}

var escaper = strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\n", `\n`, "\r", "")

func EscapeText(s string) string { return escaper.Replace(s) }

func UnescapeText(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch {
		case i >= len(s):
			b.WriteByte('\\')
		case s[i] == 'n' || s[i] == 'N':
			b.WriteByte('\n')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
