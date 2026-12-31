package agenda

import (
	"fmt"
	"slices"
	"time"

	"github.com/sionirvine/calen/web/internal/store"
)

// Prefs are the user's settings. Names follow app/src/settings.rs.
type Prefs struct {
	Theme           string `json:"theme"`     // system, dark, light
	WeekStart       int    `json:"weekStart"` // 0 = Monday … 6 = Sunday
	Time24h         bool   `json:"time24h"`
	MonthFirst      bool   `json:"monthFirst"` // typed 11/18 means November 18
	DateFormat      string `json:"dateFormat"` // day headings, e.g. "DD MMM"
	DefaultDuration int    `json:"defaultDuration"`
	DefaultAlert    *int   `json:"defaultAlert"` // minutes; null = none
	DefaultCalendar string `json:"defaultCalendar"`
	DayStartHour    int    `json:"dayStartHour"`
	Notifications   bool   `json:"notifications"`
	DNDUntil        int64  `json:"dndUntil"` // unix seconds; 0 = off, -1 = until turned off
	View            string `json:"view"`     // day, week, month
	Sidebar         bool   `json:"sidebar"`
}

const prefsKey = "settings"

func LoadPrefs(st *store.Store) Prefs {
	ten := 10
	p := Prefs{Theme: "system", Time24h: true, DateFormat: "DD MMM", DefaultDuration: 60, DefaultAlert: &ten, DayStartHour: 7, Notifications: true, View: "week", Sidebar: true}
	st.Setting(prefsKey, &p)
	return p
}

func (p *Prefs) Save(st *store.Store) error {
	if !slices.Contains([]string{"system", "dark", "light"}, p.Theme) {
		p.Theme = "system"
	}
	if !slices.Contains([]string{"day", "week", "month"}, p.View) {
		p.View = "week"
	}
	p.WeekStart = min(max(p.WeekStart, 0), 6)
	p.DayStartHour = min(max(p.DayStartHour, 0), 23)
	p.DefaultDuration = min(max(p.DefaultDuration, 5), 24*60)
	if p.DefaultAlert != nil {
		a := min(max(*p.DefaultAlert, 0), 28*24*60)
		p.DefaultAlert = &a
	}
	if len(p.DateFormat) > 20 || len(p.DefaultCalendar) > 1000 {
		return fmt.Errorf("invalid setting")
	}
	return st.SetSetting(prefsKey, p)
}

// Quiet reports whether Do Not Disturb is on.
func (p Prefs) Quiet(now time.Time) bool { return p.DNDUntil < 0 || now.Unix() < p.DNDUntil }

// Clock formats a time of day the way the user likes it.
func (p Prefs) Clock(t time.Time) string {
	if p.Time24h {
		return t.Format("15:04")
	}
	return t.Format("3:04 PM")
}

const zoneKey = "zone"

// SetZone remembers the viewer's time zone for reminders and all-day events.
func SetZone(st *store.Store, name string) error { return st.SetSetting(zoneKey, name) }

// Zone is the last zone the viewer used.
func Zone(st *store.Store) *time.Location {
	name := ""
	st.Setting(zoneKey, &name)
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.UTC
}
