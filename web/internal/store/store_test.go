package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "t.db")
	s, err := Open(p, []byte("key"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	id, _ := s.AddAccount("a", "https://x/", "me", "secret pw")
	if err := s.SaveCalendar(Calendar{ID: "c", AccountID: id, Href: "/c/", Name: "C", Color: "#ffffff"}); err != nil {
		t.Fatal(err)
	}
	return s, p
}

func ops(t *testing.T, s *Store) []Op {
	t.Helper()
	o, err := s.PendingOps()
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestQueue(t *testing.T) {
	s, _ := open(t)
	// Edits are merged, and deleting something never uploaded leaves nothing to do.
	s.SaveLocal("c", "u", "1")
	s.SaveLocal("c", "u", "2")
	if o := ops(t, s); len(o) != 1 || o[0].Delete || o[0].Href != "" {
		t.Fatalf("%+v", o)
	}
	s.Apply([]Edit{{"c", "u", ""}}, nil)
	if len(ops(t, s)) != 0 {
		t.Fatal("delete of a new event was queued")
	}
	// Deleting an uploaded one is queued with its ETag.
	s.ApplyRemote(Object{"c", "r", "/c/r.ics", `"1"`, "x"})
	s.SaveLocal("c", "r", "y")
	s.Apply([]Edit{{"c", "r", ""}}, nil)
	if o := ops(t, s); len(o) != 1 || !o[0].Delete || o[0].ETag != `"1"` || o[0].Href != "/c/r.ics" {
		t.Fatalf("%+v", o)
	}
}

func TestRemoteNeverOverwritesWaitingEdit(t *testing.T) {
	s, _ := open(t)
	s.SaveLocal("c", "u", "mine")
	if ok, _ := s.ApplyRemote(Object{"c", "u", "/c/u.ics", "e", "theirs"}); ok {
		t.Fatal("overwrote an edit")
	}
	if ok, _ := s.RemoveRemote("c", "u"); ok {
		t.Fatal("removed an edit")
	}
}

func TestEditDuringUpload(t *testing.T) {
	s, _ := open(t)
	s.SaveLocal("c", "u", "1")
	op := ops(t, s)[0]
	s.SaveLocal("c", "u", "2")
	s.MarkUploaded(op, "/c/u.ics", "e1")
	if o := ops(t, s); len(o) != 1 || o[0].Href != "/c/u.ics" || o[0].ETag != "e1" {
		t.Fatalf("%+v", o)
	}
}

func TestApplyIsAllOrNothing(t *testing.T) {
	s, _ := open(t)
	s.SaveLocal("c", "u", "1")
	err := s.Apply([]Edit{{"c", "new", "x"}, {"c", "u", "2"}}, map[int]string{0: "", 1: Rev("other")})
	if !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if o, _ := s.Object("c", "new"); o != nil {
		t.Fatal("half applied")
	}
	if err := s.Apply([]Edit{{"c", "u", "2"}}, map[int]string{0: Rev("1")}); err != nil {
		t.Fatal(err)
	}
}

func TestSecrets(t *testing.T) {
	s, path := open(t)
	if p, err := s.Password(1); err != nil || p != "secret pw" {
		t.Fatal(p, err)
	}
	var raw []byte
	s.db.QueryRow("SELECT value FROM secrets").Scan(&raw)
	if len(raw) == 0 || string(raw) == "secret pw" {
		t.Fatal("stored in the clear")
	}
	s.Close()
	other, err := Open(path, []byte("another key"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.Password(1); err == nil {
		t.Fatal("decrypted with the wrong key")
	}
	if err := other.RemoveAccount(1); err != nil {
		t.Fatal(err)
	}
	if c, _ := other.Calendars(); len(c) != 0 {
		t.Fatal("calendars left behind")
	}
}

func TestSettingsSessionsAlarms(t *testing.T) {
	s, _ := open(t)
	v := 5
	s.Setting("none", &v)
	if v != 5 {
		t.Error("missing setting changed the default")
	}
	s.SetSetting("n", 7)
	s.Setting("n", &v)
	if v != 7 {
		t.Error(v)
	}
	s.AddSession("h", "me@example.com", time.Now().Add(time.Hour))
	s.AddSession("old", "me@example.com", time.Now().Add(-time.Hour))
	ends := func(h string) time.Time { _, e := s.Session(h); return e }
	if who, _ := s.Session("h"); who != "me@example.com" || ends("h").IsZero() || !ends("old").IsZero() || !ends("x").IsZero() {
		t.Error("session expiry")
	}
	if !s.ClaimAlarm("k") || s.ClaimAlarm("k") {
		t.Error("alarm claimed twice")
	}
	s.RememberAlert("k", "p")
	s.Snooze("k", time.Now().Add(-time.Second))
	if d, err := s.DueSnoozes(time.Now()); err != nil || len(d) != 1 || d[0] != "p" {
		t.Error(d, err)
	}
	if d, _ := s.DueSnoozes(time.Now()); len(d) != 0 {
		t.Error("snoozed twice")
	}
}
