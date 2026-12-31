package cal

import (
	"slices"
	"strings"
	"time"

	"github.com/teambition/rrule-go"
)

// Occurrence is one concrete instance of an event.
type Occurrence struct {
	Index        int   // into Object.Events
	RecurrenceID *When // set for instances of a series: its original start
	Start, End   time.Time
	AllDay       bool
}

// LastDay is the last day the occurrence touches (all-day ends are exclusive).
func (o Occurrence) LastDay() Date {
	if !o.End.After(o.Start) {
		return DateOf(o.Start)
	}
	return DateOf(o.End.Add(-time.Second))
}

const (
	maxInstances = 1000
	maxSteps     = 200_000 // stops a hostile or absurd rule from spinning
)

func overlaps(start, end, from, to time.Time) bool {
	if !end.After(start) {
		end = start.Add(time.Minute)
	}
	return start.Before(to) && end.After(from)
}

// Expand returns the occurrences of o overlapping [from, to), in loc.
func Expand(o *Object, from, to time.Time, loc *time.Location) []Occurrence {
	var out []Occurrence
	push := func(i int, rid *When) {
		e := o.Events[i]
		s, n := e.Start.In(loc), e.End.In(loc)
		if overlaps(s, n, from, to) {
			out = append(out, Occurrence{i, rid, s, n, e.AllDay()})
		}
	}
	mi := o.masterIndex()
	if mi < 0 {
		// Overrides only: we were invited to a single instance.
		for i, e := range o.Events {
			push(i, e.RecurrenceID)
		}
		return out
	}
	m := o.Events[mi]
	if m.RRule == "" {
		push(mi, nil)
		return out
	}
	overridden := map[int64]bool{}
	for i, e := range o.Events {
		if e.RecurrenceID == nil {
			continue
		}
		overridden[e.RecurrenceID.Key()] = true
		if p := e.Component.Prop("STATUS"); p != nil && strings.EqualFold(p.Value, "CANCELLED") {
			continue
		}
		push(i, e.RecurrenceID)
	}
	dur, days := m.Duration(loc), m.days(loc)
	for _, w := range instances(m, from.Add(-dur-24*time.Hour), to, loc) {
		if overridden[w.Key()] {
			continue
		}
		start := w.In(loc)
		end := start.Add(dur)
		if m.AllDay() {
			end = w.Day.Add(days).In(loc)
		}
		if overlaps(start, end, from, to) {
			out = append(out, Occurrence{mi, &w, start, end, m.AllDay()})
		}
	}
	slices.SortStableFunc(out, func(a, b Occurrence) int { return a.Start.Compare(b.Start) })
	return out
}

// instances lists the original starts of m's series inside [from, to).
// The rule runs on the series' own wall clock, so it survives DST changes.
func instances(m *Event, from, to time.Time, loc *time.Location) []When {
	zone := m.Start.zone(loc)
	if m.Start.IsDate() {
		zone = time.UTC
	}
	first := m.Start.In(zone)
	single := []When{m.Start}
	opt, err := parseRule(m.RRule, m.Start, zone, loc)
	if err != nil || opt.Freq == rrule.MINUTELY || opt.Freq == rrule.SECONDLY {
		return single
	}
	opt.Dtstart = first
	rule, err := rrule.NewRRule(*opt)
	if err != nil {
		return single
	}
	skip := map[int64]bool{}
	skipDay := map[Date]bool{}
	for _, x := range m.ExDates {
		if x.IsDate() && !m.Start.IsDate() {
			skipDay[x.Day] = true
		} else {
			skip[x.Key()] = true
		}
	}
	var out []When
	next := rule.Iterator()
	for range maxSteps {
		t, ok := next()
		if !ok || len(out) >= maxInstances {
			break
		}
		w := m.Start
		switch m.Start.Kind {
		case KindDate:
			w.Day = DateOf(t)
		case KindFloating:
			w.T = wallIn(t, time.UTC)
		default:
			w.T = t.UTC()
		}
		at := w.In(loc)
		if !at.Before(to) {
			break
		}
		if at.Before(from) || skip[w.Key()] || skipDay[DateOf(t)] {
			continue
		}
		out = append(out, w)
	}
	return out
}

// parseRule reads an RRULE. UNTIL is handled here because clients write it in
// every combination of date, UTC and local time.
func parseRule(rule string, start When, zone, loc *time.Location) (*rrule.ROption, error) {
	var until string
	var parts []string
	for _, kv := range strings.Split(strings.ToUpper(strings.TrimSpace(rule)), ";") {
		if v, ok := strings.CutPrefix(kv, "UNTIL="); ok {
			until = v
		} else if kv != "" {
			parts = append(parts, kv)
		}
	}
	opt, err := rrule.StrToROption(strings.Join(parts, ";"))
	if err != nil || until == "" {
		return opt, err
	}
	w, ok := parseWhen(NewProp("UNTIL", until))
	switch {
	case !ok:
	case start.IsDate():
		opt.Until = w.DateIn(loc).utc()
	case w.IsDate(): // the whole last day counts
		opt.Until = w.Day.Add(1).In(zone).Add(-time.Second)
	case w.Kind == KindFloating:
		opt.Until = wallIn(w.T, zone)
	default:
		opt.Until = w.T
	}
	return opt, nil
}
