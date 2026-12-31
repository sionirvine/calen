// Package davtest is a small in-memory CalDAV server for tests. It is strict
// about If-Match / If-None-Match and can misbehave in the ways real servers do.
package davtest

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

type obj struct {
	ics     string
	rev     int
	deleted bool
}

type Server struct {
	*httptest.Server
	mu   sync.Mutex
	objs map[string]*obj
	rev  int
	// Switches for misbehaviour.
	Down       bool // answer 503
	NoETag     bool // leave the ETag out of PUT replies
	NoSync     bool // no sync-collection support
	LoseReply  bool // store the next PUT but answer 503
	RefusePuts bool // answer 403 to uploads
	PageSize   int  // truncate sync-collection replies
	Password   string
}

const Cal = "/cal/me/personal/"

func New() *Server {
	s := &Server{objs: map[string]*obj{}, Password: "pw"}
	s.Server = httptest.NewServer(s)
	return s
}

// Set stores an object as another client would; "" deletes it.
func (s *Server) Set(name, ics string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set(Cal+name, ics)
}

func (s *Server) set(path, ics string) *obj {
	s.rev++
	s.objs[path] = &obj{ics, s.rev, ics == ""}
	return s.objs[path]
}

// All returns the stored objects by file name.
func (s *Server) All() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for p, o := range s.objs {
		if !o.deleted {
			out[strings.TrimPrefix(p, Cal)] = o.ics
		}
	}
	return out
}

func (s *Server) With(f func(*Server)) { s.mu.Lock(); defer s.mu.Unlock(); f(s) }

var esc = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func etag(o *obj) string { return fmt.Sprintf(`"r%d"`, o.rev) }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Down {
		w.WriteHeader(503)
		return
	}
	if r.URL.Path == "/.well-known/caldav" {
		http.Redirect(w, r, "/dav/", http.StatusMovedPermanently)
		return
	}
	if u, p, _ := r.BasicAuth(); u != "me" || p != s.Password {
		w.WriteHeader(401)
		return
	}
	b, _ := io.ReadAll(r.Body)
	body := string(b)
	multi := func(inner string) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(207)
		io.WriteString(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:ic="http://apple.com/ns/ical/">`+inner+`</d:multistatus>`)
	}
	prop := func(href, props string) string {
		return `<d:response><d:href>` + href + `</d:href><d:propstat><d:prop>` + props + `</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`
	}
	o := s.objs[r.URL.Path]
	if o != nil && o.deleted {
		o = nil
	}
	switch r.Method {
	case "PROPFIND":
		switch {
		case strings.Contains(body, "current-user-principal") && r.URL.Path == "/dav/":
			multi(prop("/dav/", "<d:current-user-principal><d:href>/me/</d:href></d:current-user-principal>"))
		case strings.Contains(body, "calendar-home-set") && r.URL.Path == "/me/":
			multi(prop("/me/", "<c:calendar-home-set><d:href>/cal/me/</d:href></c:calendar-home-set>"))
		case r.URL.Path == "/cal/me/":
			multi(prop("/cal/me/", "<d:resourcetype><d:collection/></d:resourcetype>") +
				prop(Cal, `<d:resourcetype><d:collection/><c:calendar/></d:resourcetype><d:displayname>Personal</d:displayname><ic:calendar-color>#FF8800FF</ic:calendar-color>
				<c:supported-calendar-component-set><c:comp name="VEVENT"/></c:supported-calendar-component-set>`) +
				prop("/cal/me/tasks/", `<d:resourcetype><d:collection/><c:calendar/></d:resourcetype><c:supported-calendar-component-set><c:comp name="VTODO"/></c:supported-calendar-component-set>`))
		case r.URL.Path == Cal:
			out := prop(Cal, "<d:resourcetype><d:collection/></d:resourcetype>")
			for p, o := range s.objs {
				if !o.deleted {
					out += prop(p, "<d:getetag>"+etag(o)+"</d:getetag>")
				}
			}
			multi(out)
		default:
			w.WriteHeader(404)
		}
	case "REPORT":
		if strings.Contains(body, "calendar-multiget") {
			out := ""
			for _, part := range strings.Split(body, "<d:href>")[1:] {
				p, _, _ := strings.Cut(part, "</d:href>")
				if o := s.objs[p]; o != nil && !o.deleted {
					out += prop(p, "<d:getetag>"+etag(o)+"</d:getetag><c:calendar-data>"+esc.Replace(o.ics)+"</c:calendar-data>")
				} else {
					out += "<d:response><d:href>" + p + "</d:href><d:status>HTTP/1.1 404 Not Found</d:status></d:response>"
				}
			}
			multi(out)
			return
		}
		if s.NoSync {
			w.WriteHeader(501)
			return
		}
		_, t, _ := strings.Cut(body, "<d:sync-token>")
		t, _, _ = strings.Cut(t, "</d:sync-token>")
		since := 0
		if t != "" {
			if _, err := fmt.Sscanf(t, "tok-%d", &since); err != nil || since > s.rev {
				w.WriteHeader(403)
				io.WriteString(w, `<d:error xmlns:d="DAV:"><d:valid-sync-token/></d:error>`)
				return
			}
		}
		out, n, last := "", 0, s.rev
		for rev := since + 1; rev <= s.rev; rev++ {
			for p, o := range s.objs {
				if o.rev != rev || o.deleted && t == "" {
					continue
				}
				if s.PageSize > 0 && n == s.PageSize {
					out += "<d:response><d:href>" + Cal + "</d:href><d:status>HTTP/1.1 507 Insufficient Storage</d:status></d:response>"
					multi(out + fmt.Sprintf("<d:sync-token>tok-%d</d:sync-token>", rev-1))
					return
				}
				n++
				if o.deleted {
					out += "<d:response><d:href>" + p + "</d:href><d:status>HTTP/1.1 404 Not Found</d:status></d:response>"
				} else {
					out += prop(p, "<d:getetag>"+etag(o)+"</d:getetag>")
				}
			}
		}
		multi(out + fmt.Sprintf("<d:sync-token>tok-%d</d:sync-token>", last))
	case "PUT":
		if s.RefusePuts {
			w.WriteHeader(403)
			return
		}
		im, inm := r.Header.Get("If-Match"), r.Header.Get("If-None-Match")
		if inm == "*" && o != nil || im != "" && (o == nil || etag(o) != im) {
			w.WriteHeader(412)
			return
		}
		o = s.set(r.URL.Path, body)
		if s.LoseReply {
			s.LoseReply = false
			w.WriteHeader(503)
			return
		}
		if !s.NoETag {
			w.Header().Set("ETag", etag(o))
		}
		w.WriteHeader(201)
	case "DELETE":
		if o == nil {
			w.WriteHeader(404)
			return
		}
		if im := r.Header.Get("If-Match"); im != "" && im != etag(o) {
			w.WriteHeader(412)
			return
		}
		s.set(r.URL.Path, "")
		w.WriteHeader(204)
	default:
		w.WriteHeader(405)
	}
}

// Event builds a one-event calendar for tests.
func Event(uid, summary string, start time.Time) string {
	f := "20060102T150405Z"
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//other//EN\r\nBEGIN:VEVENT\r\nUID:" + uid + "\r\nSUMMARY:" + summary +
		"\r\nX-OTHER-APP:keep\r\nDTSTART:" + start.UTC().Format(f) + "\r\nDTEND:" + start.Add(time.Hour).UTC().Format(f) + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
}
