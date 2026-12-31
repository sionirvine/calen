package cal

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Target is the occurrence an edit applies to.
type Target struct {
	Index        int
	RecurrenceID *When
	Start, End   time.Time
	AllDay       bool
}

func (t Target) Recurring() bool { return t.RecurrenceID != nil }

var ErrNoInstance = errors.New("that event no longer exists")

// FindInstance locates the occurrence with this instance key (nil = not a series).
func FindInstance(o *Object, key *int64, loc *time.Location) (Target, error) {
	mk := func(i int, rid *When) (Target, error) {
		e := o.Events[i]
		return Target{i, rid, e.Start.In(loc), e.End.In(loc), e.AllDay()}, nil
	}
	if key == nil {
		if i := o.masterIndex(); i >= 0 && o.Events[i].RRule == "" {
			return mk(i, nil)
		}
		return Target{}, ErrNoInstance
	}
	for i, e := range o.Events {
		if e.RecurrenceID != nil && e.RecurrenceID.Key() == *key {
			return mk(i, e.RecurrenceID)
		}
	}
	at := time.Unix(*key, 0)
	for _, x := range Expand(o, at.Add(-72*time.Hour), at.Add(72*time.Hour), loc) {
		if x.RecurrenceID != nil && x.RecurrenceID.Key() == *key {
			return Target{x.Index, x.RecurrenceID, x.Start, x.End, x.AllDay}, nil
		}
	}
	return Target{}, ErrNoInstance
}

// Span is a start and end as shown to the user. All-day ends are exclusive.
type Span struct {
	Start, End time.Time
	AllDay     bool
}

// Fields are the editor's values. Nil pointers mean "leave as it is".
type Fields struct {
	Title    string
	Location string
	URL      string
	Notes    string
	Images   []string
	Span     Span
	Alarm    **int   // set: replace all alarms with this one (inner nil = none)
	RRule    *string // set: replace the rule ("" = none)
}

type ChangeKind int

const (
	ChangeTimes ChangeKind = iota
	ChangeFields
	ChangeDelete
)

type Change struct {
	Kind   ChangeKind
	Span   Span    // ChangeTimes
	Fields *Fields // ChangeFields
}

func (c Change) span() Span {
	if c.Kind == ChangeFields {
		return c.Fields.Span
	}
	return c.Span
}

// whenLike writes t the way template is written (same zone where it has one).
func whenLike(template When, t time.Time, allDay bool, loc *time.Location) When {
	if allDay {
		return OnDate(DateOf(t.In(loc)))
	}
	switch {
	case template.Kind == KindInstant:
		template.T = t.UTC()
		return template
	case template.Kind == KindFloating && template.TZID == "":
		template.T = wallIn(t.In(loc), time.UTC)
		return template
	}
	return At(t.In(loc))
}

// setSpan moves an event, leaving values that didn't change untouched.
func (e *Event) setSpan(s Span, loc *time.Location) {
	if e.AllDay() != s.AllDay || !e.Start.In(loc).Equal(s.Start) {
		e.Start = whenLike(e.Start, s.Start, s.AllDay, loc)
	}
	if e.End.IsDate() != s.AllDay || !e.End.In(loc).Equal(s.End) {
		e.End = whenLike(e.End, s.End, s.AllDay, loc)
	}
}

func (e *Event) applyFields(f *Fields) {
	e.Summary = strings.TrimSpace(f.Title)
	loc, link, geo := strings.TrimSpace(f.Location), strings.TrimSpace(f.URL), e.Geo
	if loc != e.Location {
		geo = nil // coordinates of the old place
	}
	// A pasted Google Maps link becomes a real place name + coordinates.
	if m := FindMaps(loc); m != nil {
		if m.Place != "" {
			loc = m.Place
			if link == "" {
				link = m.URL
			}
		}
		if m.Geo != nil {
			geo = m.Geo
		}
	} else if m := FindMaps(link); m != nil {
		if m.Geo != nil && (loc == "" || loc == e.Location || loc == m.Place) {
			geo = m.Geo
		}
		if loc == "" {
			loc = m.Place
		}
	}
	placeChanged := loc != e.Location || !sameGeo(geo, e.Geo)
	e.Location, e.URL, e.Geo = loc, link, geo
	// Image links pasted into the notes as a block count too.
	notes, typed := SplitNotes(f.Notes)
	images := slices.Clone(f.Images)
	for _, u := range typed {
		if !slices.Contains(images, u) {
			images = append(images, u)
		}
	}
	e.setNotes(notes, images)
	if f.Alarm != nil {
		e.Alarms = nil
		if *f.Alarm != nil {
			e.Alarms = []int{**f.Alarm}
		}
	}
	if f.RRule != nil {
		e.RRule = *f.RRule
	}
	if placeChanged {
		e.syncAppleLocation()
	}
}

func sameGeo(a, b *Geo) bool {
	return a == b || a != nil && b != nil && *a == *b
}

// syncAppleLocation keeps X-APPLE-STRUCTURED-LOCATION in step with
// LOCATION/GEO so iOS and macOS show a map.
func (e *Event) syncAppleLocation() {
	e.Component.Remove("X-APPLE-STRUCTURED-LOCATION")
	if e.Geo != nil && e.Location != "" {
		title := strings.NewReplacer(`"`, "'", "\n", " ", "\r", "").Replace(e.Location)
		e.Component.Props = append(e.Component.Props,
			NewProp("X-APPLE-STRUCTURED-LOCATION", fmt.Sprintf("geo:%.6f,%.6f", e.Geo.Lat, e.Geo.Lng)).
				With("VALUE", "URI").With("X-APPLE-RADIUS", "70").With("X-TITLE", title))
	}
}

// NewEventFromFields builds a new event as entered in the editor.
func NewEventFromFields(f *Fields, loc *time.Location) *Event {
	start, end := At(f.Span.Start.In(loc)), At(f.Span.End.In(loc))
	if f.Span.AllDay {
		start, end = OnDate(DateOf(f.Span.Start.In(loc))), OnDate(DateOf(f.Span.End.In(loc)))
	}
	e := NewEvent("", start, end)
	e.applyFields(f)
	if e.Summary == "" {
		e.Summary = "New event"
	}
	return e
}

// Apply returns o with the change made, or nil if the whole object should be
// deleted. all = the whole series, otherwise only the target instance.
func Apply(orig *Object, t Target, c Change, all bool, loc *time.Location) *Object {
	o := orig.Clone()
	if !t.Recurring() {
		if c.Kind == ChangeDelete {
			return nil
		}
		o.Events[t.Index].change(c, loc)
		return o
	}
	if all {
		if c.Kind == ChangeDelete {
			return nil
		}
		if o.masterIndex() >= 0 {
			o.changeSeries(t, c, loc)
			return o
		}
		// Only some dates of someone else's series: there is no series to change.
	}

	rid := *t.RecurrenceID
	if c.Kind == ChangeDelete {
		// Exclude the instance and drop any override for it.
		mi := o.masterIndex()
		if mi >= 0 {
			o.Events[mi].ExDates = append(o.Events[mi].ExDates, rid)
		}
		o.Events = slices.DeleteFunc(o.Events, func(e *Event) bool { return e.RecurrenceID != nil && e.RecurrenceID.Key() == rid.Key() })
		if len(o.Events) == 0 {
			return nil
		}
		return o
	}
	if o.Events[t.Index].RecurrenceID == nil {
		m := o.Events[t.Index]
		ov := m.Clone()
		ov.RRule, ov.ExDates, ov.RecurrenceID = "", nil, &rid
		for _, n := range []string{"RRULE", "RDATE", "EXDATE"} {
			ov.Component.Remove(n)
		}
		ov.Start = rid
		ov.End = whenLike(m.End, t.End, m.AllDay(), loc)
		o.Events = append(o.Events, ov)
		t.Index = len(o.Events) - 1
	}
	if c.Kind == ChangeFields {
		f := *c.Fields
		f.RRule = nil // an override never carries a rule
		c.Fields = &f
	}
	o.Events[t.Index].change(c, loc)
	return o
}

func (e *Event) change(c Change, loc *time.Location) {
	if c.Kind == ChangeFields {
		e.applyFields(c.Fields)
	}
	e.setSpan(c.span(), loc)
}

// changeSeries applies a change made on one instance to the whole series. Moves
// are carried over on the wall clock, so "one day later" stays the same time of
// day across a DST change.
func (o *Object) changeSeries(t Target, c Change, loc *time.Location) {
	m := o.Master()
	s := c.span()
	if c.Kind == ChangeFields {
		m.applyFields(c.Fields)
	}
	if s.AllDay == t.AllDay && s.Start.Equal(t.Start) && s.End.Equal(t.End) {
		return
	}
	zone := m.Start.zone(loc)
	oldDay := m.Start.DateIn(zone)
	shiftRule := func() {
		if c.Kind != ChangeFields || c.Fields.RRule == nil {
			m.RRule = shiftWeekdays(m.RRule, m.Start.DateIn(m.Start.zone(loc)).Sub(oldDay))
		}
	}
	if s.AllDay != m.AllDay() {
		// Exceptions are anchored to times that no longer exist.
		day := DateOf(m.Start.In(loc)).Add(DateOf(s.Start).Sub(DateOf(t.Start)))
		start := day.In(loc)
		if !s.AllDay {
			start = time.Date(day.Y, day.M, day.D, s.Start.Hour(), s.Start.Minute(), 0, 0, loc)
		}
		end := start.Add(s.End.Sub(s.Start))
		if s.AllDay {
			end = day.Add(max(1, DateOf(s.End).Sub(DateOf(s.Start)))).In(loc)
		}
		m.Start, m.End = whenLike(m.Start, start, s.AllDay, loc), whenLike(m.End, end, s.AllDay, loc)
		shiftRule()
		m.ExDates = nil
		o.Events = slices.DeleteFunc(o.Events, func(e *Event) bool { return e.RecurrenceID != nil })
		return
	}

	wall := func(x time.Time) time.Time { return wallIn(x.In(zone), time.UTC) }
	delta := wall(s.Start).Sub(wall(t.Start))
	if m.AllDay() {
		zone = loc
		delta = time.Duration(DateOf(s.Start).Sub(DateOf(t.Start))) * 24 * time.Hour
	}
	days := 0 // how far the series moves on the calendar
	move := func(w When) When {
		switch w.Kind {
		case KindDate:
			w.Day = w.Day.Add(days)
		case KindFloating:
			w.T = w.T.Add(delta)
		default:
			w.T = wallIn(wall(w.T).Add(delta), zone).UTC()
		}
		return w
	}
	if delta != 0 {
		if m.AllDay() {
			days = int(delta / (24 * time.Hour))
		}
		m.Start = move(m.Start)
		days = m.Start.DateIn(zone).Sub(oldDay)
		for i := range m.ExDates {
			m.ExDates[i] = move(m.ExDates[i])
		}
		for _, e := range o.Events {
			if e.RecurrenceID != nil {
				r := move(*e.RecurrenceID)
				e.RecurrenceID = &r
			}
		}
		shiftRule()
	}
	if m.AllDay() {
		m.End = OnDate(m.Start.Day.Add(max(1, DateOf(s.End).Sub(DateOf(s.Start)))))
	} else {
		m.End = whenLike(m.End, m.Start.In(loc).Add(s.End.Sub(s.Start)), false, loc)
	}
}

var icalDays = []string{"MO", "TU", "WE", "TH", "FR", "SA", "SU"}

// shiftWeekdays moves a weekly rule's BYDAY along with its start. Otherwise a
// series "every Tuesday" dragged to Wednesday would keep happening on Tuesdays.
func shiftWeekdays(rule string, days int) string {
	days = ((days % 7) + 7) % 7
	if days == 0 || !strings.Contains(strings.ToUpper(rule), "FREQ=WEEKLY") {
		return rule
	}
	parts := strings.Split(rule, ";")
	for i, p := range parts {
		k, v, _ := strings.Cut(p, "=")
		if !strings.EqualFold(k, "BYDAY") {
			continue
		}
		list := strings.Split(strings.ToUpper(v), ",")
		for j, d := range list {
			n := slices.Index(icalDays, strings.TrimSpace(d))
			if n < 0 {
				return rule
			}
			list[j] = icalDays[(n+days)%7]
		}
		parts[i] = "BYDAY=" + strings.Join(list, ",")
	}
	return strings.Join(parts, ";")
}
