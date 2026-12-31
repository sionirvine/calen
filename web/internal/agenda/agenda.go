// Package agenda keeps the stored calendars parsed in memory and answers "what
// happens when". Port of app/src/model.rs.
package agenda

import (
	"cmp"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sionirvine/calen/web/internal/cal"
	"github.com/sionirvine/calen/web/internal/store"
)

type key struct{ cal, uid string }

// Entry is one stored object. It is shared: clone Object before changing it.
type Entry struct {
	CalID, UID, Rev string
	Object          *cal.Object
	ics             string
}

type Book struct {
	st    *store.Store
	mu    sync.Mutex
	stale bool
	objs  map[key]*Entry
	list  []*Entry
	cals  []store.Calendar
}

func New(st *store.Store) *Book { return &Book{st: st, stale: true} }

// Invalidate makes the next read load from the store again.
func (b *Book) Invalidate() {
	b.mu.Lock()
	b.stale = true
	b.mu.Unlock()
}

// load returns a snapshot. Unchanged objects aren't parsed again.
func (b *Book) load() (map[key]*Entry, []*Entry, []store.Calendar) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.stale {
		return b.objs, b.list, b.cals
	}
	cals, err := b.st.Calendars()
	if err == nil {
		var rows []store.Object
		if rows, err = b.st.Objects(); err == nil {
			objs, list := make(map[key]*Entry, len(rows)), make([]*Entry, 0, len(rows))
			for _, r := range rows {
				k := key{r.CalID, r.UID}
				e := b.objs[k]
				if e == nil || e.ics != r.ICS {
					o, err := cal.ParseObject(r.ICS)
					if err != nil {
						slog.Warn("skipping an unreadable event", "uid", r.UID, "error", err)
						continue
					}
					e = &Entry{r.CalID, r.UID, store.Rev(r.ICS), o, r.ICS}
				}
				objs[k] = e
				list = append(list, e)
			}
			b.objs, b.list, b.cals, b.stale = objs, list, cals, false
		}
	}
	if err != nil {
		slog.Error("loading calendars", "error", err)
	}
	return b.objs, b.list, b.cals
}

func (b *Book) Get(calID, uid string) *Entry {
	objs, _, _ := b.load()
	return objs[key{calID, uid}]
}

func (b *Book) Entries() []*Entry { _, l, _ := b.load(); return l }

func (b *Book) Calendars() []store.Calendar { _, _, c := b.load(); return c }

func (b *Book) Calendar(id string) *store.Calendar {
	for _, c := range b.Calendars() {
		if c.ID == id {
			return &c
		}
	}
	return nil
}

// ByHint finds a writable calendar from what was typed after "/".
func (b *Book) ByHint(hint string) *store.Calendar {
	h := strings.ToLower(hint)
	for _, match := range []func(name string) bool{
		func(n string) bool { return n == h },
		func(n string) bool { return strings.HasPrefix(n, h) },
		func(n string) bool { return strings.Contains(n, h) },
	} {
		for _, c := range b.Calendars() {
			if !c.ReadOnly && match(strings.ToLower(c.Name)) {
				return &c
			}
		}
	}
	return nil
}

// Default is the preferred calendar for new events, or the first writable one.
func (b *Book) Default(id string) *store.Calendar {
	if c := b.Calendar(id); c != nil && !c.ReadOnly {
		return c
	}
	for _, c := range b.Calendars() {
		if !c.ReadOnly {
			return &c
		}
	}
	return nil
}

// Occ is an occurrence together with the event it comes from.
type Occ struct {
	cal.Occurrence
	*Entry
	Event    *cal.Event
	Calendar store.Calendar
}

// Occurrences lists everything overlapping [from, to) in visible calendars.
func (b *Book) Occurrences(from, to time.Time, loc *time.Location) []Occ {
	_, list, cals := b.load()
	visible := map[string]store.Calendar{}
	for _, c := range cals {
		if c.Visible {
			visible[c.ID] = c
		}
	}
	var out []Occ
	for _, e := range list {
		c, ok := visible[e.CalID]
		if !ok {
			continue
		}
		for _, x := range cal.Expand(e.Object, from, to, loc) {
			out = append(out, Occ{x, e, e.Object.Events[x.Index], c})
		}
	}
	slices.SortFunc(out, func(a, b Occ) int {
		return cmp.Or(a.Start.Compare(b.Start), b.End.Compare(a.End), strings.Compare(a.Event.Summary, b.Event.Summary), strings.Compare(a.UID, b.UID))
	})
	return out
}

var hexColor = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

var cssColors = map[string]string{
	"red": "#e5484d", "crimson": "#e5484d", "orange": "#f76b15", "darkorange": "#f76b15", "yellow": "#f5a524", "gold": "#f5a524",
	"green": "#30a46c", "forestgreen": "#30a46c", "seagreen": "#30a46c", "teal": "#12a594", "darkcyan": "#12a594",
	"blue": "#3e63dd", "royalblue": "#3e63dd", "dodgerblue": "#3e63dd", "purple": "#8e4ec6", "rebeccapurple": "#8e4ec6", "mediumpurple": "#8e4ec6",
	"pink": "#e93d82", "hotpink": "#e93d82", "deeppink": "#e93d82", "brown": "#978365", "sienna": "#978365",
	"gray": "#8b8d98", "grey": "#8b8d98", "slategray": "#8b8d98",
}

// Color is a safe #rrggbb value: the event's own color, else its calendar's.
func Color(names ...string) string {
	for _, n := range names {
		if hexColor.MatchString(n) {
			return n
		}
		if len(n) == 9 && hexColor.MatchString(n[:7]) {
			return n[:7]
		}
		if c, ok := cssColors[strings.ToLower(n)]; ok {
			return c
		}
	}
	return "#4f8cff"
}

func (o Occ) Color() string { return Color(o.Event.Color, o.Calendar.Color) }

// Title is never empty.
func Title(e *cal.Event) string {
	if e.Summary == "" {
		return "(No title)"
	}
	return e.Summary
}
