package dav

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/sionirvine/calen/web/internal/cal"
	"github.com/sionirvine/calen/web/internal/store"
)

// Report counts what one sync did.
type Report struct {
	Pushed, Pulled, Deleted, Conflicts int
	// Refused holds changes the server didn't accept. They stay queued.
	Refused []string
}

func (r *Report) add(o Report) {
	r.Pushed += o.Pushed
	r.Pulled += o.Pulled
	r.Deleted += o.Deleted
	r.Conflicts += o.Conflicts
	r.Refused = append(r.Refused, o.Refused...)
}

type engine struct {
	st  *store.Store
	c   *Client
	rep Report
}

func calendarID(account int64, href string) string { return fmt.Sprintf("a%d:%s", account, href) }

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// objectHref is a safe file name for a new object.
func objectHref(calHref, uid string) string {
	return strings.TrimSuffix(calHref, "/") + "/" + unsafeName.ReplaceAllString(uid, "-") + ".ics"
}

// SyncAccount pushes queued local changes, then pulls remote ones.
func SyncAccount(ctx context.Context, st *store.Store, acc store.Account, password string) (Report, error) {
	c, err := NewClient(acc.URL, acc.Username, password)
	if err != nil {
		return Report{}, err
	}
	e := &engine{st: st, c: c}
	err = e.run(ctx, acc.ID)
	return e.rep, err
}

func (e *engine) run(ctx context.Context, account int64) error {
	remote, err := e.c.Discover(ctx)
	if err != nil {
		return err
	}
	cals, err := e.reconcile(account, remote)
	if err != nil {
		return err
	}
	ops, err := e.st.PendingOps()
	if err != nil {
		return err
	}
	for _, op := range ops {
		i := slices.IndexFunc(cals, func(c store.Calendar) bool { return c.ID == op.CalID })
		if i < 0 {
			continue
		}
		err := e.push(ctx, cals[i], op)
		var bad *HTTPError
		if errors.As(err, &bad) && !isOffline(err) {
			// One bad event must not stop everything else from syncing.
			slog.Warn("server refused a change", "calendar", cals[i].Name, "error", err)
			e.rep.Refused = append(e.rep.Refused, fmt.Sprintf("%s (%s)", e.title(op), refusal(bad.Code)))
		} else if err != nil {
			return err
		}
	}
	for _, c := range cals {
		if err := e.pull(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

func refusal(code int) string {
	if code == 403 || code == 405 {
		return "not allowed"
	}
	return fmt.Sprintf("error %d", code)
}

func isOffline(err error) bool {
	var off *OfflineError
	return errors.As(err, &off)
}

func (e *engine) title(op store.Op) string {
	if row, _ := e.st.Object(op.CalID, op.UID); row != nil {
		if o, err := cal.ParseObject(row.ICS); err == nil && o.Master() != nil {
			return "“" + o.Master().Summary + "”"
		}
	}
	return "a deleted event"
}

var hexColor = regexp.MustCompile(`^#[0-9A-Fa-f]{6}`)

func (e *engine) reconcile(account int64, remote []RemoteCalendar) ([]store.Calendar, error) {
	all, err := e.st.Calendars()
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	for i, rc := range remote {
		c := store.Calendar{ID: calendarID(account, rc.Href), AccountID: account, Href: rc.Href, Name: rc.Name, ReadOnly: rc.ReadOnly, Sort: i}
		if c.Color = hexColor.FindString(rc.Color); c.Color == "" {
			c.Color = "#4f8cff"
		}
		keep[c.ID] = true
		if err := e.st.SaveCalendar(c); err != nil {
			return nil, err
		}
	}
	for _, c := range all {
		if c.AccountID == account && !keep[c.ID] {
			if err := e.st.DeleteCalendar(c.ID); err != nil {
				return nil, err
			}
		}
	}
	all, err = e.st.Calendars()
	return slices.DeleteFunc(all, func(c store.Calendar) bool { return c.AccountID != account }), err
}

func (e *engine) push(ctx context.Context, c store.Calendar, op store.Op) error {
	if op.Delete {
		err := e.c.delete(ctx, op.Href, op.ETag)
		if errors.Is(err, ErrConflict) {
			// Changed elsewhere since: the newer version wins and comes back.
			if err := e.st.ClearOp(op.ID); err != nil {
				return err
			}
			return e.refetch(ctx, c, op.Href)
		}
		if err != nil {
			return err
		}
		e.rep.Pushed++
		return e.st.ClearOp(op.ID)
	}

	row, err := e.st.Object(op.CalID, op.UID)
	if err != nil {
		return err
	}
	if row == nil {
		return e.st.ClearOp(op.ID)
	}
	href := row.Href
	if href == "" {
		href = objectHref(c.Href, op.UID)
	}
	done := func(etag string) error {
		if err := e.st.MarkUploaded(op, href, etag); err != nil {
			return err
		}
		e.rep.Pushed++
		if etag == "" {
			// No ETag: the next edit couldn't be matched to this version, so read it back.
			return e.refetch(ctx, c, href)
		}
		return nil
	}
	etag, err := e.c.put(ctx, href, row.ICS, row.ETag)
	if err == nil {
		return done(etag)
	}
	if !errors.Is(err, ErrConflict) && !errors.Is(err, ErrNotFound) {
		return err
	}

	// The server's copy isn't the one we edited.
	got, err := e.c.multiget(ctx, c.Href, []string{href})
	if err != nil {
		return err
	}
	if len(got) == 0 {
		// Deleted remotely: recreate it, our edit is newer.
		etag, err := e.c.put(ctx, href, row.ICS, "")
		if err != nil {
			return err
		}
		return done(etag)
	}
	if sameContent(got[0].ics, row.ICS) {
		return done(got[0].etag) // our own upload, whose reply got lost
	}
	// Someone else changed it. The server's version wins; keep ours as a copy.
	e.rep.Conflicts++
	if o, err := cal.ParseObject(row.ICS); err == nil {
		uid := cal.NewUID()
		for _, ev := range o.Events {
			ev.UID = uid
			if ev.RecurrenceID == nil {
				ev.Summary += " (conflicted copy)"
			}
		}
		if err := e.st.SaveLocal(op.CalID, uid, o.ICS()); err != nil {
			return err
		}
	}
	if err := e.st.ClearOp(op.ID); err != nil {
		return err
	}
	return e.store(c, got)
}

func sameContent(a, b string) bool {
	x, err1 := cal.Parse(a)
	y, err2 := cal.Parse(b)
	return err1 == nil && err2 == nil && reflect.DeepEqual(x, y)
}

func (e *engine) refetch(ctx context.Context, c store.Calendar, href string) error {
	got, err := e.c.multiget(ctx, c.Href, []string{href})
	if err != nil {
		return err
	}
	return e.store(c, got)
}

func (e *engine) store(c store.Calendar, items []item) error {
	for _, it := range items {
		o, err := cal.ParseObject(it.ics)
		if err != nil {
			slog.Warn("skipping an unreadable calendar object", "href", it.href, "error", err)
			continue
		}
		if len(o.Events) == 0 {
			continue // a task or journal entry
		}
		ok, err := e.st.ApplyRemote(store.Object{CalID: c.ID, UID: o.UID(), Href: it.href, ETag: it.etag, ICS: it.ics})
		if err != nil {
			return err
		}
		if ok {
			e.rep.Pulled++
		}
	}
	return nil
}

func (e *engine) pull(ctx context.Context, c store.Calendar) error {
	stop := func(err error) bool { return errors.Is(err, ErrAuth) || isOffline(err) || ctx.Err() != nil }

	var ch *changes
	var err error
	if c.SyncToken != "" {
		if ch, err = e.c.syncCollection(ctx, c.Href, c.SyncToken); err != nil {
			if stop(err) {
				return err
			}
			ch = nil
		}
	}
	local, err := e.st.ObjectsIn(c.ID)
	if err != nil {
		return err
	}
	byPath := map[string]store.Object{}
	for _, o := range local {
		if o.Href != "" {
			byPath[e.c.path(o.Href)] = o
		}
	}
	if ch == nil {
		// Compare everything: first sync, or the token was rejected.
		if ch, err = e.c.syncCollection(ctx, c.Href, ""); err != nil {
			if stop(err) {
				return err
			}
			list, err := e.c.listETags(ctx, c.Href)
			if err != nil {
				return err
			}
			ch = &changes{changed: list}
		}
		there := map[string]bool{}
		for _, it := range ch.changed {
			there[e.c.path(it.href)] = true
		}
		for p, o := range byPath {
			if !there[p] {
				ch.deleted = append(ch.deleted, o.Href)
			}
		}
	}
	for _, h := range ch.deleted {
		if o, ok := byPath[e.c.path(h)]; ok {
			gone, err := e.st.RemoveRemote(c.ID, o.UID)
			if err != nil {
				return err
			}
			if gone {
				e.rep.Deleted++
			}
		}
	}
	var need []string
	for _, it := range ch.changed {
		if o, ok := byPath[e.c.path(it.href)]; !ok || it.etag == "" || o.ETag != it.etag {
			need = append(need, it.href)
		}
	}
	got, err := e.c.multiget(ctx, c.Href, need)
	if err != nil {
		return err
	}
	if err := e.store(c, got); err != nil {
		return err
	}
	return e.st.SetSyncToken(c.ID, ch.token)
}
