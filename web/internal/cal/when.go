package cal

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // the container image has no zone files
)

// Date is a calendar day without a zone.
type Date struct {
	Y int
	M time.Month
	D int
}

func DateOf(t time.Time) Date { y, m, d := t.Date(); return Date{y, m, d} }

func ParseDate(s string) (Date, error) {
	t, err := time.Parse("2006-01-02", s)
	return DateOf(t), err
}

func (d Date) utc() time.Time                  { return time.Date(d.Y, d.M, d.D, 0, 0, 0, 0, time.UTC) }
func (d Date) In(loc *time.Location) time.Time { return time.Date(d.Y, d.M, d.D, 0, 0, 0, 0, loc) }
func (d Date) Add(days int) Date               { return DateOf(d.utc().AddDate(0, 0, days)) }
func (d Date) Weekday() time.Weekday           { return d.utc().Weekday() }
func (d Date) String() string                  { return fmt.Sprintf("%04d-%02d-%02d", d.Y, d.M, d.D) }
func (d Date) Before(o Date) bool              { return d.utc().Before(o.utc()) }

// Sub is the number of days from o to d.
func (d Date) Sub(o Date) int { return int(d.utc().Sub(o.utc()).Hours() / 24) }

// Kind says how a When is anchored.
type Kind int

const (
	KindDate     Kind = iota // all-day (VALUE=DATE)
	KindInstant              // a real instant; TZID is its zone, "" = UTC
	KindFloating             // wall clock without a usable zone, read as local time
)

// When is a DTSTART/DTEND style value.
type When struct {
	Kind Kind
	Day  Date      // KindDate
	T    time.Time // KindInstant: UTC instant. KindFloating: wall clock, stored as UTC.
	// Zone of an instant. For floating values: the zone name we could not
	// resolve (say a Windows name), so an untouched value is written back as is.
	TZID string
}

func OnDate(d Date) When { return When{Kind: KindDate, Day: d} }

// At is an instant written in t's zone (UTC if the zone has no IANA name).
func At(t time.Time) When {
	name := t.Location().String()
	if name == "UTC" || name == "Local" || ParseTZ(name) == nil {
		name = ""
	}
	return When{Kind: KindInstant, T: t.UTC(), TZID: name}
}

func (w When) IsDate() bool { return w.Kind == KindDate }

// In is the start of this value in loc (dates give local midnight).
func (w When) In(loc *time.Location) time.Time {
	switch w.Kind {
	case KindDate:
		return w.Day.In(loc)
	case KindFloating:
		return wallIn(w.T, loc)
	}
	return w.T.In(loc)
}

func (w When) DateIn(loc *time.Location) Date {
	if w.Kind == KindDate {
		return w.Day
	}
	return DateOf(w.In(loc))
}

// zone is the zone the value's wall clock belongs to.
func (w When) zone(loc *time.Location) *time.Location {
	if w.Kind == KindInstant {
		if tz := ParseTZ(w.TZID); tz != nil {
			return tz
		}
		return time.UTC
	}
	return loc
}

func (w When) Shifted(d time.Duration) When {
	if w.Kind == KindDate {
		w.Day = w.Day.Add(int(d.Hours() / 24))
	} else {
		w.T = w.T.Add(d)
	}
	return w
}

// Key matches RECURRENCE-ID / EXDATE against instances. It doesn't depend on
// the viewer's zone, so a key stays valid when that changes.
func (w When) Key() int64 {
	if w.Kind == KindDate {
		return w.Day.utc().Unix()
	}
	return w.T.Unix()
}

// wallIn reads t's clock digits as a time in loc.
func wallIn(t time.Time, loc *time.Location) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, loc)
}

// ParseTZ resolves an IANA zone name, or nil.
func ParseTZ(name string) *time.Location {
	name = strings.TrimLeft(name, "/")
	if name == "" || name == "Local" {
		return nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	return loc
}

const (
	icsDate  = "20060102"
	icsLocal = "20060102T150405"
	icsUTC   = "20060102T150405Z"
)

func parseWhen(p Property) (When, bool) {
	v := strings.TrimSpace(p.Value)
	if strings.EqualFold(p.Param("VALUE"), "DATE") || len(v) == 8 {
		t, err := time.Parse(icsDate, v)
		return OnDate(DateOf(t)), err == nil
	}
	if strings.HasSuffix(v, "Z") {
		t, err := time.Parse(icsUTC, v)
		return When{Kind: KindInstant, T: t}, err == nil
	}
	wall, err := time.Parse(icsLocal, v)
	if err != nil {
		return When{}, false
	}
	tzid := p.Param("TZID")
	if tz := ParseTZ(tzid); tz != nil {
		return When{Kind: KindInstant, T: wallIn(wall, tz).UTC(), TZID: tz.String()}, true
	}
	return When{Kind: KindFloating, T: wall, TZID: tzid}, true
}

func parseWhenPtr(p *Property) *When {
	if p == nil {
		return nil
	}
	if w, ok := parseWhen(*p); ok {
		return &w
	}
	return nil
}

func (w When) prop(name string) Property {
	switch w.Kind {
	case KindDate:
		return NewProp(name, w.Day.utc().Format(icsDate)).With("VALUE", "DATE")
	case KindFloating:
		p := NewProp(name, w.T.Format(icsLocal))
		if w.TZID != "" {
			p = p.With("TZID", w.TZID)
		}
		return p
	}
	if tz := ParseTZ(w.TZID); tz != nil {
		return NewProp(name, w.T.In(tz).Format(icsLocal)).With("TZID", tz.String())
	}
	return NewProp(name, w.T.UTC().Format(icsUTC))
}
