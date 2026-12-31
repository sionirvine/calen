package server

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/teambition/rrule-go"

	"github.com/sionirvine/calen/web/internal/agenda"
	"github.com/sionirvine/calen/web/internal/cal"
	"github.com/sionirvine/calen/web/internal/store"
)

// Times go to and from the page as wall-clock text in the viewer's zone:
// "2026-11-20T15:00", or "2026-11-20" for all-day events (whose end is
// exclusive, as in iCalendar). The page never has to convert zones.
const (
	wallTime = "2006-01-02T15:04"
	wallDay  = "2006-01-02"
)

func wall(t time.Time, allDay bool) string {
	if allDay {
		return t.Format(wallDay)
	}
	return t.Format(wallTime)
}

// zone is the viewer's time zone. It is remembered for reminders.
func (s *Server) zone(r *http.Request) *time.Location {
	saved := agenda.Zone(s.st)
	name := r.Header.Get("X-Calen-TZ")
	if name == "" || name == saved.String() || name == "Local" {
		return saved
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return saved
	}
	agenda.SetZone(s.st, name)
	return loc
}

type occJSON struct {
	Cal       string       `json:"cal"`
	UID       string       `json:"uid"`
	Inst      *int64       `json:"inst"` // which instance of a series
	Rev       string       `json:"rev"`
	Title     string       `json:"title"`
	Start     string       `json:"start"`
	End       string       `json:"end"`
	AllDay    bool         `json:"allDay"`
	Location  string       `json:"location,omitempty"`
	Color     string       `json:"color"`
	Images    int          `json:"images,omitempty"`
	Alert     bool         `json:"alert,omitempty"`
	Recurring bool         `json:"recurring,omitempty"`
	ReadOnly  bool         `json:"readOnly,omitempty"`
	Meeting   *cal.Meeting `json:"meeting,omitempty"`
}

func toJSON(o agenda.Occ) occJSON {
	_, images := cal.SplitNotes(o.Event.Description)
	meet, _ := o.Event.Links()
	j := occJSON{Cal: o.CalID, UID: o.UID, Rev: o.Rev, Title: agenda.Title(o.Event), Start: wall(o.Start, o.AllDay), End: wall(o.End, o.AllDay),
		AllDay: o.AllDay, Location: o.Event.DisplayLocation(), Color: o.Color(), Images: len(images), Alert: len(o.Event.Alarms) > 0,
		Recurring: o.RecurrenceID != nil, ReadOnly: o.Calendar.ReadOnly, Meeting: meet}
	if o.RecurrenceID != nil {
		k := o.RecurrenceID.Key()
		j.Inst = &k
	}
	return j
}

func (s *Server) occurrences(w http.ResponseWriter, r *http.Request) error {
	from, err1 := cal.ParseDate(r.FormValue("from"))
	to, err2 := cal.ParseDate(r.FormValue("to"))
	if err1 != nil || err2 != nil || to.Sub(from) < 1 || to.Sub(from) > 400 {
		return failure(400, "Invalid dates")
	}
	loc := s.zone(r)
	out := []occJSON{}
	for _, o := range s.book.Occurrences(from.In(loc), to.In(loc), loc) {
		out = append(out, toJSON(o))
	}
	return reply(w, out)
}

// ref points at one occurrence.
type ref struct {
	Cal  string `json:"cal"`
	UID  string `json:"uid"`
	Inst *int64 `json:"inst"`
}

func (s *Server) find(k ref, loc *time.Location) (*agenda.Entry, cal.Target, error) {
	e := s.book.Get(k.Cal, k.UID)
	if e == nil {
		return nil, cal.Target{}, failure(404, "That event no longer exists")
	}
	t, err := cal.FindInstance(e.Object, k.Inst, loc)
	if err != nil {
		return nil, t, failure(404, "That event no longer exists")
	}
	return e, t, nil
}

type fieldsJSON struct {
	Title    string   `json:"title"`
	Location string   `json:"location"`
	URL      string   `json:"url"`
	Notes    string   `json:"notes"`
	Images   []string `json:"images"`
	Start    string   `json:"start"`
	End      string   `json:"end"`
	AllDay   bool     `json:"allDay"`
	// Only sent when changed, so several alarms or a detailed rule survive.
	SetAlert bool    `json:"setAlert"`
	Alert    *int    `json:"alert"`
	RRule    *string `json:"rrule"`
}

type eventJSON struct {
	ref
	fieldsJSON
	Rev       string `json:"rev"`
	Alerts    int    `json:"alerts"` // how many alarms there are
	Rule      string `json:"rule"`
	Recurring bool   `json:"recurring"`
	ReadOnly  bool   `json:"readOnly"`
	Color     string `json:"color"`
	MapURL    string `json:"mapUrl"`
}

func (s *Server) getEvent(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	k := ref{Cal: q.Get("cal"), UID: q.Get("uid")}
	if v := q.Get("inst"); v != "" {
		n, err := parseInt(v)
		if err != nil {
			return failure(400, "Invalid event")
		}
		k.Inst = &n
	}
	e, t, err := s.find(k, s.zone(r))
	if err != nil {
		return err
	}
	ev := e.Object.Events[t.Index]
	c := s.book.Calendar(e.CalID)
	if c == nil {
		return failure(404, "That event no longer exists")
	}
	notes, images := cal.SplitNotes(ev.Description)
	if images == nil {
		images = []string{}
	}
	out := eventJSON{ref: k, Rev: e.Rev, Alerts: len(ev.Alarms), Recurring: t.Recurring(), ReadOnly: c.ReadOnly, Color: agenda.Color(ev.Color, c.Color),
		fieldsJSON: fieldsJSON{Title: ev.Summary, Location: ev.Location, URL: ev.URL, Notes: notes, Images: images,
			Start: wall(t.Start, t.AllDay), End: wall(t.End, t.AllDay), AllDay: t.AllDay}}
	if m := e.Object.Master(); m != nil {
		out.Rule = m.RRule
	}
	if len(ev.Alarms) > 0 {
		out.Alert = &ev.Alarms[0]
	}
	if _, maps := ev.Links(); maps != nil {
		out.MapURL = maps.URL
	} else if ev.Location != "" {
		out.MapURL = cal.MapsSearchURL(ev.Location, ev.Geo)
	}
	return reply(w, out)
}

// span reads times from the page. old (if any) keeps values that weren't
// changed exact, including seconds and the repeated hour when clocks go back.
func span(start, end string, allDay bool, old *cal.Target, loc *time.Location) (cal.Span, error) {
	layout := wallTime
	if allDay {
		layout = wallDay
	}
	a, err1 := time.ParseInLocation(layout, start, loc)
	b, err2 := time.ParseInLocation(layout, end, loc)
	if err1 != nil || err2 != nil || a.Year() < 1900 || b.Year() > 9000 {
		return cal.Span{}, failure(400, "Couldn't read the date or time")
	}
	if old != nil && old.AllDay == allDay {
		if start == wall(old.Start, allDay) {
			a = old.Start
		}
		if end == wall(old.End, allDay) {
			b = old.End
		}
	}
	if b.Before(a) || allDay && !b.After(a) {
		return cal.Span{}, failure(400, "The event ends before it starts")
	}
	return cal.Span{Start: a, End: b, AllDay: allDay}, nil
}

func (f *fieldsJSON) fields(old *cal.Target, loc *time.Location) (*cal.Fields, error) {
	sp, err := span(f.Start, f.End, f.AllDay, old, loc)
	if err != nil {
		return nil, err
	}
	for _, u := range f.Images {
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") || strings.ContainsAny(u, " \r\n") {
			return nil, failure(400, "Invalid image link")
		}
	}
	out := &cal.Fields{Title: f.Title, Location: f.Location, URL: f.URL, Notes: f.Notes, Images: f.Images, Span: sp}
	if f.SetAlert {
		if f.Alert != nil && (*f.Alert < 0 || *f.Alert > 366*24*60) {
			return nil, failure(400, "Invalid alert")
		}
		out.Alarm = &f.Alert
	}
	if f.RRule != nil {
		if *f.RRule != "" {
			if _, err := rrule.StrToROption(*f.RRule); err != nil || strings.ContainsAny(*f.RRule, "\r\n") {
				return nil, failure(400, "Invalid repeat rule")
			}
		}
		out.RRule = f.RRule
	}
	return out, nil
}

func (s *Server) writable(id string) (*store.Calendar, error) {
	c := s.book.Calendar(id)
	if c == nil {
		return nil, failure(400, "Choose a calendar")
	}
	if c.ReadOnly {
		return nil, failure(403, "%s is read-only", c.Name)
	}
	return c, nil
}

// changed is the answer to every edit.
type changed struct {
	Cal   string `json:"cal,omitempty"`
	UID   string `json:"uid,omitempty"`
	Rev   string `json:"rev,omitempty"`
	Start string `json:"start,omitempty"`
}

// save stores edits, remembers how to undo them and starts a sync.
func (s *Server) save(label string, edits []store.Edit, expect map[int]string) error {
	step := undoStep{label: label}
	for _, e := range edits {
		before := ""
		old, err := s.st.Object(e.CalID, e.UID)
		if err != nil {
			return err
		}
		if old != nil {
			before = old.ICS
		}
		step.back = append(step.back, store.Edit{CalID: e.CalID, UID: e.UID, ICS: before})
		rev := ""
		if e.ICS != "" {
			rev = store.Rev(e.ICS)
		}
		step.after = append(step.after, rev)
	}
	if err := s.st.Apply(edits, expect); err != nil {
		if errors.Is(err, store.ErrChanged) {
			s.book.Invalidate()
			return failure(409, "This event was changed elsewhere. It has been reloaded")
		}
		return err
	}
	s.undo.push(step)
	s.after()
	return nil
}

func (s *Server) after() {
	s.book.Invalidate()
	s.hub.send("data", nil)
	s.sync.LocalChanged()
}

func (s *Server) createEvent(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Cal string `json:"cal"`
		fieldsJSON
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	c, err := s.writable(in.Cal)
	if err != nil {
		return err
	}
	loc := s.zone(r)
	f, err := in.fields(nil, loc)
	if err != nil {
		return err
	}
	return s.create(w, c, cal.NewEventFromFields(f, loc), f.Span)
}

func (s *Server) create(w http.ResponseWriter, c *store.Calendar, ev *cal.Event, sp cal.Span) error {
	ics := cal.NewObject(ev).ICS()
	if err := s.save("Added “"+agenda.Title(ev)+"”", []store.Edit{{CalID: c.ID, UID: ev.UID, ICS: ics}}, map[int]string{0: ""}); err != nil {
		return err
	}
	return reply(w, changed{c.ID, ev.UID, store.Rev(ics), wall(sp.Start, sp.AllDay)})
}

func (s *Server) changeEvent(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		ref
		fieldsJSON
		Rev  string `json:"rev"`
		All  bool   `json:"all"` // the whole series
		Kind string `json:"kind"`
		To   string `json:"to"` // move to this calendar
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	loc := s.zone(r)
	if _, err := s.writable(in.Cal); err != nil {
		return err
	}
	e, t, err := s.find(in.ref, loc)
	if err != nil {
		return err
	}
	if in.Rev != e.Rev {
		return failure(409, "This event was changed elsewhere. It has been reloaded")
	}
	title := agenda.Title(e.Object.Events[t.Index])
	var c cal.Change
	label := "Changed"
	switch in.Kind {
	case "delete":
		c.Kind, label = cal.ChangeDelete, "Deleted"
	case "times":
		c.Kind, label = cal.ChangeTimes, "Moved"
		if c.Span, err = span(in.Start, in.End, in.AllDay, &t, loc); err != nil {
			return err
		}
	case "fields":
		c.Kind = cal.ChangeFields
		if c.Fields, err = in.fields(&t, loc); err != nil {
			return err
		}
	default:
		return failure(400, "Invalid request")
	}
	label += " “" + title + "”"

	ics := ""
	if o := cal.Apply(e.Object, t, c, in.All, loc); o != nil {
		ics = o.ICS()
	}
	edits, expect := []store.Edit{{CalID: in.Cal, UID: in.UID, ICS: ics}}, map[int]string{0: e.Rev}
	if in.To != "" && in.To != in.Cal && ics != "" {
		if t.Recurring() && !in.All {
			return failure(400, "Only a whole series can move to another calendar")
		}
		to, err := s.writable(in.To)
		if err != nil {
			return err
		}
		if s.book.Get(to.ID, in.UID) != nil {
			return failure(409, "%s already has this event", to.Name)
		}
		edits[0].ICS = ""
		edits = append(edits, store.Edit{CalID: to.ID, UID: in.UID, ICS: ics})
		expect[1] = ""
		in.Cal = to.ID
	}
	if err := s.save(label, edits, expect); err != nil {
		return err
	}
	out := changed{Cal: in.Cal, UID: in.UID}
	if ics != "" {
		out.Rev = store.Rev(ics)
	}
	return reply(w, out)
}

// ---------- undo ----------

const undoDepth = 50

type undoStep struct {
	label string
	back  []store.Edit // contents before the change
	after []string     // revisions right after it
}

type undoStack struct {
	mu    sync.Mutex
	steps []undoStep
}

func (u *undoStack) push(s undoStep) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.steps) == undoDepth {
		u.steps = slices.Delete(u.steps, 0, 1)
	}
	u.steps = append(u.steps, s)
}

func (u *undoStack) pop() (undoStep, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.steps) == 0 {
		return undoStep{}, false
	}
	s := u.steps[len(u.steps)-1]
	u.steps = u.steps[:len(u.steps)-1]
	return s, true
}

func (s *Server) undoLast(w http.ResponseWriter, r *http.Request) error {
	step, ok := s.undo.pop()
	if !ok {
		return failure(400, "Nothing to undo")
	}
	// Backwards, so a move between calendars removes the copy first.
	expect, back := map[int]string{}, slices.Clone(step.back)
	slices.Reverse(back)
	for i, rev := range step.after {
		expect[len(back)-1-i] = rev
	}
	if err := s.st.Apply(back, expect); err != nil {
		if errors.Is(err, store.ErrChanged) {
			return failure(409, "Can't undo: the event was changed since")
		}
		return err
	}
	s.after()
	return reply(w, map[string]string{"label": step.label})
}

// ---------- quick add ----------

func (s *Server) quickAdd(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Text   string `json:"text"`
		Date   string `json:"date"` // the day to use when the text names none
		Create bool   `json:"create"`
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	if len(in.Text) > 2000 {
		return failure(400, "That's too long")
	}
	loc, p := s.zone(r), agenda.LoadPrefs(s.st)
	today := cal.DateOf(time.Now().In(loc))
	q := cal.ParseQuickAdd(in.Text, today, p.MonthFirst)
	if q.Date == nil && in.Date != "" {
		if d, err := cal.ParseDate(in.Date); err == nil {
			q.Date = &d
		}
	}
	c := s.book.Default(p.DefaultCalendar)
	if q.Calendar != "" {
		if h := s.book.ByHint(q.Calendar); h != nil {
			c = h
		}
	}
	if c == nil {
		return failure(400, "Connect a calendar first")
	}
	sp := q.Resolve(today, p.DefaultDuration, loc)
	alert := q.AlertMins
	if alert == nil && !sp.AllDay {
		alert = p.DefaultAlert
	}
	rule := q.RRule
	f := &cal.Fields{Title: q.Title, Location: q.Location, URL: q.URL, Span: sp, Alarm: &alert, RRule: &rule}
	ev := cal.NewEventFromFields(f, loc)
	if in.Create {
		return s.create(w, c, ev, sp)
	}
	return reply(w, map[string]any{"title": ev.Summary, "start": wall(sp.Start, sp.AllDay), "end": wall(sp.End, sp.AllDay), "allDay": sp.AllDay,
		"location": ev.DisplayLocation(), "url": ev.URL, "alert": alert, "rule": rule, "cal": c.ID, "color": agenda.Color(c.Color), "calName": c.Name})
}

// ---------- search ----------

var fold = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ä", "a", "ã", "a", "å", "a", "é", "e", "è", "e", "ê", "e", "ë", "e", "í", "i", "ì", "i",
	"î", "i", "ï", "i", "ó", "o", "ò", "o", "ô", "o", "ö", "o", "õ", "o", "ø", "o", "ú", "u", "ù", "u", "û", "u", "ü", "u", "ñ", "n", "ç", "c", "ß", "ss")

func normal(s string) string { return fold.Replace(strings.ToLower(s)) }

// score rates how well every word of a query matches text; 0 = not at all.
// With fuzzy, letters may also just appear in order ("dntst" finds "Dentist").
func score(words []string, text string, fuzzy bool) int {
	t := normal(text)
	total := 0
	for _, w := range words {
		i := strings.Index(t, w)
		switch {
		case i == 0 || i > 0 && strings.ContainsRune(" -/(.,:@", rune(t[i-1])):
			total += 100 + 10*len(w)
		case i > 0:
			total += 50 + 5*len(w)
		case fuzzy && len(w) >= 3 && inOrder(w, t):
			total += 10
		default:
			return 0
		}
	}
	return total
}

func inOrder(w, t string) bool {
	for _, c := range w {
		i := strings.IndexRune(t, c)
		if i < 0 {
			return false
		}
		t = t[i+len(string(c)):]
	}
	return true
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) error {
	type hit struct {
		occJSON
		Calendar string `json:"calendar"`
		score    int
		rank     int64
	}
	words := strings.Fields(normal(r.FormValue("q")))
	loc, now := s.zone(r), time.Now()
	hits := []hit{}
	for _, e := range s.book.Entries() {
		c, m := s.book.Calendar(e.CalID), e.Object.Master()
		if c == nil || m == nil {
			continue
		}
		sc := 0
		if len(words) > 0 {
			notes, _ := cal.SplitNotes(m.Description)
			sc = max(score(words, agenda.Title(m), true)*3, score(words, m.Location, true), score(words, notes, false)/2)
			if sc == 0 {
				// The words may be spread over title and place.
				sc = score(words, m.Summary+" "+m.Location, false)
			}
			if sc == 0 {
				continue
			}
		}
		// The next occurrence, or else the event's own date.
		o := agenda.Occ{Entry: e, Event: m, Calendar: *c}
		if next := cal.Expand(e.Object, now.Add(-time.Hour), now.AddDate(0, 0, 400), loc); len(next) > 0 {
			o.Occurrence = next[0]
			o.Event = e.Object.Events[next[0].Index]
		} else if len(words) == 0 {
			continue
		} else {
			o.Occurrence = cal.Occurrence{Start: m.Start.In(loc), End: m.End.In(loc), AllDay: m.AllDay()}
			if m.RRule != "" {
				rid := m.Start
				o.RecurrenceID = &rid
			}
		}
		dist := int64(o.Start.Sub(now) / time.Minute)
		if dist < 0 {
			dist = 1_000_000 - dist
		}
		hits = append(hits, hit{toJSON(o), c.Name, sc, dist})
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return cmp.Or(b.score-a.score, cmp.Compare(a.rank, b.rank)) })
	return reply(w, hits[:min(len(hits), 60)])
}
