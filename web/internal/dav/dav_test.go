package dav

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sionirvine/calen/web/internal/cal"
	"github.com/sionirvine/calen/web/internal/davtest"
	"github.com/sionirvine/calen/web/internal/store"
)

type fixture struct {
	t   *testing.T
	st  *store.Store
	acc store.Account
	pw  string
}

func setup(t *testing.T, url, user, pw string) *fixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"), []byte("key"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	id, err := st.AddAccount("test", url, user, pw)
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t, st, store.Account{ID: id, Name: "test", URL: url, Username: user}, pw}
}

func (f *fixture) try() (Report, error) {
	return SyncAccount(context.Background(), f.st, f.acc, f.pw)
}

func (f *fixture) sync() Report {
	f.t.Helper()
	r, err := f.try()
	if err != nil {
		f.t.Fatalf("sync: %v", err)
	}
	return r
}

func (f *fixture) cal() string {
	f.t.Helper()
	c, err := f.st.Calendars()
	if err != nil || len(c) == 0 {
		f.t.Fatalf("no calendars: %v", err)
	}
	return c[0].ID
}

func (f *fixture) titles() string {
	f.t.Helper()
	objs, err := f.st.Objects()
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, o := range objs {
		p, _ := cal.ParseObject(o.ICS)
		out = append(out, p.Master().Summary)
	}
	return fmt.Sprint(len(out), " ", strings.Join(out, "|"))
}

func (f *fixture) rename(uid, title string) {
	f.t.Helper()
	row, _ := f.st.Object(f.cal(), uid)
	if row == nil {
		f.t.Fatalf("no object %s", uid)
	}
	o, _ := cal.ParseObject(row.ICS)
	o.Master().Summary = title
	if err := f.st.SaveLocal(row.CalID, uid, o.ICS()); err != nil {
		f.t.Fatal(err)
	}
}

var at = time.Date(2026, 11, 20, 3, 0, 0, 0, time.UTC)

func fake(t *testing.T) (*davtest.Server, *fixture) {
	s := davtest.New()
	t.Cleanup(s.Close)
	return s, setup(t, s.URL, "me", "pw")
}

func TestPullPushDelete(t *testing.T) {
	s, f := fake(t)
	s.Set("a.ics", davtest.Event("a", "One", at))
	if r := f.sync(); r.Pulled != 1 || f.titles() != "1 One" {
		t.Fatalf("%+v %s", r, f.titles())
	}
	c, _ := f.st.Calendars()
	if len(c) != 1 || c[0].Color != "#FF8800" || c[0].Name != "Personal" || c[0].ReadOnly {
		t.Fatalf("%+v", c)
	}
	// Local create, edit, and remote create + delete.
	ev := cal.NewEvent("Mine", cal.At(at), cal.At(at.Add(time.Hour)))
	f.st.SaveLocal(f.cal(), ev.UID, cal.NewObject(ev).ICS())
	f.rename("a", "One!")
	s.Set("b.ics", davtest.Event("b", "Two", at))
	r := f.sync()
	if r.Pushed != 2 || r.Pulled != 1 || f.st.PendingCount() != 0 {
		t.Fatalf("%+v", r)
	}
	all := s.All()
	if len(all) != 3 || !strings.Contains(all["a.ics"], "One!") || !strings.Contains(all["a.ics"], "X-OTHER-APP:keep") {
		t.Fatalf("%v", all)
	}
	s.Set("b.ics", "")
	f.st.Apply([]store.Edit{{CalID: f.cal(), UID: "a"}}, nil)
	if r := f.sync(); r.Deleted != 1 || r.Pushed != 1 || f.titles() != "1 Mine" || len(s.All()) != 1 {
		t.Fatalf("%+v %s", r, f.titles())
	}
	// Nothing to do now.
	if r := f.sync(); r.Pulled+r.Pushed+r.Deleted != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestConflictKeepsBoth(t *testing.T) {
	s, f := fake(t)
	s.Set("a.ics", davtest.Event("a", "One", at))
	f.sync()
	f.rename("a", "Mine")
	s.Set("a.ics", davtest.Event("a", "Theirs", at))
	if r := f.sync(); r.Conflicts != 1 {
		t.Fatalf("%+v", r)
	}
	f.sync()
	if got := f.titles(); got != "2 Theirs|Mine (conflicted copy)" && got != "2 Mine (conflicted copy)|Theirs" {
		t.Fatal(got)
	}
	if len(s.All()) != 2 {
		t.Fatalf("%v", s.All())
	}
}

func TestEditBeatsRemoteDelete(t *testing.T) {
	s, f := fake(t)
	s.Set("a.ics", davtest.Event("a", "One", at))
	f.sync()
	f.rename("a", "Still needed")
	s.Set("a.ics", "")
	f.sync()
	if f.titles() != "1 Still needed" || len(s.All()) != 1 {
		t.Fatal(f.titles(), s.All())
	}
}

func TestDeleteLosesToRemoteEdit(t *testing.T) {
	s, f := fake(t)
	s.Set("a.ics", davtest.Event("a", "One", at))
	f.sync()
	f.st.Apply([]store.Edit{{CalID: f.cal(), UID: "a"}}, nil)
	s.Set("a.ics", davtest.Event("a", "Changed", at))
	f.sync()
	if f.titles() != "1 Changed" {
		t.Fatal(f.titles())
	}
}

func TestNoETagDoesNotCauseConflicts(t *testing.T) {
	s, f := fake(t)
	s.With(func(s *davtest.Server) { s.NoETag = true })
	ev := cal.NewEvent("v1", cal.At(at), cal.At(at.Add(time.Hour)))
	f.st.SaveLocal(f.cal2(), ev.UID, cal.NewObject(ev).ICS())
	f.sync()
	f.rename(ev.UID, "v2")
	if r := f.sync(); r.Conflicts != 0 || f.titles() != "1 v2" || len(s.All()) != 1 {
		t.Fatalf("%+v %s", r, f.titles())
	}
}

// cal2 makes sure the calendar list was fetched first.
func (f *fixture) cal2() string { f.sync(); return f.cal() }

func TestLostReplyIsNotAConflict(t *testing.T) {
	s, f := fake(t)
	ev := cal.NewEvent("Once", cal.At(at), cal.At(at.Add(time.Hour)))
	f.st.SaveLocal(f.cal2(), ev.UID, cal.NewObject(ev).ICS())
	s.With(func(s *davtest.Server) { s.LoseReply = true })
	if _, err := f.try(); !isOffline(err) {
		t.Fatalf("%v", err)
	}
	if r := f.sync(); r.Conflicts != 0 || f.titles() != "1 Once" || f.st.PendingCount() != 0 {
		t.Fatalf("%+v %s", r, f.titles())
	}
}

func TestOfflineKeepsChanges(t *testing.T) {
	s, f := fake(t)
	s.Set("a.ics", davtest.Event("a", "One", at))
	f.sync()
	s.With(func(s *davtest.Server) { s.Down = true })
	f.rename("a", "Offline edit")
	if _, err := f.try(); !isOffline(err) {
		t.Fatalf("%v", err)
	}
	s.With(func(s *davtest.Server) { s.Down = false })
	f.sync()
	if !strings.Contains(s.All()["a.ics"], "Offline edit") {
		t.Fatal("edit lost")
	}
}

func TestRefusedChangeDoesNotBlockOthers(t *testing.T) {
	s, f := fake(t)
	s.Set("a.ics", davtest.Event("a", "One", at))
	f.sync()
	f.rename("a", "Nope")
	s.With(func(s *davtest.Server) { s.RefusePuts = true })
	s.Set("b.ics", davtest.Event("b", "Two", at))
	r := f.sync()
	if len(r.Refused) != 1 || r.Pulled != 1 || f.st.PendingCount() != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestServersWithoutSyncAndWithPaging(t *testing.T) {
	s, f := fake(t)
	for i := range 7 {
		s.Set(fmt.Sprintf("%d.ics", i), davtest.Event(fmt.Sprint(i), "E", at))
	}
	s.With(func(s *davtest.Server) { s.PageSize = 3 })
	if r := f.sync(); r.Pulled != 7 || r.Deleted != 0 {
		t.Fatalf("%+v", r)
	}
	s.With(func(s *davtest.Server) { s.NoSync = true })
	s.Set("1.ics", "")
	s.Set("8.ics", davtest.Event("8", "E", at))
	if r := f.sync(); r.Pulled != 1 || r.Deleted != 1 {
		t.Fatalf("%+v", r)
	}
	// An invalid token falls back to a full comparison.
	s.With(func(s *davtest.Server) { s.NoSync = false })
	f.st.SetSyncToken(f.cal(), "garbage")
	s.Set("2.ics", "")
	if r := f.sync(); r.Deleted != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestDeletedDuringUpload(t *testing.T) {
	s, f := fake(t)
	ev := cal.NewEvent("Gone", cal.At(at), cal.At(at.Add(time.Hour)))
	c := f.cal2()
	f.st.SaveLocal(c, ev.UID, cal.NewObject(ev).ICS())
	op, _ := f.st.PendingOps()
	href := objectHref(davtest.Cal, ev.UID)
	s.Set(strings.TrimPrefix(href, davtest.Cal), cal.NewObject(ev).ICS())
	f.st.Apply([]store.Edit{{CalID: c, UID: ev.UID}}, nil) // deleted while the PUT was running
	f.st.MarkUploaded(op[0], href, `"r1"`)
	f.sync()
	if len(s.All()) != 0 || f.titles() != "0 " {
		t.Fatal("event came back", s.All(), f.titles())
	}
}

func TestWrongPassword(t *testing.T) {
	_, f := fake(t)
	f.pw = "no"
	if _, err := f.try(); !errors.Is(err, ErrAuth) {
		t.Fatalf("%v", err)
	}
}

func TestObjectHref(t *testing.T) {
	if got := objectHref("/dav/cal", "a b@calen"); got != "/dav/cal/a-b-calen.ics" {
		t.Error(got)
	}
}

// TestLive runs against a real server when CALEN_TEST_DAV=url,user,pass is set.
func TestLive(t *testing.T) {
	v := strings.SplitN(os.Getenv("CALEN_TEST_DAV"), ",", 3)
	if len(v) != 3 {
		t.Skip("CALEN_TEST_DAV not set")
	}
	a, b := setup(t, v[0], v[1], v[2]), setup(t, v[0], v[1], v[2])
	a.sync()
	b.sync()
	ev := cal.NewEvent("Created by the Calen Web test", cal.At(at), cal.At(at.Add(time.Hour)))
	a.st.SaveLocal(a.cal(), ev.UID, cal.NewObject(ev).ICS())
	if r := a.sync(); r.Pushed != 1 {
		t.Fatalf("%+v", r)
	}
	if r := b.sync(); r.Pulled != 1 {
		t.Fatalf("%+v", r)
	}
	a.rename(ev.UID, "A")
	b.rename(ev.UID, "B")
	a.sync()
	if r := b.sync(); r.Conflicts != 1 {
		t.Fatalf("%+v", r)
	}
	b.sync()
	a.sync()
	if row, _ := b.st.Object(b.cal(), ev.UID); row == nil || !strings.Contains(row.ICS, "SUMMARY:A") {
		t.Fatal("the server version should win")
	}
	// Clean up what the test made.
	for _, o := range func() []store.Object { x, _ := a.st.Objects(); return x }() {
		if o.UID == ev.UID || strings.Contains(o.ICS, "(conflicted copy)") {
			a.st.Apply([]store.Edit{{CalID: o.CalID, UID: o.UID}}, nil)
		}
	}
	a.sync()
	b.sync()
	if row, _ := b.st.Object(b.cal(), ev.UID); row != nil {
		t.Fatal("delete didn't arrive")
	}
}
