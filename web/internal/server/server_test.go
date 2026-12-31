package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sionirvine/calen/web/internal/cal"
	"github.com/sionirvine/calen/web/internal/davtest"
	"github.com/sionirvine/calen/web/internal/store"
)

const testEmail = "me@example.com"

type client struct {
	t    *testing.T
	url  string
	http *http.Client
	st   *store.Store
	srv  *Server
	dav  *davtest.Server
	zone string
	mail chan [3]string // to, subject, body
}

func start(t *testing.T) *client {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"), []byte("key"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	inbox := make(chan [3]string, 20)
	s, err := New(testConfig(func(to, subject, body string) error { inbox <- [3]string{to, subject, body}; return nil }), st)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	d := davtest.New()
	t.Cleanup(d.Close)
	jar, _ := cookiejar.New(nil)
	return &client{t, ts.URL, &http.Client{Jar: jar}, st, s, d, "Europe/Berlin", inbox}
}

func testConfig(send func(to, subject, body string) error) Config {
	return Config{BaseURL: "http://localhost", Emails: []string{testEmail, "second@example.com"}, Mail: send, Static: fstest.MapFS{"index.html": {Data: []byte("page")}}}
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
	c.signIn()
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

// ask requests a code and returns the one that was mailed.
func (c *client) ask(email string) string {
	c.t.Helper()
	c.ok("POST", "/api/login/code", m{"email": email}, nil)
	select {
	case x := <-c.mail:
		if x[0] != strings.ToLower(strings.TrimSpace(email)) {
			c.t.Fatalf("mailed to %q", x[0])
		}
		code, _, _ := strings.Cut(x[1], " ")
		if !regexp.MustCompile(`^\d{7}$`).MatchString(code) || !strings.Contains(x[2], "\n"+code+"\n") {
			c.t.Fatalf("no code in %q", x)
		}
		return code
	case <-time.After(5 * time.Second):
		c.t.Fatal("no mail")
		return ""
	}
}

func (c *client) signIn() {
	c.t.Helper()
	c.ok("POST", "/api/login", m{"code": c.ask(testEmail)}, nil)
}

func (c *client) login(code string) int {
	c.t.Helper()
	return c.call("POST", "/api/login", m{"code": code}, nil)
}

func other(code string) string { // a wrong code
	if code[0] == '9' {
		return "0" + code[1:]
	}
	return string(code[0]+1) + code[1:]
}

func TestLogin(t *testing.T) {
	c := start(t)
	for _, p := range []string{"/api/bootstrap", "/api/occurrences", "/api/stream", "/api/storage"} {
		if code := c.call("GET", p, nil, nil); code != 401 {
			t.Errorf("%s without a session: %d", p, code)
		}
	}
	if got := c.login("1234567"); got != 410 {
		t.Error("a code nobody asked for:", got)
	}
	code := c.ask("  Me@Example.com ")
	if got := c.login(other(code)); got != 401 {
		t.Error("wrong code:", got)
	}
	if got := c.login(code[:3] + " " + code[3:]); got != 200 { // as people copy it
		t.Fatal("right code:", got)
	}
	c.ok("GET", "/api/bootstrap", nil, nil)
	if got := c.login(code); got != 410 {
		t.Error("a code works twice:", got)
	}
	c.ok("POST", "/api/logout", m{}, nil)
	if code := c.call("GET", "/api/bootstrap", nil, nil); code != 401 {
		t.Error("still signed in", code)
	}
}

func TestLoginThreeTries(t *testing.T) {
	c := start(t)
	code := c.ask(testEmail)
	for i, want := range []int{401, 401, 410, 410} {
		if got := c.login(other(code)); got != want {
			t.Errorf("try %d: %d", i, got)
		}
	}
	if got := c.login(code); got != 410 {
		t.Error("the code still works:", got)
	}
}

func TestLoginCodeExpiresAndIsReplaced(t *testing.T) {
	c := start(t)
	first := c.ask(testEmail)
	second := c.ask(testEmail)
	if first != second && c.login(first) != 401 {
		t.Error("the replaced code works")
	}
	c.srv.codes.mu.Lock()
	for _, x := range c.srv.codes.open {
		x.expires = time.Now().Add(-time.Second)
	}
	n := len(c.srv.codes.open)
	c.srv.codes.mu.Unlock()
	if n != 1 {
		t.Error("open codes:", n)
	}
	if got := c.login(second); got != 410 {
		t.Error("expired code:", got)
	}
}

// A code is worth nothing in another browser, e.g. when someone is talked into
// reading it out.
func TestLoginCodeBelongsToBrowser(t *testing.T) {
	c := start(t)
	code := c.ask(testEmail)
	jar := c.http.Jar
	c.http.Jar, _ = cookiejar.New(nil)
	if got := c.login(code); got != 410 {
		t.Error("another browser:", got)
	}
	c.http.Jar = jar
	if got := c.login(code); got != 200 {
		t.Error("the right browser:", got)
	}
}

// An address that isn't on the list gets the same replies, but no mail.
func TestLoginUnknownAddress(t *testing.T) {
	c := start(t)
	var a, b m
	c.ok("POST", "/api/login/code", m{"email": "stranger@example.com"}, &a)
	for i, want := range []int{401, 401, 410} {
		if got := c.login("1234567"); got != want {
			t.Errorf("try %d: %d", i, got)
		}
	}
	if got := c.login(""); got != 410 {
		t.Error("empty code:", got)
	}
	c.ok("POST", "/api/login/code", m{"email": testEmail}, &b)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("the replies differ: %v, %v", a, b)
	}
	if x := <-c.mail; x[0] != testEmail {
		t.Error("mail to", x[0])
	}
	for _, e := range []string{"", "me", "me@example.com\r\nBcc: x@example.com", "Me <me@example.com>", "me@example.com, x@example.com"} {
		if got := c.call("POST", "/api/login/code", m{"email": e}, nil); got != 400 {
			t.Errorf("%q: %d", e, got)
		}
	}
}

func TestLoginLimits(t *testing.T) {
	c := start(t)
	for range 5 {
		c.ask(testEmail)
	}
	if got := c.call("POST", "/api/login/code", m{"email": testEmail}, nil); got != 429 {
		t.Error("codes per visitor:", got)
	}
	c.srv.asks.reset("127.0.0.1")
	c.ask(testEmail)
	c.srv.asks.reset("127.0.0.1")
	if got := c.call("POST", "/api/login/code", m{"email": testEmail}, nil); got != 429 {
		t.Error("codes per address:", got)
	}
	c.ask("second@example.com")
	for range 10 {
		c.login("x")
	}
	if got := c.login("x"); got != 429 {
		t.Error("wrong codes:", got)
	}
}

func TestLoginMailTrouble(t *testing.T) {
	c := start(t)
	done := make(chan bool)
	c.srv.mail = func(_, _, _ string) error { defer close(done); return errors.New("no route") }
	var r struct{ Trouble bool }
	c.ok("POST", "/api/login/code", m{"email": testEmail}, &r)
	<-done
	for range 100 { // stored just after sending
		if c.srv.mailTrouble.Load() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.srv.mail = func(_, _, _ string) error { return nil }
	c.ok("POST", "/api/login/code", m{"email": "stranger@example.com"}, &r)
	if !r.Trouble {
		t.Error("the failure isn't reported")
	}
}

func TestRemovedAddressIsSignedOut(t *testing.T) {
	c := start(t)
	c.signIn()
	c.ok("GET", "/api/bootstrap", nil, nil)
	delete(c.srv.allowed, testEmail)
	if got := c.call("GET", "/api/bootstrap", nil, nil); got != 401 {
		t.Error("still signed in:", got)
	}
}

func TestStaysSignedIn(t *testing.T) {
	c := start(t)
	c.signIn()
	u, _ := url.Parse(c.url)
	h := tokenHash(c.http.Jar.Cookies(u)[0].Value)
	year := 365 * 24 * time.Hour
	if _, exp := c.st.Session(h); time.Until(exp) < year {
		t.Error("ends", exp)
	}
	// A visit after a long break starts the time anew, here and in the browser.
	c.st.AddSession(h, testEmail, time.Now().Add(time.Hour))
	resp, err := c.http.Get(c.url + "/api/bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, exp := c.st.Session(h); time.Until(exp) < year {
		t.Error("not renewed:", exp)
	}
	if k := resp.Cookies(); len(k) != 1 || k[0].MaxAge != 400*24*3600 || !k[0].HttpOnly {
		t.Errorf("cookie: %v", k)
	}
}

func TestSignOutEverywhere(t *testing.T) {
	c := start(t)
	c.signIn()
	phone := c.http.Jar
	c.http.Jar, _ = cookiejar.New(nil)
	c.signIn()
	c.st.AddPushSub("https://push.example.com/1", "{}")
	c.ok("POST", "/api/logout", m{"everywhere": true}, nil)
	c.http.Jar = phone
	if got := c.call("GET", "/api/bootstrap", nil, nil); got != 401 {
		t.Error("the other device is still signed in:", got)
	}
	if subs, _ := c.st.PushSubs(); len(subs) != 0 {
		t.Error("the other device still gets reminders")
	}
}

func TestParseEmails(t *testing.T) {
	got, err := ParseEmails(" Me@Example.com, b@example.com;c@example.com\n")
	if err != nil || !reflect.DeepEqual(got, []string{"me@example.com", "b@example.com", "c@example.com"}) {
		t.Error(got, err)
	}
	for _, s := range []string{"", " , ", "me", "a@example.com, nope"} {
		if _, err := ParseEmails(s); err == nil {
			t.Errorf("%q accepted", s)
		}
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
