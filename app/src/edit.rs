//! Applying user edits to calendar objects (incl. recurring "this / all" scope).

use calen_core::event::local_midnight;
use calen_core::{CalendarObject, Event, When};
use chrono::{DateTime, Duration, Local, NaiveDate, NaiveDateTime, TimeZone, Utc};

use crate::model::OccKey;

/// Which occurrence an edit targets.
#[derive(Debug, Clone)]
pub struct Target {
    pub key: OccKey,
    pub event_index: usize,
    pub recurrence_id: Option<When>,
    pub occ_start: DateTime<Local>,
    pub occ_end: DateTime<Local>,
}

impl Target {
    pub fn is_recurring(&self) -> bool {
        self.recurrence_id.is_some()
    }
}

#[derive(Debug, Clone, PartialEq)]
pub struct Fields {
    pub title: String,
    pub location: String,
    pub url: Option<String>,
    pub description: String,
    pub images: Vec<String>,
    pub start: When,
    pub end: When,
    /// `None` = leave the alarms unchanged (the editor only shows the first one).
    pub alarms: Option<Vec<i64>>,
    /// `None` = leave recurrence unchanged.
    pub rrule: Option<Option<String>>,
    pub color: Option<String>,
    pub geo: Option<(f64, f64)>,
}

#[derive(Debug, Clone)]
pub enum Change {
    Times { start: DateTime<Local>, end: DateTime<Local>, all_day: bool },
    Fields(Box<Fields>),
    Delete,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Scope {
    This,
    All,
}

pub enum Outcome {
    Save(CalendarObject),
    DeleteObject,
}

fn when_like(template: &When, dt: DateTime<Local>, all_day: bool) -> When {
    if all_day {
        return When::Date(dt.date_naive());
    }
    match template {
        When::At { tzid, floating, .. } => When::At { utc: dt.with_timezone(&chrono::Utc), tzid: tzid.clone(), floating: *floating },
        When::Date(_) => When::at_local(dt),
    }
}

fn apply_fields(ev: &mut Event, f: &Fields) {
    ev.summary = f.title.clone();
    ev.location = f.location.clone();
    ev.url = f.url.clone();
    ev.description = f.description.clone();
    calen_core::notes::set_images(ev, &f.images);
    if let Some(a) = &f.alarms {
        ev.alarms = a.clone();
    }
    ev.color = f.color.clone();
    ev.geo = f.geo;
    if let Some(r) = &f.rrule {
        ev.rrule = r.clone();
    }
    sync_apple_location(ev);
}

/// Keep `X-APPLE-STRUCTURED-LOCATION` in step with LOCATION/GEO so iOS/macOS show a map.
fn sync_apple_location(ev: &mut Event) {
    use calen_core::ics::Property;
    let c = &mut ev.component;
    c.remove("X-APPLE-STRUCTURED-LOCATION");
    if let (Some((lat, lng)), false) = (ev.geo, ev.location.is_empty()) {
        let title = ev.location.replace('"', "'");
        let p = Property::new("X-APPLE-STRUCTURED-LOCATION", format!("geo:{lat:.6},{lng:.6}"))
            .with_param("VALUE", "URI")
            .with_param("X-APPLE-RADIUS", "70")
            .with_param("X-TITLE", &title);
        c.props.push(p);
    }
}

/// Apply `change` to `obj` for `target` with `scope`.
pub fn apply(mut obj: CalendarObject, target: &Target, change: &Change, scope: Scope) -> Outcome {
    let idx = target.event_index.min(obj.events.len().saturating_sub(1));
    let is_override = obj.events[idx].recurrence_id.is_some();

    if !target.is_recurring() || (scope == Scope::All && !is_override && obj.events.len() == 1 && obj.events[0].rrule.is_none()) {
        // Plain single event.
        return match change {
            Change::Delete => Outcome::DeleteObject,
            Change::Times { start, end, all_day } => {
                let ev = &mut obj.events[idx];
                ev.start = when_like(&ev.start, *start, *all_day);
                ev.end = when_like(&ev.end, *end, *all_day);
                Outcome::Save(obj)
            }
            Change::Fields(f) => {
                let ev = &mut obj.events[idx];
                apply_fields(ev, f);
                ev.start = f.start.clone();
                ev.end = f.end.clone();
                Outcome::Save(obj)
            }
        };
    }

    let rid = target.recurrence_id.clone().expect("recurring");
    match scope {
        Scope::This => {
            if let Change::Delete = change {
                // Exclude the instance and drop any override for it.
                obj.events.retain(|e| e.recurrence_id.as_ref().is_none_or(|r| r.key() != rid.key()));
                if let Some(m) = obj.master_mut() {
                    m.exdates.push(rid);
                }
                return Outcome::Save(obj);
            }
            let ov_idx = if is_override {
                idx
            } else {
                let master = obj.master().expect("master").clone();
                let mut ov = master.clone();
                ov.rrule = None;
                ov.exdates.clear();
                ov.component.remove("RRULE");
                ov.component.remove("RDATE");
                ov.component.remove("EXDATE");
                ov.recurrence_id = Some(rid.clone());
                ov.start = when_like(&master.start, target.occ_start, master.all_day());
                ov.end = when_like(&master.end, target.occ_end, master.all_day());
                obj.events.push(ov);
                obj.events.len() - 1
            };
            let ev = &mut obj.events[ov_idx];
            match change {
                Change::Times { start, end, all_day } => {
                    ev.start = when_like(&ev.start, *start, *all_day);
                    ev.end = when_like(&ev.end, *end, *all_day);
                }
                Change::Fields(f) => {
                    let mut f = (**f).clone();
                    f.rrule = None; // an override never carries a rule
                    apply_fields(ev, &f);
                    ev.start = f.start.clone();
                    ev.end = f.end.clone();
                }
                Change::Delete => unreachable!(),
            }
            Outcome::Save(obj)
        }
        Scope::All => {
            if let Change::Delete = change {
                return Outcome::DeleteObject;
            }
            if obj.events.iter().all(|e| e.recurrence_id.is_some()) {
                // Only single instances of someone else's series: there is no series to move.
                return apply(obj, target, change, Scope::This);
            }
            change_series(&mut obj, target, change);
            Outcome::Save(obj)
        }
    }
}

/// Apply a change made on one instance to the whole series. Moves are carried over
/// on the wall clock of the event's own zone, so "one day later" stays the same
/// time of day across a DST change.
fn change_series(obj: &mut CalendarObject, target: &Target, change: &Change) {
    let (new_start, new_end, all_day) = match change {
        Change::Times { start, end, all_day } => (*start, *end, *all_day),
        Change::Fields(f) => (f.start.local(), f.end.local(), f.start.is_date()),
        Change::Delete => return,
    };
    let was_all_day = obj.events.get(target.event_index).is_some_and(Event::all_day);
    let Some(m) = obj.master_mut() else { return };
    let mut new_rule = false;
    if let Change::Fields(f) = change {
        apply_fields(m, f);
        new_rule = f.rrule.is_some();
    }
    if all_day == was_all_day && new_start == target.occ_start && new_end == target.occ_end {
        return;
    }

    let day_delta = new_start.date_naive() - target.occ_start.date_naive();
    let day_len = (new_end.date_naive() - new_start.date_naive()).max(Duration::days(1));
    let old_day = day_in_zone(&m.start);

    if all_day != m.all_day() {
        let day = m.start.date() + day_delta;
        let (start, end) = if all_day {
            (local_midnight(day), local_midnight(day + day_len))
        } else {
            let start = resolve(&Local, day.and_time(new_start.time()));
            (start, start + (new_end - new_start))
        };
        m.start = when_like(&m.start, start, all_day);
        m.end = when_like(&m.end, end, all_day);
        // Exceptions are anchored to times that no longer exist.
        m.exdates.clear();
        if !new_rule {
            shift_rule(m, old_day);
        }
        obj.events.retain(|e| e.recurrence_id.is_none());
        return;
    }

    let zone = m.start.to_rrule_dt().timezone();
    let wall = |t: DateTime<Utc>| t.with_timezone(&zone).naive_local();
    let delta = if all_day { day_delta } else { wall(new_start.to_utc()) - wall(target.occ_start.to_utc()) };
    let first = wall(m.start.utc());
    let days = (first + delta).date() - first.date();
    let shift = |w: &When| match w {
        When::Date(d) => When::Date(*d + days),
        When::At { utc, tzid, floating } => {
            When::At { utc: resolve(&zone, wall(*utc) + delta).to_utc(), tzid: tzid.clone(), floating: *floating }
        }
    };
    if !delta.is_zero() {
        m.start = shift(&m.start);
        for ex in &mut m.exdates {
            *ex = shift(ex);
        }
        if !new_rule {
            shift_rule(m, old_day);
        }
    }
    m.end = match &m.start {
        When::Date(d) => When::Date(*d + day_len),
        start => when_like(&m.end, start.local() + (new_end - new_start), false),
    };
    if !delta.is_zero() {
        for rid in obj.events.iter_mut().filter_map(|e| e.recurrence_id.as_mut()) {
            *rid = shift(rid);
        }
    }
}

/// The instant a clock in `zone` shows `wall`. Times skipped by a DST change move an hour on.
fn resolve<Z: TimeZone>(zone: &Z, wall: NaiveDateTime) -> DateTime<Z> {
    zone.from_local_datetime(&wall)
        .earliest()
        .or_else(|| zone.from_local_datetime(&(wall + Duration::hours(1))).earliest())
        .unwrap_or_else(|| zone.from_utc_datetime(&wall))
}

/// The calendar day of `w` in the zone its series repeats in.
fn day_in_zone(w: &When) -> NaiveDate {
    match w {
        When::Date(d) => *d,
        When::At { .. } => w.to_rrule_dt().date_naive(),
    }
}

/// Move a weekly rule's BYDAY along with a start that used to be on `old_day`.
/// Otherwise "every Tuesday" dragged to Wednesday keeps happening on Tuesdays.
fn shift_rule(ev: &mut Event, old_day: NaiveDate) {
    let days = (day_in_zone(&ev.start) - old_day).num_days();
    if let Some(rule) = &mut ev.rrule
        && let Some(shifted) = shift_weekdays(rule, days)
    {
        *rule = shifted;
    }
}

/// `rule` with its BYDAY moved by `days`, or `None` if there is nothing to move.
fn shift_weekdays(rule: &str, days: i64) -> Option<String> {
    const DAYS: [&str; 7] = ["MO", "TU", "WE", "TH", "FR", "SA", "SU"];
    let days = days.rem_euclid(7) as usize;
    let upper = rule.to_ascii_uppercase();
    if days == 0 || !upper.split(';').any(|p| p.trim() == "FREQ=WEEKLY") {
        return None;
    }
    let parts: Option<Vec<String>> = upper
        .split(';')
        .map(|p| {
            let Some(list) = p.trim().strip_prefix("BYDAY=") else { return Some(p.to_string()) };
            let moved: Option<Vec<&str>> =
                list.split(',').map(|d| DAYS.iter().position(|x| *x == d.trim()).map(|n| DAYS[(n + days) % 7])).collect();
            Some(format!("BYDAY={}", moved?.join(",")))
        })
        .collect();
    Some(parts?.join(";"))
}

#[cfg(test)]
mod tests {
    use super::*;
    use calen_core::event::parse_tz;
    use calen_core::expand;

    fn weekly() -> CalendarObject {
        CalendarObject::parse(
            "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:w\r\nSUMMARY:Gym\r\nDTSTART:20261102T110000Z\r\nDTEND:20261102T120000Z\r\nRRULE:FREQ=WEEKLY\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
        )
        .unwrap()
    }

    fn nov() -> (DateTime<Local>, DateTime<Local>) {
        (local_midnight(NaiveDate::from_ymd_opt(2026, 11, 1).unwrap()), local_midnight(NaiveDate::from_ymd_opt(2026, 12, 1).unwrap()))
    }

    fn target(obj: &CalendarObject, n: usize) -> Target {
        let (a, b) = nov();
        let o = expand(obj, a, b)[n].clone();
        Target {
            key: OccKey { cal_id: "c".into(), uid: o.uid.clone(), instance: o.recurrence_id.as_ref().map(|r| r.key()) },
            event_index: o.event_index,
            recurrence_id: o.recurrence_id,
            occ_start: o.start,
            occ_end: o.end,
        }
    }

    #[test]
    fn move_this_creates_override() {
        let obj = weekly();
        let t = target(&obj, 1);
        let change = Change::Times { start: t.occ_start + Duration::hours(2), end: t.occ_end + Duration::hours(2), all_day: false };
        let Outcome::Save(out) = apply(obj, &t, &change, Scope::This) else { panic!() };
        assert_eq!(out.events.len(), 2);
        let (a, b) = nov();
        let occ = expand(&out, a, b);
        assert_eq!(occ.len(), 5);
        assert!(occ.iter().any(|o| o.start == t.occ_start + Duration::hours(2)));
        // round trip through ICS
        let again = CalendarObject::parse(&out.to_ics()).unwrap();
        assert_eq!(expand(&again, a, b).len(), 5);
    }

    #[test]
    fn delete_this_adds_exdate() {
        let obj = weekly();
        let t = target(&obj, 2);
        let Outcome::Save(out) = apply(obj, &t, &Change::Delete, Scope::This) else { panic!() };
        let (a, b) = nov();
        assert_eq!(expand(&out, a, b).len(), 4);
    }

    #[test]
    fn move_all_shifts_series() {
        let obj = weekly();
        let t = target(&obj, 2);
        let change = Change::Times { start: t.occ_start + Duration::days(1), end: t.occ_end + Duration::days(1), all_day: false };
        let Outcome::Save(out) = apply(obj, &t, &change, Scope::All) else { panic!() };
        let (a, b) = nov();
        let occ = expand(&out, a, b);
        assert!(occ.iter().all(|o| o.start.weekday_num() == 1));
    }

    /// A weekly Tuesday 19:00 series in Berlin with Nov 10 deleted and Nov 17 renamed.
    fn tuesdays() -> CalendarObject {
        CalendarObject::parse(
            "BEGIN:VCALENDAR\r\n\
BEGIN:VEVENT\r\nUID:t\r\nSUMMARY:Choir\r\nDTSTART;TZID=Europe/Berlin:20261103T190000\r\nDTEND;TZID=Europe/Berlin:20261103T210000\r\nRRULE:FREQ=WEEKLY;BYDAY=TU\r\nEXDATE;TZID=Europe/Berlin:20261110T190000\r\nEND:VEVENT\r\n\
BEGIN:VEVENT\r\nUID:t\r\nSUMMARY:Concert\r\nRECURRENCE-ID;TZID=Europe/Berlin:20261117T190000\r\nDTSTART;TZID=Europe/Berlin:20261117T200000\r\nDTEND;TZID=Europe/Berlin:20261117T220000\r\nEND:VEVENT\r\n\
END:VCALENDAR\r\n",
        )
        .unwrap()
    }

    /// A clock time in Berlin, as the UI would pass it.
    fn berlin(m: u32, d: u32, h: u32) -> DateTime<Local> {
        let naive = NaiveDate::from_ymd_opt(2026, m, d).unwrap().and_hms_opt(h, 0, 0).unwrap();
        parse_tz("Europe/Berlin").unwrap().from_local_datetime(&naive).unwrap().with_timezone(&Local)
    }

    /// Edit the whole series through its first instance starting at `at`.
    fn move_all(obj: CalendarObject, at: DateTime<Local>, start: DateTime<Local>, end: DateTime<Local>, all_day: bool) -> CalendarObject {
        change_all(obj, at, &Change::Times { start, end, all_day })
    }

    fn change_all(obj: CalendarObject, at: DateTime<Local>, change: &Change) -> CalendarObject {
        let o = expand(&obj, at, at + Duration::hours(1)).into_iter().find(|o| o.start == at).expect("instance");
        let t = Target {
            key: OccKey { cal_id: "c".into(), uid: o.uid.clone(), instance: o.recurrence_id.as_ref().map(|r| r.key()) },
            event_index: o.event_index,
            recurrence_id: o.recurrence_id,
            occ_start: o.start,
            occ_end: o.end,
        };
        let Outcome::Save(out) = apply(obj, &t, change, Scope::All) else { panic!() };
        // What counts is what reaches the server.
        CalendarObject::parse(&out.to_ics()).unwrap()
    }

    fn fields(obj: &CalendarObject, start: When, end: When) -> Fields {
        let m = obj.master().unwrap();
        Fields {
            title: m.summary.clone(),
            location: String::new(),
            url: None,
            description: String::new(),
            images: vec![],
            start,
            end,
            alarms: None,
            rrule: None,
            color: None,
            geo: None,
        }
    }

    fn starts(obj: &CalendarObject) -> Vec<DateTime<Local>> {
        let (a, b) = nov();
        expand(obj, a, b).iter().map(|o| o.start).collect()
    }

    #[test]
    fn move_all_shifts_byday_exdates_and_overrides() {
        let out = move_all(tuesdays(), berlin(11, 24, 19), berlin(11, 25, 18), berlin(11, 25, 21), false);
        assert_eq!(out.master().unwrap().rrule.as_deref(), Some("FREQ=WEEKLY;BYDAY=WE"));
        // Nov 11 stays deleted; the changed instance still replaces the (now) Nov 18 one.
        assert_eq!(starts(&out), [berlin(11, 4, 18), berlin(11, 17, 20), berlin(11, 25, 18)]);
        let ics = out.to_ics();
        assert!(ics.contains("DTEND;TZID=Europe/Berlin:20261104T210000"), "{ics}");
        assert!(ics.contains("EXDATE;TZID=Europe/Berlin:20261111T180000"), "{ics}");
        assert!(ics.contains("RECURRENCE-ID;TZID=Europe/Berlin:20261118T180000"), "{ics}");
        assert!(ics.contains("SUMMARY:Concert"), "{ics}");
    }

    #[test]
    fn move_all_keeps_a_rule_set_in_the_same_edit() {
        let obj = tuesdays();
        let mut f = fields(&obj, When::at_local(berlin(11, 25, 19)), When::at_local(berlin(11, 25, 21)));
        f.rrule = Some(Some("FREQ=WEEKLY;BYDAY=WE,FR".into()));
        let out = change_all(obj, berlin(11, 24, 19), &Change::Fields(Box::new(f)));
        assert_eq!(out.master().unwrap().rrule.as_deref(), Some("FREQ=WEEKLY;BYDAY=WE,FR"));
    }

    #[test]
    fn date_only_exdate_follows_the_day_not_the_hours() {
        let ics = tuesdays().to_ics().replace("EXDATE;TZID=Europe/Berlin:20261110T190000", "EXDATE;VALUE=DATE:20261110");
        let obj = CalendarObject::parse(&ics).unwrap();
        let earlier = move_all(obj.clone(), berlin(11, 24, 19), berlin(11, 24, 17), berlin(11, 24, 19), false);
        assert_eq!(earlier.master().unwrap().exdates, [When::Date(NaiveDate::from_ymd_opt(2026, 11, 10).unwrap())]);
        let next_day = move_all(obj, berlin(11, 24, 19), berlin(11, 25, 17), berlin(11, 25, 19), false);
        assert_eq!(next_day.master().unwrap().exdates, [When::Date(NaiveDate::from_ymd_opt(2026, 11, 11).unwrap())]);
    }

    #[test]
    fn editing_the_title_leaves_the_schedule_alone() {
        let obj = tuesdays();
        // Through the changed instance, whose times differ from the series.
        let mut f = fields(&obj, When::at_local(berlin(11, 17, 20)), When::at_local(berlin(11, 17, 22)));
        f.title = "Rehearsal".into();
        let out = change_all(obj.clone(), berlin(11, 17, 20), &Change::Fields(Box::new(f)));
        let (was, is) = (obj.master().unwrap(), out.master().unwrap());
        assert_eq!(is.summary, "Rehearsal");
        assert_eq!((&is.start, &is.end, &is.rrule, &is.exdates), (&was.start, &was.end, &was.rrule, &was.exdates));
        assert_eq!(starts(&out), starts(&obj));
    }

    #[test]
    fn move_all_across_dst_keeps_the_time_of_day() {
        // Berlin leaves summer time on Oct 25, between the old and the new day.
        let src = tuesdays().to_ics().replace("20261103T", "20261006T").replace("20261110T", "20261013T").replace("20261117T", "20261110T");
        let obj = CalendarObject::parse(&src).unwrap();
        let out = move_all(obj, berlin(10, 20, 19), berlin(10, 28, 19), berlin(10, 28, 21), false);
        let ics = out.to_ics();
        assert!(ics.contains("DTSTART;TZID=Europe/Berlin:20261014T190000"), "{ics}");
        assert!(ics.contains("DTEND;TZID=Europe/Berlin:20261014T210000"), "{ics}");
        assert!(ics.contains("EXDATE;TZID=Europe/Berlin:20261021T190000"), "{ics}");
        assert!(ics.contains("RECURRENCE-ID;TZID=Europe/Berlin:20261118T190000"), "{ics}");
        assert_eq!(starts(&out), [berlin(11, 4, 19), berlin(11, 10, 20), berlin(11, 11, 19), berlin(11, 25, 19)]);
    }

    #[test]
    fn switching_all_day_and_back_clears_exceptions() {
        let (day, next) = (|d| NaiveDate::from_ymd_opt(2026, 11, d).unwrap(), Duration::days(1));
        let src = "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:d\r\nSUMMARY:Bins\r\nDTSTART;VALUE=DATE:20261103\r\nDTEND;VALUE=DATE:20261104\r\nRRULE:FREQ=WEEKLY;BYDAY=TU\r\nEXDATE;VALUE=DATE:20261110\r\nEND:VEVENT\r\nBEGIN:VEVENT\r\nUID:d\r\nSUMMARY:Paper\r\nRECURRENCE-ID;VALUE=DATE:20261117\r\nDTSTART;VALUE=DATE:20261117\r\nDTEND;VALUE=DATE:20261118\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n";
        let obj = CalendarObject::parse(src).unwrap();

        // Moving an all-day series by days keeps its exceptions.
        let at = local_midnight(day(24));
        let moved = move_all(obj.clone(), at, local_midnight(day(26)), local_midnight(day(27)), true);
        let m = moved.master().unwrap();
        assert_eq!((&m.start, &m.end), (&When::Date(day(5)), &When::Date(day(6))));
        assert_eq!(m.rrule.as_deref(), Some("FREQ=WEEKLY;BYDAY=TH"));
        assert_eq!(m.exdates, [When::Date(day(12))]);
        assert_eq!(moved.events[1].recurrence_id, Some(When::Date(day(19))));

        // To timed, one day later.
        let nine = resolve(&Local, day(25).and_hms_opt(9, 0, 0).unwrap());
        let timed = move_all(obj, at, nine, nine + Duration::hours(1), false);
        assert_eq!((timed.events.len(), timed.events[0].exdates.len()), (1, 0));
        assert_eq!(timed.events[0].rrule.as_deref(), Some("FREQ=WEEKLY;BYDAY=WE"));
        let expected: Vec<_> = [4, 11, 18, 25].iter().map(|d| resolve(&Local, day(*d).and_hms_opt(9, 0, 0).unwrap())).collect();
        assert_eq!(starts(&timed), expected);

        // And back to two whole days.
        let start = local_midnight(day(25));
        let back = move_all(timed, nine, start, local_midnight(day(25) + next + next), true);
        assert_eq!((&back.events[0].start, &back.events[0].end), (&When::Date(day(4)), &When::Date(day(6))));
        assert_eq!(starts(&back).len(), 4);
    }

    #[test]
    fn weekday_shift() {
        assert_eq!(shift_weekdays("FREQ=WEEKLY;INTERVAL=2;BYDAY=SA,SU", 1).as_deref(), Some("FREQ=WEEKLY;INTERVAL=2;BYDAY=SU,MO"));
        assert_eq!(shift_weekdays("FREQ=WEEKLY;BYDAY=MO", -8).as_deref(), Some("FREQ=WEEKLY;BYDAY=SU"));
        assert_eq!(shift_weekdays("FREQ=WEEKLY;BYDAY=MO", 7), None);
        assert_eq!(shift_weekdays("FREQ=MONTHLY;BYDAY=1TU", 1), None);
    }

    #[test]
    fn several_alarms_survive_an_untouched_alert() {
        use crate::views::editor::{AlertChoice, CalChoice, Editor, Msg};
        let ics = weekly().to_ics().replace(
            "END:VEVENT",
            "BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT10M\r\nEND:VALARM\r\nBEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-P1D\r\nEND:VALARM\r\nEND:VEVENT",
        );
        let obj = CalendarObject::parse(&ics).unwrap();
        let cal = CalChoice { id: "c".into(), name: "c".into(), color: iced::Color::BLACK };
        for scope in [Scope::This, Scope::All] {
            let t = target(&obj, 1);
            let mut ed = Editor::for_event(&obj.events[0], t.clone(), cal.clone(), true, Default::default());
            ed.update(&Msg::Title("Swim".into()));
            let saved = |ed: &Editor| {
                let Outcome::Save(out) = apply(obj.clone(), &t, &Change::Fields(Box::new(ed.fields().unwrap())), scope) else { panic!() };
                let ev = CalendarObject::parse(&out.to_ics()).unwrap().events.pop().unwrap();
                (ev.summary, ev.alarms)
            };
            assert_eq!(saved(&ed), ("Swim".into(), vec![10, 1440]));
            ed.update(&Msg::Alert(AlertChoice::Minutes(5)));
            assert_eq!(saved(&ed), ("Swim".into(), vec![5]));
            ed.update(&Msg::Alert(AlertChoice::None));
            assert_eq!(saved(&ed), ("Swim".into(), vec![]));
        }
        // A new event always gets the alert that is shown.
        let new = Editor::new_event("x", When::at_local(nov().0), When::at_local(nov().0), cal, Some(10), true, Default::default());
        assert_eq!(new.fields().unwrap().alarms, Some(vec![10]));
    }

    trait Wd {
        fn weekday_num(&self) -> u32;
    }
    impl Wd for DateTime<Local> {
        fn weekday_num(&self) -> u32 {
            use chrono::Datelike;
            self.with_timezone(&chrono::Utc).weekday().num_days_from_monday()
        }
    }
}
