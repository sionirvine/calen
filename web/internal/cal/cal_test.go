package cal

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// The first tests are the Rust crate's own cases (crates/calen-core, app/src/edit.rs).

func crlf(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "\n", "\r\n") + "\r\n" }

func mustParse(t *testing.T, ics string) *Object {
	t.Helper()
	o, err := ParseObject(crlf(ics))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

const sample = `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//test//EN
BEGIN:VEVENT
UID:abc
SUMMARY:Lunch\, with Sue
DESCRIPTION:line one\nline two that is long enough to need folding when we wri
 te it out again
X-UNKNOWN;X-PARAM="a:b":keep me
DTSTART;TZID=Europe/Berlin:20241015T120000
BEGIN:VALARM
TRIGGER:-PT15M
ACTION:DISPLAY
END:VALARM
END:VEVENT
END:VCALENDAR`

func TestICSParseAndRoundTrip(t *testing.T) {
	c, err := Parse(crlf(sample))
	if err != nil {
		t.Fatal(err)
	}
	ev := c.ChildrenNamed("VEVENT")[0]
	if got := ev.Text("SUMMARY"); got != "Lunch, with Sue" {
		t.Errorf("summary %q", got)
	}
	if !strings.HasSuffix(ev.Text("DESCRIPTION"), "when we write it out again") {
		t.Errorf("description %q", ev.Text("DESCRIPTION"))
	}
	if ev.Prop("X-UNKNOWN").Param("X-PARAM") != "a:b" || ev.Prop("DTSTART").Param("TZID") != "Europe/Berlin" || len(ev.Children) != 1 {
		t.Error("params or children lost")
	}
	again, err := Parse(c.ICS())
	if err != nil || !reflect.DeepEqual(c, again) {
		t.Errorf("round trip differs: %v", err)
	}
	for _, l := range strings.Split(c.ICS(), "\r\n") {
		if len(l) > 75 {
			t.Errorf("line not folded: %q", l)
		}
	}
	if _, err := Parse("nonsense"); err == nil {
		t.Error("expected an error")
	}
	if _, err := Parse("BEGIN:VCALENDAR\nEND:VEVENT\n"); err == nil {
		t.Error("expected unbalanced error")
	}
}

func TestDurations(t *testing.T) {
	for s, want := range map[string]time.Duration{"-PT15M": -15 * time.Minute, "P1DT2H": 26 * time.Hour, "P1W": 168 * time.Hour} {
		if d, ok := ParseDuration(s); !ok || d != want {
			t.Errorf("%s = %v", s, d)
		}
	}
	for m, want := range map[int]string{-15: "-PT15M", -60: "-PT1H", -1440: "-P1D", 0: "PT0S"} {
		if got := FormatDuration(m); got != want {
			t.Errorf("%d = %s", m, got)
		}
	}
}

func TestEventRoundTripKeepsUnknowns(t *testing.T) {
	o := mustParse(t, `BEGIN:VCALENDAR
VERSION:2.0
BEGIN:VTIMEZONE
TZID:Europe/Berlin
END:VTIMEZONE
BEGIN:VEVENT
UID:x1
SUMMARY:Standup
X-NEXTCLOUD-THING:1
DTSTART;TZID=Europe/Berlin:20241015T090000
DURATION:PT30M
ATTACH;FMTTYPE=application/pdf;X-SIZE=5:https://x/a.pdf
BEGIN:VALARM
TRIGGER:-PT10M
ACTION:DISPLAY
END:VALARM
END:VEVENT
END:VCALENDAR`)
	e := o.Master()
	if e.Duration(time.UTC) != 30*time.Minute || !reflect.DeepEqual(e.Alarms, []int{10}) {
		t.Fatalf("%v %v", e.Duration(time.UTC), e.Alarms)
	}
	e.Summary = "Daily standup"
	out := o.ICS()
	for _, want := range []string{"X-NEXTCLOUD-THING:1", "BEGIN:VTIMEZONE", "SUMMARY:Daily standup", "X-SIZE=5",
		"DTSTART;TZID=Europe/Berlin:20241015T090000", "DTEND;TZID=Europe/Berlin:20241015T093000", "TRIGGER:-PT10M"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
}

func TestAllDayDefaults(t *testing.T) {
	e := mustParse(t, "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:a\nDTSTART;VALUE=DATE:20241024\nEND:VEVENT\nEND:VCALENDAR").Master()
	if !e.AllDay() || e.End.Day != (Date{2024, 10, 25}) {
		t.Errorf("%+v", e.End)
	}
}

const weeklyExceptions = `BEGIN:VCALENDAR
BEGIN:VEVENT
UID:w
SUMMARY:Connect Group
DTSTART;TZID=Asia/Jakarta:20261103T190000
DTEND;TZID=Asia/Jakarta:20261103T210000
RRULE:FREQ=WEEKLY;BYDAY=TU
EXDATE;TZID=Asia/Jakarta:20261110T190000
END:VEVENT
BEGIN:VEVENT
UID:w
SUMMARY:Connect Group (moved)
RECURRENCE-ID;TZID=Asia/Jakarta:20261117T190000
DTSTART;TZID=Asia/Jakarta:20261118T190000
DTEND;TZID=Asia/Jakarta:20261118T210000
END:VEVENT
END:VCALENDAR`

func month(y int, m time.Month, loc *time.Location) (time.Time, time.Time) {
	return time.Date(y, m, 1, 0, 0, 0, 0, loc), time.Date(y, m+1, 1, 0, 0, 0, 0, loc)
}

func TestExpandExceptions(t *testing.T) {
	for _, name := range []string{"UTC", "Asia/Jakarta", "America/New_York"} {
		loc := zone(t, name)
		a, b := month(2026, 11, loc)
		occ := Expand(mustParse(t, weeklyExceptions), a, b, loc)
		// Nov 3, (10 excluded), 17 overridden -> 18, 24
		if len(occ) != 3 || occ[1].Index != 1 {
			t.Errorf("%s: %+v", name, occ)
		}
	}
}

func TestAllDayYearly(t *testing.T) {
	o := mustParse(t, "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:b\nDTSTART;VALUE=DATE:20000305\nDTEND;VALUE=DATE:20000306\nRRULE:FREQ=YEARLY\nEND:VEVENT\nEND:VCALENDAR")
	for _, name := range []string{"UTC", "Asia/Jakarta", "America/Los_Angeles"} {
		loc := zone(t, name)
		occ := Expand(o, Date{2026, 1, 1}.In(loc), Date{2027, 1, 1}.In(loc), loc)
		if len(occ) != 1 || DateOf(occ[0].Start) != (Date{2026, 3, 5}) || occ[0].LastDay() != (Date{2026, 3, 5}) || !occ[0].AllDay {
			t.Errorf("%s: %+v", name, occ)
		}
	}
}

func rule(start, r string) string {
	return "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:r\nSUMMARY:R\n" + start + "\nDURATION:PT1H\nRRULE:" + r + "\nEND:VEVENT\nEND:VCALENDAR"
}

func TestDSTKeepsWallClock(t *testing.T) {
	ny := zone(t, "America/New_York")
	o := mustParse(t, rule("DTSTART;TZID=America/New_York:20260225T090000", "FREQ=WEEKLY"))
	a, b := month(2026, 3, ny)
	occ := Expand(o, a, b, ny) // DST starts 8 March 2026
	if len(occ) != 4 {
		t.Fatalf("%d", len(occ))
	}
	for _, x := range occ {
		if x.Start.Hour() != 9 || x.End.Hour() != 10 {
			t.Errorf("%v", x.Start)
		}
	}
	// Move the whole series one day later from an instance after the change.
	last := occ[3]
	tg, err := FindInstance(o, ptr(last.RecurrenceID.Key()), ny)
	if err != nil {
		t.Fatal(err)
	}
	out := Apply(o, tg, Change{Kind: ChangeTimes, Span: Span{Start: last.Start.AddDate(0, 0, 1), End: last.End.AddDate(0, 0, 1)}}, true, ny)
	for _, x := range Expand(out, a, b, ny) {
		if x.Start.Hour() != 9 || x.Start.Weekday() != time.Thursday {
			t.Errorf("after move: %v", x.Start)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestUntilForms(t *testing.T) {
	jkt := zone(t, "Asia/Jakarta")
	a, b := month(2026, 11, jkt)
	for _, c := range []struct {
		start, until string
		want         int
	}{
		{"DTSTART;TZID=Asia/Jakarta:20261102T060000", "20261104T235959Z", 4}, // 5 Nov 06:00 Jakarta = 4 Nov 23:00Z
		{"DTSTART;TZID=Asia/Jakarta:20261102T060000", "20261104", 3},
		{"DTSTART;TZID=Asia/Jakarta:20261102T060000", "20261104T060000", 3},
		{"DTSTART:20261102T060000", "20261104T060000", 3},
		{"DTSTART;VALUE=DATE:20261102", "20261104", 3},
		{"DTSTART;VALUE=DATE:20261102", "20261103T170000Z", 3}, // Jakarta midnight on the 4th
	} {
		o := mustParse(t, rule(c.start, "FREQ=DAILY;UNTIL="+c.until))
		if n := len(Expand(o, a, b, jkt)); n != c.want {
			t.Errorf("%s until %s: %d, want %d", c.start, c.until, n, c.want)
		}
	}
	// Absurd rules must not hang.
	for _, r := range []string{"FREQ=SECONDLY", "FREQ=YEARLY;BYMONTH=2;BYMONTHDAY=30", "garbage"} {
		Expand(mustParse(t, rule("DTSTART:20200101T000000Z", r)), a, b, jkt)
	}
}

func TestUnknownZoneIsKeptUntilEdited(t *testing.T) {
	jkt := zone(t, "Asia/Jakarta")
	o := mustParse(t, "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:o\nDTSTART;TZID=SE Asia Standard Time:20261102T090000\nDTEND;TZID=SE Asia Standard Time:20261102T100000\nEND:VEVENT\nEND:VCALENDAR")
	if out := o.ICS(); !strings.Contains(out, "DTSTART;TZID=SE Asia Standard Time:20261102T090000") {
		t.Error(out)
	}
	tg, _ := FindInstance(o, nil, jkt)
	out := Apply(o, tg, Change{Kind: ChangeTimes, Span: Span{Start: tg.Start.Add(time.Hour), End: tg.End.Add(time.Hour)}}, false, jkt).ICS()
	if !strings.Contains(out, "DTSTART;TZID=Asia/Jakarta:20261102T100000") {
		t.Error(out)
	}
}

const gym = `BEGIN:VCALENDAR
BEGIN:VEVENT
UID:w
SUMMARY:Gym
DTSTART:20261102T110000Z
DTEND:20261102T120000Z
RRULE:FREQ=WEEKLY
END:VEVENT
END:VCALENDAR`

func nth(t *testing.T, o *Object, n int, loc *time.Location) Target {
	t.Helper()
	a, b := month(2026, 11, loc)
	x := Expand(o, a, b, loc)[n]
	tg, err := FindInstance(o, ptr(x.RecurrenceID.Key()), loc)
	if err != nil {
		t.Fatal(err)
	}
	return tg
}

func TestEditThisAndAll(t *testing.T) {
	loc := zone(t, "Asia/Jakarta")
	a, b := month(2026, 11, loc)
	o := mustParse(t, gym)

	tg := nth(t, o, 1, loc)
	later := func(d time.Duration) Change {
		return Change{Kind: ChangeTimes, Span: Span{Start: tg.Start.Add(d), End: tg.End.Add(d)}}
	}
	out := Apply(o, tg, later(2*time.Hour), false, loc)
	again, _ := ParseObject(out.ICS())
	occ := Expand(again, a, b, loc)
	if len(out.Events) != 2 || len(occ) != 5 || !occ[1].Start.Equal(tg.Start.Add(2*time.Hour)) {
		t.Errorf("move this: %+v", occ)
	}
	if len(o.Events) != 1 {
		t.Error("the original was changed")
	}

	if out := Apply(o, tg, Change{Kind: ChangeDelete}, false, loc); len(Expand(out, a, b, loc)) != 4 {
		t.Error("delete this")
	}
	if Apply(o, tg, Change{Kind: ChangeDelete}, true, loc) != nil {
		t.Error("delete all")
	}
	for _, x := range Expand(Apply(o, tg, later(24*time.Hour), true, loc), a, b, loc) {
		if x.Start.Weekday() != time.Tuesday {
			t.Errorf("move all: %v", x.Start)
		}
	}
}

func TestMoveAllShiftsWeekdayAndExceptions(t *testing.T) {
	loc := zone(t, "Asia/Jakarta")
	a, b := month(2026, 11, loc)
	o := mustParse(t, weeklyExceptions)
	tg := nth(t, o, 0, loc) // 3 Nov
	out := Apply(o, tg, Change{Kind: ChangeTimes, Span: Span{Start: tg.Start.AddDate(0, 0, 2), End: tg.End.AddDate(0, 0, 2)}}, true, loc)
	var days []int
	for _, x := range Expand(out, a, b, loc) {
		days = append(days, x.Start.Day())
	}
	// Thursdays: 5, (12 still deleted), 19 still moved to the 18th, 26
	if !reflect.DeepEqual(days, []int{5, 18, 26}) {
		t.Errorf("%v\n%s", days, out.ICS())
	}
}

func series(lines string) string {
	return "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:s\nSUMMARY:S\n" + lines + "\nEND:VEVENT\nEND:VCALENDAR"
}

func TestMoveAllToAllDayShiftsWeekday(t *testing.T) {
	loc := zone(t, "Asia/Jakarta")
	a, b := month(2026, 11, loc)
	o := mustParse(t, series("DTSTART;TZID=Asia/Jakarta:20261103T100000\nDTEND;TZID=Asia/Jakarta:20261103T110000\nRRULE:FREQ=WEEKLY;BYDAY=TU"))
	tg := nth(t, o, 0, loc)
	wed := time.Date(2026, 11, 4, 0, 0, 0, 0, loc)
	allDay := Apply(o, tg, Change{Kind: ChangeTimes, Span: Span{Start: wed, End: wed.AddDate(0, 0, 1), AllDay: true}}, true, loc)
	occ := Expand(allDay, a, b, loc)
	if len(occ) != 4 || occ[0].Start.Day() != 4 || occ[1].Start.Day() != 11 {
		t.Errorf("to all-day: %+v\n%s", occ, allDay.ICS())
	}
	tg = nth(t, allDay, 0, loc)
	thu := time.Date(2026, 11, 5, 9, 0, 0, 0, loc)
	timed := Apply(allDay, tg, Change{Kind: ChangeTimes, Span: Span{Start: thu, End: thu.Add(time.Hour)}}, true, loc)
	occ = Expand(timed, a, b, loc)
	if len(occ) != 4 || !occ[0].Start.Equal(thu) || occ[1].Start.Day() != 12 {
		t.Errorf("back to timed: %+v\n%s", occ, timed.ICS())
	}
}

func TestMoveAllKeepsDateOnlyExceptions(t *testing.T) {
	loc := zone(t, "Asia/Jakarta")
	a, b := month(2026, 11, loc)
	o := mustParse(t, series("DTSTART;TZID=Asia/Jakarta:20261103T100000\nDTEND;TZID=Asia/Jakarta:20261103T110000\nRRULE:FREQ=WEEKLY\nEXDATE;VALUE=DATE:20261110"))
	tg := nth(t, o, 0, loc)
	for _, x := range []struct {
		by   time.Duration
		days []int
	}{{-3 * time.Hour, []int{3, 17, 24}}, {3 * time.Hour, []int{3, 17, 24}}, {-24 * time.Hour, []int{2, 16, 23, 30}}, {20 * time.Hour, []int{4, 18, 25}}} {
		out := Apply(o, tg, Change{Kind: ChangeTimes, Span: Span{Start: tg.Start.Add(x.by), End: tg.End.Add(x.by)}}, true, loc)
		var days []int
		for _, y := range Expand(out, a, b, loc) {
			days = append(days, y.Start.Day())
		}
		if !reflect.DeepEqual(days, x.days) {
			t.Errorf("%v: %v, want %v", x.by, days, x.days)
		}
	}
}

// An invitation to a few dates of someone else's series has no main event.
func TestAllWithoutMainEventChangesOne(t *testing.T) {
	loc := zone(t, "Asia/Jakarta")
	one := func(day string) string {
		return "BEGIN:VEVENT\nUID:s\nSUMMARY:S\nRECURRENCE-ID:202611" + day + "T030000Z\nDTSTART:202611" + day + "T030000Z\nDTEND:202611" + day + "T040000Z\nEND:VEVENT\n"
	}
	o := mustParse(t, "BEGIN:VCALENDAR\n"+one("03")+one("10")+"END:VCALENDAR")
	tg := nth(t, o, 1, loc)
	title := "Changed"
	for _, c := range []Change{
		{Kind: ChangeTimes, Span: Span{Start: tg.Start.Add(time.Hour), End: tg.End.Add(time.Hour)}},
		{Kind: ChangeFields, Fields: &Fields{Title: title, Span: Span{Start: tg.Start.Add(time.Hour), End: tg.End.Add(time.Hour)}}},
	} {
		out := Apply(o, tg, c, true, loc)
		x, y := out.Events[0], out.Events[1]
		if x.Summary != "S" || !x.Start.T.Equal(o.Events[0].Start.T) || x.RecurrenceID.Key() != o.Events[0].RecurrenceID.Key() || y.RecurrenceID.Key() != o.Events[1].RecurrenceID.Key() {
			t.Errorf("kind %v changed the wrong parts\n%s", c.Kind, out.ICS())
		}
		if !y.Start.T.Equal(tg.Start.Add(time.Hour)) || c.Kind == ChangeFields && y.Summary != title {
			t.Errorf("kind %v: the chosen one didn't change\n%s", c.Kind, out.ICS())
		}
	}
}

func TestEditFields(t *testing.T) {
	loc := zone(t, "Asia/Jakarta")
	o := mustParse(t, `BEGIN:VCALENDAR
BEGIN:VEVENT
UID:f
SUMMARY:Call
DESCRIPTION:Hi
DTSTART;TZID=Europe/Berlin:20261102T090000
DTEND;TZID=Europe/Berlin:20261102T100000
BEGIN:VALARM
TRIGGER:-PT10M
ACTION:AUDIO
END:VALARM
BEGIN:VALARM
TRIGGER:-P1D
ACTION:DISPLAY
END:VALARM
END:VEVENT
END:VCALENDAR`)
	tg, err := FindInstance(o, nil, loc)
	if err != nil {
		t.Fatal(err)
	}
	f := &Fields{Title: "Call Bob", Notes: "Hi", Span: Span{Start: tg.Start, End: tg.End}, Images: []string{"https://x/1.jpg"},
		Location: "https://www.google.com/maps/place/Gedung+Sate/@-6.9025,107.6188,17z"}
	out := Apply(o, tg, Change{Kind: ChangeFields, Fields: f}, false, loc).ICS()
	for _, want := range []string{"SUMMARY:Call Bob", "DTSTART;TZID=Europe/Berlin:20261102T090000", "ACTION:AUDIO", "TRIGGER:-P1D",
		"LOCATION:Gedung Sate", "GEO:-6.902500;107.618800", "X-TITLE=Gedung Sate", "ATTACH;FMTTYPE=image/jpeg:https://x/1.jpg", `Images (calen)\nhttps://x/1.jpg`} {
		if !strings.Contains(strings.ReplaceAll(out, "\r\n ", ""), want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	// Removing the image removes the block and the attachment; one alarm replaces both.
	o2, _ := ParseObject(out)
	f.Images, f.Alarm = nil, ptr(ptr(5))
	out = Apply(o2, tg, Change{Kind: ChangeFields, Fields: f}, false, loc).ICS()
	if strings.Contains(out, "x/1.jpg") || strings.Contains(out, "AUDIO") || !strings.Contains(out, "TRIGGER:-PT5M") {
		t.Error(out)
	}
}

func TestNotes(t *testing.T) {
	imgs := []string{"https://img.felixadr.com/a.jpg", "https://img.felixadr.com/b.png"}
	n, i := SplitNotes(JoinNotes("Bring invoice.\nAnd pen.", imgs))
	if n != "Bring invoice.\nAnd pen." || !reflect.DeepEqual(i, imgs) {
		t.Errorf("%q %v", n, i)
	}
	if JoinNotes("", imgs) != Marker+"\n"+imgs[0]+"\n"+imgs[1] {
		t.Error("join")
	}
	n, i = SplitNotes("a\n\n" + Marker + "\nhttps://x/1.jpg\n\nadded by phone")
	if n != "a\n\nadded by phone" || len(i) != 1 {
		t.Errorf("%q %v", n, i)
	}
}

func TestLinks(t *testing.T) {
	m := FindMeeting("Join: https://us02web.zoom.us/j/8812345678?pwd=abc123. See you")
	if m == nil || m.Kind != "Zoom" || m.URL != "https://us02web.zoom.us/j/8812345678?pwd=abc123" {
		t.Errorf("%+v", m)
	}
	if FindMeeting("https://meet.google.com/landing") != nil {
		t.Error("landing page is not a meeting")
	}
	if m := FindMeeting("https://meet.google.com/abc-defg-hij or https://zoom.us/j/1"); m.Kind != "Google Meet" {
		t.Error("earliest wins")
	}
	if m := FindMeeting("https://teams.microsoft.com/l/meetup-join/19%3ameeting_x%40thread.v2/0?context=y"); m.Kind != "Microsoft Teams" {
		t.Error("teams")
	}
	l := FindMaps("at https://www.google.com/maps/place/DiBella's+Old+Fashioned+Subs/@43.0841,-77.6767,17z/data=!3m1!4b1!4m6!3m5!1s0x0:0x0!8m2!3d43.0841!4d-77.6741")
	if l.Place != "DiBella's Old Fashioned Subs" || *l.Geo != (Geo{43.0841, -77.6741}) {
		t.Errorf("%+v", l)
	}
	if l := FindMaps("https://maps.app.goo.gl/AbC123xyz"); l == nil || l.Place != "" {
		t.Errorf("%+v", l)
	}
	if l := parseMapsURL("https://www.google.com/maps/search/?api=1&query=Gedung%20Sate%20Bandung"); l.Place != "Gedung Sate Bandung" {
		t.Errorf("%+v", l)
	}
	if l := parseMapsURL("https://maps.google.com/?q=-6.9025,107.6188"); l.Place != "" || *l.Geo != (Geo{-6.9025, 107.6188}) {
		t.Errorf("%+v", l)
	}
}

var wed = Date{2026, 11, 18} // a Wednesday

func TestQuickAddTable(t *testing.T) {
	for _, c := range []struct{ in, title, date, start, end string }{
		{"Dentist tomorrow 3pm", "Dentist", "2026-11-19", "15:00", ""},
		{"Standup 9:15", "Standup", "", "09:15", ""},
		{"Gym at 7", "Gym", "", "19:00", ""},
		{"Gym at 7am", "Gym", "", "07:00", ""},
		{"Review 15:00-16:30 friday", "Review", "2026-11-20", "15:00", "16:30"},
		{"Call mom on sunday at noon", "Call mom", "2026-11-22", "12:00", ""},
		{"Bayar Pegawai 21/11 14:30", "Bayar Pegawai", "2026-11-21", "14:30", ""},
		{"Service AC dec 1 8am", "Service AC", "2026-12-01", "08:00", ""},
		{"Lapor PLN 24 nov", "Lapor PLN", "2026-11-24", "", ""},
		{"Party next friday 8pm", "Party", "2026-11-27", "20:00", ""},
		{"Sync 10-11", "Sync", "", "10:00", "11:00"},
		{"Movie 11pm-1am", "Movie", "", "23:00", "01:00"},
		{"Trip 2027-01-05", "Trip", "2027-01-05", "", ""},
		{"Old 1 jan", "Old", "2027-01-01", "", ""},
		{"Meet mayor today", "Meet mayor", "2026-11-18", "", ""},
		{"Catch up over lunch with Susan at 12 - 1:30 pm at DiBella's Old Fashioned Subs", "Catch up over lunch with Susan", "", "12:00", "13:30"},
		// Beyond the Rust table
		{"Ibadah 09:00-11:00 sunday", "Ibadah", "2026-11-22", "09:00", "11:00"},
		{"Buy 3 apples", "Buy 3 apples", "", "", ""},
		{"Dinner 7:30 pm", "Dinner", "", "19:30", ""},
		{"Drinks tonight", "Drinks", "2026-11-18", "19:00", ""},
		{"Drinks tonight 9pm", "Drinks", "2026-11-18", "21:00", ""},
		{"Impossible 31 apr", "Impossible 31 apr", "", "", ""},
	} {
		q := ParseQuickAdd(c.in, wed, false)
		date, start, end := "", "", ""
		if q.Date != nil {
			date = q.Date.String()
		}
		if q.Start != nil {
			start = q.Start.String()
		}
		if q.End != nil {
			end = q.End.String()
		}
		if q.Title != c.title || date != c.date || start != c.start || end != c.end {
			t.Errorf("%q → %q %s %s %s", c.in, q.Title, date, start, end)
		}
	}
	if q := ParseQuickAdd("Catch up at 12 - 1:30 pm at DiBella's Old Fashioned Subs", wed, false); q.Location != "DiBella's Old Fashioned Subs" {
		t.Errorf("%q", q.Location)
	}
}

func TestQuickAddExtras(t *testing.T) {
	q := ParseQuickAdd("Budget meeting tomorrow 10am for 90m /work !15m https://meet.google.com/abc-defg-hij", wed, false)
	if q.Title != "Budget meeting" || q.Duration != 90*time.Minute || q.Calendar != "work" || *q.AlertMins != 15 || q.URL != "https://meet.google.com/abc-defg-hij" {
		t.Errorf("%+v", q)
	}
	q = ParseQuickAdd("Connect Group every tuesday 7pm", wed, false)
	if q.Title != "Connect Group" || q.RRule != "FREQ=WEEKLY;BYDAY=TU" || q.Date.String() != "2026-11-24" {
		t.Errorf("%+v", q)
	}
	q = ParseQuickAdd("Holiday dec 24 - dec 26 all day", wed, false)
	s := q.Resolve(wed, 60, time.UTC)
	if q.Title != "Holiday" || !s.AllDay || DateOf(s.Start).String() != "2026-12-24" || DateOf(s.End).String() != "2026-12-27" {
		t.Errorf("%+v %+v", q, s)
	}
	q = ParseQuickAdd("Lunch https://www.google.com/maps/place/Gedung+Sate/@-6.9025,107.6188,17z", wed, false)
	if q.Title != "Lunch" || q.Location != "Gedung Sate" {
		t.Errorf("%+v", q)
	}
	if q = ParseQuickAdd("Bill 11/21", wed, true); q.Date.String() != "2026-11-21" {
		t.Errorf("%+v", q)
	}
	if s := ParseQuickAdd("Focus 9am", wed, false).Resolve(wed, 60, time.UTC); s.End.Sub(s.Start) != time.Hour {
		t.Errorf("%+v", s)
	}
	if s := ParseQuickAdd("Laundry", wed, false).Resolve(wed, 60, time.UTC); !s.AllDay {
		t.Errorf("%+v", s)
	}
}
