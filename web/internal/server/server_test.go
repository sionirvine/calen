package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sionirvine/calen/web/internal/cal"
	"github.com/sionirvine/calen/web/internal/davtest"
	"github.com/sionirvine/calen/web/internal/store"
)

const testPassword = "correct horse battery"

type client struct {
	t    *testing.T
	url  string
	http *http.Client
	st   *store.Store
	srv  *Server
	dav  *davtest.Server
	zone string
}

func start(t *testing.T) *client {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"), []byte("key"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hash, err := HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{BaseURL: "http://localhost", PasswordHash: hash + "\n", Static: fstest.MapFS{"index.html": {Data: []byte("page")}}}, st)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	d := davtest.New()
	t.Cleanup(d.Close)
	jar, _ := cookiejar.New(nil)
	return &client{t, ts.URL, &http.Client{Jar: jar}, st, s, d, "Europe/Berlin"}
}

// call returns the status and decodes the reply into out.
func (c *client) call(method, path string, in, out any) int {
	c.t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.url+path, body)
	req.Header.Set("X-Calen-TZ", c.zone)
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			c.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return resp.StatusCode
}

func (c *client) ok(method, path string, in, out any) {
	c.t.Helper()
	if code := c.call(method, path, in, out); code != 200 {
		c.t.Fatalf("%s %s: %d", method, path, code)
	}
}

type m = map[string]any

// connected signs in and adds a calendar.
func connected(t *testing.T) (*client, string) {
	c := start(t)
	c.ok("POST", "/api/login", m{"password": testPassword}, nil)
	a := m{"url": c.dav.URL, "username": "me", "password": "pw"}
	c.ok("POST", "/api/accounts", a, nil)
	id := int64(1)
	st := c.st
	st.SaveCalendar(store.Calendar{ID: "a1:/cal/me/personal/", AccountID: id, Href: "/cal/me/personal/", Name: "Personal", Color: "#ff8800"})
	st.SaveCalendar(store.Calendar{ID: "a1:/cal/me/work/", AccountID: id, Href: "/cal/me/work/", Name: "Work", Color: "#112233", Sort: 1})
	st.SaveCalendar(store.Calendar{ID: "a1:/cal/me/ro/", AccountID: id, Href: "/cal/me/ro/", Name: "Holidays", ReadOnly: true, Sort: 2})
	c.srv.book.Invalidate()
	return c, "a1:/cal/me/personal/"
}

func (c *client) occs(from, to string) []occJSON {
	c.t.Helper()
	var out []occJSON
	c.ok("GET", "/api/occurrences?from="+from+"&to="+to, nil, &out)
	return out
}

func TestLogin(t *testing.T) {
	c := start(t)
	for _, p := range []string{"/api/bootstrap", "/api/occurrences", "/api/stream", "/api/storage"} {
		if code := c.call("GET", p, nil, nil); code != 401 {
			t.Errorf("%s without a session: %d", p, code)
		}
	}
	for range maxFailures {
		if code := c.call("POST", "/api/login", m{"password": "nope"}, nil); code != 401 {
			t.Fatal(code)
		}
	}
	if code := c.call("POST", "/api/login", m{"password": testPassword}, nil); code != 429 {
		t.Fatal("not limited", code)
	}
	c.srv.limit.reset("127.0.0.1")
	c.ok("POST", "/api/login", m{"password": testPassword}, nil)
	c.ok("GET", "/api/bootstrap", nil, nil)
	c.ok("POST", "/api/logout", m{}, nil)
	if code := c.call("GET", "/api/bootstrap", nil, nil); code != 401 {
		t.Error("still signed in", code)
	}
}

func TestNewPasswordSignsOut(t *testing.T) {
	c := start(t)
	hash, _ := HashPassword(testPassword)
	other, _ := HashPassword("another password")
	open := func(h string) {
		if _, err := New(Config{BaseURL: "http://localhost", PasswordHash: h, Static: fstest.MapFS{"index.html": {Data: []byte("page")}}}, c.st); err != nil {
			t.Fatal(err)
		}
	}
	open(hash)
	if err := c.st.AddSession("x", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	open(hash + "\n")
	if c.st.SessionExpiry("x").IsZero() {
		t.Fatal("a restart signed out")
	}
	open(other)
	if !c.st.SessionExpiry("x").IsZero() {
		t.Fatal("the old session still works")
	}
}

func TestOtherSitesAreRefused(t *testing.T) {
	c, _ := connected(t)
	req, _ := http.NewRequest("POST", c.url+"/api/undo", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := c.http.Do(req)
	if err != nil || resp.StatusCode != 403 {
		t.Fatal(resp.StatusCode, err)
	}
}

func TestClientAddr(t *testing.T) {
	for _, x := range [][3]string{
		{"203.0.113.5:1", "1.1.1.1", "203.0.113.5"},
		{"10.88.0.2:1", "6.6.6.6, 198.51.100.7", "198.51.100.7"},
		{"127.0.0.1:1", "2001:db8:1:2:3::4", "2001:db8:1:2::/64"},
		{"127.0.0.1:1", "junk", "127.0.0.1"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = x[0]
		r.Header.Set("X-Forwarded-For", x[1])
		if got := clientAddr(r); got != x[2] {
			t.Errorf("%v: %s", x, got)
		}
	}
}

func TestCreateMoveEditUndo(t *testing.T) {
	c, id := connected(t)
	var made changed
	c.ok("POST", "/api/event", m{"cal": id, "title": "Trip", "start": "2026-03-28T10:00", "end": "2026-03-28T11:00", "setAlert": true, "alert": 10}, &made)
	o := c.occs("2026-03-28", "2026-03-29")
	if len(o) != 1 || o[0].Start != "2026-03-28T10:00" || o[0].Color != "#ff8800" || !o[0].Alert || o[0].Rev != made.Rev {
		t.Fatalf("%+v", o)
	}
	// Across the start of summer time, 10:00 stays 10:00.
	c.ok("POST", "/api/event/change", m{"cal": id, "uid": made.UID, "rev": made.Rev, "kind": "times", "start": "2026-03-29T10:00", "end": "2026-03-29T11:00"}, &made)
	c.zone = "UTC"
	if o := c.occs("2026-03-29", "2026-03-30"); len(o) != 1 || o[0].Start != "2026-03-29T08:00" {
		t.Fatalf("%+v", o)
	}
	c.zone = "Europe/Berlin"
	// A tab with old data can't overwrite this.
	var e m
	if code := c.call("POST", "/api/event/change", m{"cal": id, "uid": made.UID, "rev": o[0].Rev, "kind": "delete"}, &e); code != 409 {
		t.Fatal(code, e)
	}
	// Edit the fields and move to another calendar.
	c.ok("POST", "/api/event/change", m{"cal": id, "uid": made.UID, "rev": made.Rev, "kind": "fields", "to": "a1:/cal/me/work/",
		"title": "Trip 2", "notes": "hi", "images": []string{"https://img/i/1"}, "start": "2026-03-29T10:00", "end": "2026-03-29T11:00"}, &made)
	var ev eventJSON
	c.ok("GET", "/api/event?cal=a1:/cal/me/work/&uid="+made.UID, nil, &ev)
	if ev.Title != "Trip 2" || ev.Notes != "hi" || len(ev.Images) != 1 || ev.Alert == nil || *ev.Alert != 10 {
		t.Fatalf("%+v", ev)
	}
	for range 3 {
		c.ok("POST", "/api/undo", nil, nil)
	}
	if o := c.occs("2026-03-01", "2026-04-01"); len(o) != 0 {
		t.Fatalf("%+v", o)
	}
	if code := c.call("POST", "/api/undo", nil, nil); code != 400 {
		t.Error(code)
	}
	if c.st.PendingCount() != 0 {
		t.Error("undoing everything left uploads waiting")
	}
}

func TestSeriesOneAndAll(t *testing.T) {
	c, id := connected(t)
	var made changed
	c.ok("POST", "/api/event", m{"cal": id, "title": "Class", "start": "2026-11-03", "end": "2026-11-04", "allDay": true, "rrule": "FREQ=WEEKLY"}, &made)
	o := c.occs("2026-11-01", "2026-12-01")
	if len(o) != 4 || !o[1].Recurring || o[1].Inst == nil {
		t.Fatalf("%+v", o)
	}
	one := m{"cal": id, "uid": made.UID, "inst": o[1].Inst, "rev": made.Rev, "kind": "times", "start": "2026-11-11", "end": "2026-11-12", "allDay": true}
	one["to"] = "a1:/cal/me/work/"
	if code := c.call("POST", "/api/event/change", one, nil); code != 400 {
		t.Error("one instance changed calendar", code)
	}
	delete(one, "to")
	c.ok("POST", "/api/event/change", one, &made)
	c.ok("POST", "/api/event/change", m{"cal": id, "uid": made.UID, "inst": o[2].Inst, "rev": made.Rev, "kind": "delete"}, &made)
	got := ""
	for _, x := range c.occs("2026-11-01", "2026-12-01") {
		got += x.Start + " "
	}
	if got != "2026-11-03 2026-11-11 2026-11-24 " {
		t.Error(got)
	}
	c.ok("POST", "/api/event/change", m{"cal": id, "uid": made.UID, "inst": o[0].Inst, "rev": made.Rev, "kind": "delete", "all": true}, nil)
	if o := c.occs("2026-11-01", "2026-12-01"); len(o) != 0 {
		t.Errorf("%+v", o)
	}
}

func TestBadEdits(t *testing.T) {
	c, id := connected(t)
	base := m{"title": "x", "start": "2026-11-03T10:00", "end": "2026-11-03T11:00"}
	for name, change := range map[string]m{
		"read-only": {"cal": "a1:/cal/me/ro/"}, "unknown calendar": {"cal": "zz"}, "ends first": {"cal": id, "end": "2026-11-03T09:00"},
		"bad date": {"cal": id, "start": "soon"}, "script link": {"cal": id, "images": []string{"javascript:alert(1)"}},
		"injected rule": {"cal": id, "rrule": "FREQ=DAILY\r\nATTACH:x"}, "bad rule": {"cal": id, "rrule": "nonsense"},
	} {
		in := m{}
		for k, v := range base {
			in[k] = v
		}
		for k, v := range change {
			in[k] = v
		}
		if code := c.call("POST", "/api/event", in, nil); code < 400 || code >= 500 {
			t.Errorf("%s: %d", name, code)
		}
	}
}

// The repeated hour when clocks go back is ambiguous as wall-clock text.
func TestUnchangedTimesStayExact(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	for _, at := range []time.Time{time.Date(2026, 10, 25, 0, 30, 15, 0, time.UTC), time.Date(2026, 10, 25, 1, 30, 15, 0, time.UTC)} {
		tg := cal.Target{Start: at.In(loc), End: at.Add(time.Hour).In(loc)}
		sp, err := span(wall(tg.Start, false), wall(tg.End, false), false, &tg, loc)
		if err != nil || !sp.Start.Equal(tg.Start) || !sp.End.Equal(tg.End) {
			t.Error(sp, err)
		}
	}
}

func TestQuickAddAndSearch(t *testing.T) {
	c, _ := connected(t)
	var p m
	c.ok("POST", "/api/quickadd", m{"text": "Lunch with Süsan 24 Nov 12-1:30pm at Cafe /work !15m"}, &p)
	if p["title"] != "Lunch with Süsan" || p["calName"] != "Work" || p["alert"] != 15.0 || !strings.HasSuffix(p["start"].(string), "-11-24T12:00") {
		t.Fatalf("%v", p)
	}
	if len(c.srv.book.Entries()) != 0 {
		t.Fatal("a preview created the event")
	}
	c.ok("POST", "/api/quickadd", m{"text": "Dentist tomorrow 9am", "create": true}, nil)
	c.ok("POST", "/api/quickadd", m{"text": "Lunch with Süsan tomorrow 12-1:30pm at Cafe", "create": true}, nil)
	for q, want := range map[string]int{"dentist": 1, "susan cafe": 1, "dntst": 1, "": 2, "zebra": 0} {
		var hits []m
		c.ok("GET", "/api/search?q="+strings.ReplaceAll(q, " ", "+"), nil, &hits)
		if len(hits) != want {
			t.Errorf("%q: %v", q, hits)
		}
	}
}

func TestStorageAndUpload(t *testing.T) {
	c, _ := connected(t)
	stored := map[string]int{}
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			b, _ := io.ReadAll(r.Body)
			stored[r.URL.Path] = len(b)
		}
	}))
	defer s3.Close()
	upload := func(files map[string]string) (int, m) {
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		w.WriteField("title", "Trip")
		for n, body := range files {
			f, _ := w.CreateFormFile("file", n)
			io.WriteString(f, body)
		}
		w.Close()
		resp, err := c.http.Post(c.url+"/api/images", w.FormDataContentType(), &b)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out m
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	png := "\x89PNG\r\n\x1a\n123"
	if code, _ := upload(map[string]string{"a.png": png}); code != 400 {
		t.Error("uploaded without a host", code)
	}
	cfg := m{"host": "s3", "s3": m{"endpoint": s3.URL, "bucket": "b", "accessKeyId": "id", "pathStyle": true}}
	if code := c.call("PUT", "/api/storage", m{"config": cfg}, nil); code != 400 {
		t.Error("saved without a key", code)
	}
	c.ok("PUT", "/api/storage", m{"config": cfg, "key": "s3cr3t"}, nil)
	c.ok("PUT", "/api/storage", m{"config": cfg}, nil) // keeps the saved key
	c.ok("POST", "/api/storage/test", m{"config": cfg}, nil)
	var got json.RawMessage
	c.ok("GET", "/api/storage", nil, &got)
	if strings.Contains(string(got), "s3cr3t") {
		t.Fatal("the key was sent to the page")
	}
	moved := m{"host": "s3", "s3": m{"endpoint": "https://evil.example", "bucket": "b", "accessKeyId": "id"}}
	if code := c.call("PUT", "/api/storage", m{"config": moved}, nil); code != 400 {
		t.Error("the saved key may go to a new endpoint", code)
	}
	code, out := upload(map[string]string{"a.png": png})
	if urls, _ := out["urls"].([]any); code != 200 || len(urls) != 1 || stored[strings.TrimPrefix(fmt.Sprint(urls[0]), s3.URL)] != len(png) {
		t.Error(code, out, stored)
	}
	if code, _ := upload(map[string]string{"a.png": "<svg onload=x>"}); code != 400 {
		t.Error("accepted something that isn't an image", code)
	}
}

func TestStreamAndStatic(t *testing.T) {
	c, _ := connected(t)
	resp, err := c.http.Get(c.url + "/api/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	c.ok("PUT", "/api/settings", m{"theme": "dark"}, nil)
	buf := make([]byte, 4096)
	text := ""
	for !strings.Contains(text, `"theme":"dark"`) {
		n, err := resp.Body.Read(buf)
		if err != nil {
			t.Fatal(text, err)
		}
		text += string(buf[:n])
	}
	if !strings.Contains(text, "event: status") {
		t.Error(text)
	}

	resp, _ = c.http.Get(c.url + "/")
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Error(resp.StatusCode, resp.Header)
	}
	req, _ := http.NewRequest("GET", c.url+"/", nil)
	req.Header.Set("If-None-Match", resp.Header.Get("ETag"))
	if resp, _ = c.http.Do(req); resp.StatusCode != 304 {
		t.Error(resp.StatusCode)
	}
}
