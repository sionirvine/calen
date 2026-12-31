package cal

import (
	"crypto/rand"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const ProdID = "-//Calen//Calen Web//EN"

type Geo struct{ Lat, Lng float64 }

// Event is one VEVENT: a master event or a recurrence override.
type Event struct {
	UID          string
	Summary      string
	Location     string
	Description  string // full DESCRIPTION, including the image block (see notes.go)
	URL          string
	Start, End   When
	RRule        string
	ExDates      []When
	RecurrenceID *When
	Alarms       []int // minutes before start
	Color        string
	Geo          *Geo
	Attachments  []string
	Component    *Component // the original, so unknown data survives edits
}

func NewUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x@calen", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func NewEvent(summary string, start, end When) *Event {
	return &Event{UID: NewUID(), Summary: summary, Start: start, End: end, Component: NewComponent("VEVENT")}
}

func (e *Event) Clone() *Event {
	c := *e
	c.ExDates = slices.Clone(e.ExDates)
	c.Alarms = slices.Clone(e.Alarms)
	c.Attachments = slices.Clone(e.Attachments)
	c.Component = e.Component.Clone()
	if e.RecurrenceID != nil {
		r := *e.RecurrenceID
		c.RecurrenceID = &r
	}
	if e.Geo != nil {
		g := *e.Geo
		c.Geo = &g
	}
	return &c
}

func (e *Event) AllDay() bool { return e.Start.IsDate() }

// Duration of a timed event (never negative).
func (e *Event) Duration(loc *time.Location) time.Duration {
	return max(0, e.End.In(loc).Sub(e.Start.In(loc)))
}

// days an all-day event covers (at least 1).
func (e *Event) days(loc *time.Location) int {
	return max(1, e.End.DateIn(loc).Sub(e.Start.DateIn(loc)))
}

func eventFrom(c *Component) *Event {
	start := parseWhenPtr(c.Prop("DTSTART"))
	if start == nil {
		return nil
	}
	e := &Event{
		UID: c.Text("UID"), Summary: c.Text("SUMMARY"), Location: c.Text("LOCATION"), Description: c.Text("DESCRIPTION"),
		Start: *start, RecurrenceID: parseWhenPtr(c.Prop("RECURRENCE-ID")), Component: c.Clone(),
	}
	if end := parseWhenPtr(c.Prop("DTEND")); end != nil {
		e.End = *end
	} else {
		e.End = e.Start
		if p := c.Prop("DURATION"); p != nil {
			if d, ok := ParseDuration(p.Value); ok {
				e.End = e.Start.Shifted(d)
			}
		} else if e.Start.IsDate() {
			e.End = e.Start.Shifted(24 * time.Hour)
		}
	}
	raw := func(name string) string {
		if p := c.Prop(name); p != nil {
			return p.Value
		}
		return ""
	}
	e.URL, e.RRule, e.Color = raw("URL"), raw("RRULE"), raw("COLOR")
	for _, p := range c.PropsNamed("EXDATE") {
		for _, v := range strings.Split(p.Value, ",") {
			if w, ok := parseWhen(Property{Name: p.Name, Params: p.Params, Value: v}); ok {
				e.ExDates = append(e.ExDates, w)
			}
		}
	}
	for _, a := range c.ChildrenNamed("VALARM") {
		t := a.Prop("TRIGGER")
		if t == nil {
			continue
		}
		if strings.EqualFold(t.Param("VALUE"), "DATE-TIME") {
			if at, ok := parseWhen(NewProp("X", t.Value)); ok {
				e.Alarms = append(e.Alarms, int(e.Start.In(time.UTC).Sub(at.In(time.UTC)).Minutes()))
			}
		} else if d, ok := ParseDuration(t.Value); ok {
			e.Alarms = append(e.Alarms, int(-d.Minutes()))
		}
	}
	if a, b, ok := strings.Cut(raw("GEO"), ";"); ok {
		lat, err1 := strconv.ParseFloat(strings.TrimSpace(a), 64)
		lng, err2 := strconv.ParseFloat(strings.TrimSpace(b), 64)
		if err1 == nil && err2 == nil {
			e.Geo = &Geo{lat, lng}
		}
	}
	for _, p := range c.PropsNamed("ATTACH") {
		if p.Param("ENCODING") == "" {
			e.Attachments = append(e.Attachments, p.Value)
		}
	}
	return e
}

// setRaw stores an unescaped value, or removes the property when empty.
func setRaw(c *Component, name, value string) {
	if value == "" {
		c.Remove(name)
	} else {
		c.Set(NewProp(name, value))
	}
}

// component serializes, starting from the original so unknown props survive.
func (e *Event) component() *Component {
	orig := eventFrom(e.Component)
	c := e.Component.Clone()
	c.Name = "VEVENT"
	now := time.Now().UTC().Format(icsUTC)
	if c.Text("UID") != e.UID {
		c.Set(NewProp("UID", EscapeText(e.UID)))
	}
	c.Set(NewProp("DTSTAMP", now))
	c.Set(NewProp("LAST-MODIFIED", now))
	seq := 0
	if p := c.Prop("SEQUENCE"); p != nil {
		if n, err := strconv.Atoi(p.Value); err == nil {
			seq = n + 1
		}
	}
	c.Set(NewProp("SEQUENCE", strconv.Itoa(seq)))
	c.SetText("SUMMARY", e.Summary)
	c.SetText("LOCATION", e.Location)
	c.SetText("DESCRIPTION", e.Description)
	setRaw(c, "URL", e.URL)
	c.Set(e.Start.prop("DTSTART"))
	c.Remove("DURATION")
	c.Set(e.End.prop("DTEND"))
	setRaw(c, "RRULE", e.RRule)
	c.Remove("EXDATE")
	for _, ex := range e.ExDates {
		c.Props = append(c.Props, ex.prop("EXDATE"))
	}
	if e.RecurrenceID != nil {
		c.Set(e.RecurrenceID.prop("RECURRENCE-ID"))
	} else {
		c.Remove("RECURRENCE-ID")
	}
	setRaw(c, "COLOR", e.Color)
	if e.Geo != nil {
		c.Set(NewProp("GEO", fmt.Sprintf("%.6f;%.6f", e.Geo.Lat, e.Geo.Lng)))
	} else {
		c.Remove("GEO")
	}
	// Attachments: rewrite links if they changed, keep inline binary ones.
	if orig == nil || !slices.Equal(orig.Attachments, e.Attachments) {
		known := map[string]Property{}
		kept := c.Props[:0:0]
		for _, p := range c.Props {
			if p.Name == "ATTACH" && p.Param("ENCODING") == "" {
				known[p.Value] = p
			} else {
				kept = append(kept, p)
			}
		}
		c.Props = kept
		for _, a := range e.Attachments {
			p, ok := known[a]
			if !ok {
				p = NewProp("ATTACH", a)
				if m := mimeFromURL(a); m != "" {
					p = p.With("FMTTYPE", m)
				}
			}
			c.Props = append(c.Props, p)
		}
	}
	// Alarms: regenerate display alarms only if they changed.
	if orig == nil || !slices.Equal(orig.Alarms, e.Alarms) {
		c.Children = slices.DeleteFunc(c.Children, func(ch *Component) bool { return strings.EqualFold(ch.Name, "VALARM") })
		for _, m := range e.Alarms {
			a := NewComponent("VALARM")
			desc := e.Summary
			if desc == "" {
				desc = "Reminder"
			}
			a.Props = []Property{NewProp("ACTION", "DISPLAY"), NewProp("DESCRIPTION", EscapeText(desc)), NewProp("TRIGGER", FormatDuration(-m))}
			c.Children = append(c.Children, a)
		}
	}
	return c
}

func mimeFromURL(u string) string {
	u = strings.ToLower(u)
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	switch u[strings.LastIndexByte(u, '.')+1:] {
	case "jpg", "jpeg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	case "heic":
		return "image/heic"
	case "avif":
		return "image/avif"
	}
	return ""
}

// ParseDuration reads an RFC 5545 duration such as -PT15M, P1D or P1W.
func ParseDuration(s string) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	neg := strings.HasPrefix(s, "-")
	s, ok := strings.CutPrefix(strings.TrimLeft(s, "+-"), "P")
	if !ok {
		return 0, false
	}
	var total time.Duration
	num, inTime := "", false
	for _, ch := range s {
		if ch == 'T' {
			inTime = true
			continue
		}
		if ch >= '0' && ch <= '9' {
			num += string(ch)
			continue
		}
		n, err := strconv.Atoi(num)
		if err != nil {
			return 0, false
		}
		num = ""
		unit := time.Duration(0)
		switch {
		case ch == 'W':
			unit = 7 * 24 * time.Hour
		case ch == 'D':
			unit = 24 * time.Hour
		case ch == 'H' && inTime:
			unit = time.Hour
		case ch == 'M' && inTime:
			unit = time.Minute
		case ch == 'S' && inTime:
			unit = time.Second
		default:
			return 0, false
		}
		total += time.Duration(n) * unit
	}
	if neg {
		total = -total
	}
	return total, true
}

func FormatDuration(minutes int) string {
	sign := ""
	if minutes < 0 {
		sign, minutes = "-", -minutes
	}
	switch {
	case minutes == 0:
		return "PT0S"
	case minutes%1440 == 0:
		return fmt.Sprintf("%sP%dD", sign, minutes/1440)
	case minutes%60 == 0:
		return fmt.Sprintf("%sPT%dH", sign, minutes/60)
	}
	return fmt.Sprintf("%sPT%dM", sign, minutes)
}

// Object is one CalDAV resource: a VCALENDAR with a master and its overrides.
type Object struct {
	Calendar *Component
	Events   []*Event
}

func ParseObject(ics string) (*Object, error) {
	c, err := Parse(ics)
	if err != nil {
		return nil, err
	}
	o := &Object{Calendar: c}
	for _, ch := range c.ChildrenNamed("VEVENT") {
		if e := eventFrom(ch); e != nil {
			o.Events = append(o.Events, e)
		}
	}
	return o, nil
}

func NewObject(e *Event) *Object {
	c := NewComponent("VCALENDAR")
	c.Props = []Property{NewProp("VERSION", "2.0"), NewProp("PRODID", ProdID)}
	return &Object{Calendar: c, Events: []*Event{e}}
}

func (o *Object) Clone() *Object {
	c := &Object{Calendar: o.Calendar.Clone()}
	for _, e := range o.Events {
		c.Events = append(c.Events, e.Clone())
	}
	return c
}

func (o *Object) UID() string {
	if len(o.Events) == 0 {
		return ""
	}
	return o.Events[0].UID
}

func (o *Object) masterIndex() int {
	return slices.IndexFunc(o.Events, func(e *Event) bool { return e.RecurrenceID == nil })
}

// Master is the series' main event (or the first override if there is none).
func (o *Object) Master() *Event {
	if len(o.Events) == 0 {
		return nil
	}
	return o.Events[max(0, o.masterIndex())]
}

func (o *Object) ICS() string {
	c := o.Calendar.Clone()
	c.Children = slices.DeleteFunc(c.Children, func(ch *Component) bool { return strings.EqualFold(ch.Name, "VEVENT") })
	for _, e := range o.Events {
		c.Children = append(c.Children, e.component())
	}
	return c.ICS()
}
