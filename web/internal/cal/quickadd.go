package cal

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Clock is a time of day in minutes since midnight.
type Clock int

func (c Clock) String() string { return fmt.Sprintf("%02d:%02d", c/60, c%60) }

// on is the clock time on a day (safe on DST change days).
func (c Clock) on(d Date, loc *time.Location) time.Time {
	return time.Date(d.Y, d.M, d.D, int(c)/60, int(c)%60, 0, 0, loc)
}

// QuickAdd is what was understood from a line such as
// "Lunch with Susan tomorrow 12-1:30pm at DiBella's /work !15m".
type QuickAdd struct {
	Title     string
	Date      *Date
	Start     *Clock
	End       *Clock
	EndDate   *Date
	Duration  time.Duration
	AllDay    bool
	Location  string
	URL       string
	Calendar  string
	AlertMins *int
	RRule     string
}

// Resolve gives a concrete span, using defaultMinutes when no end was given.
func (q *QuickAdd) Resolve(today Date, defaultMinutes int, loc *time.Location) Span {
	date := today
	if q.Date != nil {
		date = *q.Date
	}
	if q.Start != nil && !q.AllDay {
		start := q.Start.on(date, loc)
		if q.End != nil {
			endDate := date
			if q.EndDate != nil {
				endDate = *q.EndDate
			}
			end := q.End.on(endDate, loc)
			if !end.After(start) {
				end = q.End.on(endDate.Add(1), loc)
			}
			return Span{Start: start, End: end}
		}
		d := q.Duration
		if d == 0 {
			d = time.Duration(defaultMinutes) * time.Minute
		}
		return Span{Start: start, End: start.Add(d)}
	}
	days := 1
	if q.EndDate != nil {
		days = q.EndDate.Sub(date) + 1
	} else if q.Duration > 0 {
		days = int(q.Duration.Hours() / 24)
	}
	return Span{Start: date.In(loc), End: date.Add(max(1, days)).In(loc), AllDay: true}
}

type tok struct {
	raw, low string
	used     bool
}

type qparser struct {
	t          []tok
	q          *QuickAdd
	today      Date
	monthFirst bool
}

// ParseQuickAdd reads one line. monthFirst: 11/18 means November 18.
func ParseQuickAdd(input string, today Date, monthFirst bool) *QuickAdd {
	p := &qparser{t: tokenize(input), q: &QuickAdd{}, today: today, monthFirst: monthFirst}
	q := p.q
	// URLs first: maps → location, meetings/other → url.
	for i := range p.t {
		t := &p.t[i]
		if !isHTTP(t.low) {
			continue
		}
		t.used = true
		if m := FindMaps(t.raw); m != nil {
			q.Location = m.Place
			if m.Place == "" {
				q.Location = m.URL
			} else if q.URL == "" {
				q.URL = m.URL
			}
		} else {
			q.URL = t.raw
		}
	}
	// /calendar and !alert
	for i := range p.t {
		t := &p.t[i]
		if t.used {
			continue
		}
		if c, ok := strings.CutPrefix(t.raw, "/"); ok && c != "" {
			q.Calendar, t.used = strings.ReplaceAll(c, "_", " "), true
		} else if a, ok := strings.CutPrefix(t.low, "!"); ok {
			if d, ok := shortDuration(a); ok {
				m := int(d.Minutes())
				q.AlertMins, t.used = &m, true
			}
		}
	}
	p.recurrence()
	p.dates()
	p.times()
	p.location()
	// Recurrence by weekday without a date: the first occurrence.
	if _, by, ok := strings.Cut(q.RRule, "BYDAY="); ok && q.Date == nil {
		// With several days (every weekday), start on the soonest of them.
		days := strings.Split(cutAny(by, ";"), ",")
		for i := range 7 {
			d := today.Add(i)
			if slices.Contains(days, icalDays[(int(d.Weekday())+6)%7]) {
				q.Date = &d
				break
			}
		}
	}
	var words []string
	for _, t := range p.t {
		if !t.used {
			words = append(words, t.raw)
		}
	}
	q.Title = cleanTitle(words)
	return q
}

var isoRe = regexp.MustCompile(`^\d{4}-\d\d-\d\d[,.]?$`)

func tokenize(input string) []tok {
	var out []string
	for _, w := range strings.Fields(input) {
		// Split ranges glued together: "3-4pm", "10:00–11:30", but not ISO dates.
		if !isHTTP(w) && !isoRe.MatchString(w) && strings.ContainsAny(w, "-–") && w[0] >= '0' && w[0] <= '9' {
			for i, part := range strings.Split(strings.ReplaceAll(w, "–", "-"), "-") {
				if i > 0 {
					out = append(out, "-")
				}
				if part != "" {
					out = append(out, part)
				}
			}
			continue
		}
		if w == "–" {
			w = "-"
		}
		out = append(out, w)
	}
	toks := make([]tok, len(out))
	for i, w := range out {
		toks[i] = tok{raw: w, low: strings.TrimRight(strings.ToLower(w), ",.")}
	}
	return toks
}

var fillers = []string{"at", "on", "from", "to", "in", "for", "every", "-", "@"}

func cleanTitle(ws []string) string {
	is := func(w string, set ...string) bool { return slices.Contains(set, strings.ToLower(w)) }
	for len(ws) > 0 && is(ws[len(ws)-1], fillers...) {
		ws = ws[:len(ws)-1]
	}
	for len(ws) > 0 && is(ws[0], "on", "at", "-") {
		ws = ws[1:]
	}
	// Drop connectors left dangling in the middle ("Lunch on with Sue").
	var out []string
	for i, w := range ws {
		if is(w, "on", "at") && i+1 < len(ws) && is(ws[i+1], fillers...) {
			continue
		}
		out = append(out, w)
	}
	return strings.TrimRight(strings.Join(out, " "), ", ")
}

var shortDurRe = regexp.MustCompile(`^(\d{1,5})\s*(m|min|mins|minute|minutes|h|hr|hrs|hour|hours|d|day|days|w|wk|week|weeks)$`)

func shortDuration(s string) (time.Duration, bool) {
	m := shortDurRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, false
	}
	n, _ := strconv.Atoi(m[1])
	unit := map[byte]time.Duration{'m': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[m[2][0]]
	return time.Duration(n) * unit, true
}

var weekdays = map[string]time.Weekday{
	"mon": 1, "monday": 1, "tue": 2, "tues": 2, "tuesday": 2, "wed": 3, "weds": 3, "wednesday": 3,
	"thu": 4, "thur": 4, "thurs": 4, "thursday": 4, "fri": 5, "friday": 5, "sat": 6, "saturday": 6, "sun": 0, "sunday": 0,
}

func parseMonth(s string) time.Month {
	if s == "sept" {
		return time.September
	}
	if len(s) < 3 {
		return 0
	}
	// Words that merely start like a month ("mayor", "decide") don't count.
	for m := time.January; m <= time.December; m++ {
		if strings.HasPrefix(strings.ToLower(m.String()), s) {
			return m
		}
	}
	return 0
}

var dayRe = regexp.MustCompile(`^(\d{1,2})(?:st|nd|rd|th)?$`)

func dayNumber(s string) int {
	if m := dayRe.FindStringSubmatch(s); m != nil {
		if d, _ := strconv.Atoi(m[1]); d >= 1 && d <= 31 {
			return d
		}
	}
	return 0
}

// newDate rejects days that don't exist, such as 31 April.
func newDate(y int, m time.Month, d int) *Date {
	x := Date{y, m, d}
	if m < 1 || m > 12 || DateOf(x.utc()) != x {
		return nil
	}
	return &x
}

func nextWeekday(from Date, w time.Weekday, includeToday bool) Date {
	if !includeToday {
		from = from.Add(1)
	}
	return from.Add((int(w) - int(from.Weekday()) + 7) % 7)
}

// upcoming is a date without a year: this year, or next year if it has passed.
func (p *qparser) upcoming(m time.Month, d int) *Date {
	x := newDate(p.today.Y, m, d)
	if x == nil || x.Before(p.today) {
		if y := newDate(p.today.Y+1, m, d); y != nil {
			return y
		}
	}
	return x
}

// low returns token i's lower-case text, or "" when missing or already used.
func (p *qparser) low(i int) string {
	if i < 0 || i >= len(p.t) || p.t[i].used {
		return ""
	}
	return p.t[i].low
}

func (p *qparser) use(from, to int) {
	for i := from; i < to; i++ {
		p.t[i].used = true
	}
}

func (p *qparser) recurrence() {
	simple := map[string]string{"daily": "DAILY", "weekly": "WEEKLY", "monthly": "MONTHLY", "yearly": "YEARLY", "annually": "YEARLY"}
	units := map[string]string{
		"day": "FREQ=DAILY", "week": "FREQ=WEEKLY", "month": "FREQ=MONTHLY", "year": "FREQ=YEARLY",
		"weekday": "FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR", "weekend": "FREQ=WEEKLY;BYDAY=SA,SU",
	}
	for i := range p.t {
		w := p.low(i)
		if f, ok := simple[w]; ok {
			p.q.RRule = "FREQ=" + f
			p.use(i, i+1)
			continue
		}
		if w != "every" {
			continue
		}
		j, interval := i+1, 1
		if k, err := strconv.Atoi(p.low(j)); err == nil && k > 0 {
			interval = k
			j++
		} else if p.low(j) == "other" {
			interval = 2
			j++
		}
		unit := p.low(j)
		rule := units[strings.TrimSuffix(unit, "s")]
		if rule == "" {
			wd, ok := weekdays[unit]
			if !ok {
				wd, ok = weekdays[strings.TrimSuffix(unit, "s")]
			}
			if !ok {
				continue
			}
			rule = "FREQ=WEEKLY;BYDAY=" + icalDays[(int(wd)+6)%7]
		}
		if interval > 1 {
			rule += fmt.Sprintf(";INTERVAL=%d", interval)
		}
		p.q.RRule = rule
		p.use(i, j+1)
	}
}

func (p *qparser) dates() {
	q := p.q
	for i := 0; i < len(p.t); {
		w, next := p.low(i), p.low(i+1)
		if w == "" {
			i++
			continue
		}
		if w == "all-day" || w == "allday" {
			q.AllDay = true
			p.use(i, i+1)
			i++
			continue
		}
		if w == "all" && next == "day" {
			q.AllDay = true
			p.use(i, i+2)
			i += 2
			continue
		}
		date, n := p.dateAt(i)
		if date == nil {
			i++
			continue
		}
		if w == "tonight" && q.Start == nil {
			c := Clock(19 * 60)
			q.Start = &c
		}
		if p.low(i-1) == "on" {
			p.use(i-1, i)
		}
		p.use(i, i+n)
		if q.Date == nil {
			q.Date = date
			// "dec 24 - dec 26": the dash belongs to the range.
		} else if q.EndDate == nil && !date.Before(*q.Date) {
			q.EndDate = date
			if l := p.low(i - 1); l == "-" || l == "to" || l == "until" || l == "till" {
				p.use(i-1, i)
			}
		}
		i += n
	}
}

// dateAt reads a date starting at token i and says how many tokens it took.
func (p *qparser) dateAt(i int) (*Date, int) {
	w, next, today := p.low(i), p.low(i+1), p.today
	add := func(n int) *Date { d := today.Add(n); return &d }
	switch w {
	case "today", "tonight":
		return add(0), 1
	case "tomorrow", "tmr", "tmrw", "tom":
		return add(1), 1
	case "yesterday":
		return add(-1), 1
	case "next", "this":
		if wd, ok := weekdays[next]; ok {
			d := nextWeekday(today, wd, w == "this")
			// "next friday" on a Wednesday is Friday of next week, like most apps.
			_, w1 := d.utc().ISOWeek()
			_, w2 := today.utc().ISOWeek()
			if w == "next" && w1 == w2 {
				d = d.Add(7)
			}
			return &d, 2
		}
		switch next {
		case "week":
			d := nextWeekday(today, time.Monday, false)
			return &d, 2
		case "month":
			d := DateOf(time.Date(today.Y, today.M+1, 1, 0, 0, 0, 0, time.UTC))
			return &d, 2
		}
		return nil, 0
	case "in":
		k, err := strconv.Atoi(next)
		if err != nil || k < 0 || k > 5000 {
			return nil, 0
		}
		switch strings.TrimSuffix(p.low(i+2), "s") {
		case "day":
			return add(k), 3
		case "week":
			return add(7 * k), 3
		case "month":
			first := time.Date(today.Y, today.M+time.Month(k), 1, 0, 0, 0, 0, time.UTC)
			last := first.AddDate(0, 1, -1).Day()
			return newDate(first.Year(), first.Month(), min(today.D, last)), 3
		}
		return nil, 0
	}
	if wd, ok := weekdays[w]; ok {
		d := nextWeekday(today, wd, true)
		return &d, 1
	}
	year := func(j int) int {
		y, err := strconv.Atoi(p.low(j))
		if err != nil || y <= 1900 || y > 9999 {
			return 0
		}
		// "24 nov 2000-2100" is a time range, "24 nov 2027" is a year.
		return y
	}
	if m := parseMonth(w); m != 0 { // "nov 18", "november 18th 2027"
		d := dayNumber(next)
		if d == 0 {
			return nil, 0
		}
		if y := year(i + 2); y != 0 {
			return newDate(y, m, d), 3
		}
		return p.upcoming(m, d), 2
	}
	if d := dayNumber(w); d != 0 { // "18 nov", "18th of november"
		mi := i + 1
		if next == "of" {
			mi++
		}
		m := parseMonth(p.low(mi))
		if m == 0 {
			return nil, 0
		}
		if y := year(mi + 1); y != 0 {
			return newDate(y, m, d), mi + 2 - i
		}
		return p.upcoming(m, d), mi + 1 - i
	}
	return p.numericDate(w), 1
}

var numDateRe = regexp.MustCompile(`^(\d{1,2})([/.])(\d{1,2})(?:[/.](\d{4}|\d{2}))?$`)

func (p *qparser) numericDate(w string) *Date {
	if t, err := time.Parse("2006-01-02", w); err == nil {
		d := DateOf(t)
		return &d
	}
	m := numDateRe.FindStringSubmatch(w)
	if m == nil || m[2] == "." && m[4] == "" { // "1.30" is a time
		return nil
	}
	d, _ := strconv.Atoi(m[1])
	mon, _ := strconv.Atoi(m[3])
	if p.monthFirst {
		d, mon = mon, d
	}
	if m[4] == "" {
		return p.upcoming(time.Month(mon), d)
	}
	y, _ := strconv.Atoi(m[4])
	if y < 100 {
		y += 2000
	}
	return newDate(y, time.Month(mon), d)
}

type meridiem int

const (
	unknown meridiem = iota
	am
	pm
)

type timeTok struct {
	h, m int
	mer  meridiem
	h24  bool // clearly 24-hour
}

func (t timeTok) clock() Clock {
	h := t.h
	if t.mer == pm && h < 12 {
		h += 12
	} else if t.mer == am && h == 12 {
		h = 0
	}
	return Clock(h*60 + t.m)
}

// guess picks am/pm for a bare hour like a human would:
// 1–7 → afternoon, 8–11 → morning, 12 → noon.
func (t timeTok) guess() timeTok {
	if t.mer != unknown || t.h24 || t.h >= 13 {
		return t
	}
	t.mer = am
	if t.h <= 7 || t.h == 12 {
		t.mer = pm
	}
	return t
}

var timeRe = regexp.MustCompile(`^(\d{1,2})(?:[:.](\d{2}))?(h?)(am|a\.m|a|pm|p\.m|p)?$|^(\d{2})(\d{2})h$`)

// timeAt reads a time at token i (and a following "am"/"pm" token). With
// needsMarker, a bare number is not a time.
func (p *qparser) timeAt(i int, needsMarker bool) (timeTok, int) {
	w := p.low(i)
	switch w {
	case "":
		return timeTok{}, 0
	case "noon", "midday":
		return timeTok{h: 12, mer: pm, h24: true}, 1
	case "midnight":
		return timeTok{h24: true}, 1
	}
	g := timeRe.FindStringSubmatch(w)
	if g == nil {
		return timeTok{}, 0
	}
	hs, ms, n := g[1], g[2], 1
	if g[5] != "" {
		hs, ms = g[5], g[6]
	}
	t := timeTok{}
	t.h, _ = strconv.Atoi(hs)
	t.m, _ = strconv.Atoi(ms)
	mer := g[4]
	if mer == "" {
		switch nx := p.low(i + 1); nx {
		case "am", "a.m", "pm", "p.m":
			mer, n = nx, 2
		}
	}
	if mer != "" {
		t.mer = am
		if mer[0] == 'p' {
			t.mer = pm
		}
	}
	if t.h > 23 || t.m > 59 || t.mer != unknown && t.h > 12 || needsMarker && t.mer == unknown && ms == "" {
		return timeTok{}, 0
	}
	t.h24 = t.mer == unknown && (t.h >= 13 || t.h == 0 || ms != "" && len(hs) == 2 && hs[0] == '0')
	return t, n
}

func (p *qparser) times() {
	q := p.q
	rangeWord := func(i int) bool { return slices.Contains([]string{"-", "to", "until", "till"}, p.low(i)) }
	for i := 0; i < len(p.t); {
		w := p.low(i)
		if w == "" {
			i++
			continue
		}
		if w == "for" { // "for 2h", "for 30 min"
			if d, ok := shortDuration(p.low(i + 1)); ok {
				q.Duration = d
				p.use(i, i+2)
				i += 2
				continue
			}
			if d, ok := shortDuration(p.low(i+1) + p.low(i+2)); ok {
				q.Duration = d
				p.use(i, i+3)
				i += 3
				continue
			}
		}
		at := i
		lead := slices.Contains([]string{"at", "@", "from", "by"}, w)
		if lead {
			at++
		}
		// Bare numbers need am/pm or a colon, unless introduced by "at"/"from"
		// or followed by a range ("12 - 1:30 pm").
		t1, n := p.timeAt(at, !lead)
		if n == 0 {
			if t, m := p.timeAt(at, false); m > 0 && rangeWord(at+m) {
				if _, e := p.timeAt(at+m+1, false); e > 0 {
					t1, n = t, m
				}
			}
		}
		if n == 0 {
			i++
			continue
		}
		end := at + n
		var stop *Clock
		if rangeWord(end) {
			if t2, m := p.timeAt(end+1, false); m > 0 {
				end += 1 + m
				t2 = t2.guess()
				if t1.mer == unknown && !t1.h24 {
					// Borrow the end's meridiem unless that puts the start after the end.
					c := t1
					c.mer = t2.mer
					if c.mer == unknown || c.clock() > t2.clock() {
						c.mer = am
					}
					t1 = c
				}
				c := t2.clock()
				stop = &c
			}
		}
		t1 = t1.guess()
		if q.Start == nil || w != "" && slices.ContainsFunc(p.t, func(t tok) bool { return t.used && t.low == "tonight" }) && q.End == nil {
			c := t1.clock()
			q.Start, q.End = &c, stop
			p.use(i, end)
		}
		i = end
	}
}

// location: the last unused "at"/"@" and the unused words after it.
func (p *qparser) location() {
	if p.q.Location != "" {
		return
	}
	for i := len(p.t) - 1; i >= 0; i-- {
		if l := p.low(i); l != "at" && l != "@" {
			continue
		}
		var words []string
		j := i + 1
		for ; j < len(p.t) && !p.t[j].used; j++ {
			words = append(words, p.t[j].raw)
		}
		if len(words) > 0 {
			p.q.Location = strings.Join(words, " ")
			p.use(i, j)
		}
		return
	}
}
