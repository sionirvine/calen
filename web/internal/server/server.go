// Package server is the HTTP side: login, JSON API, live updates and the page.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sionirvine/calen/web/internal/agenda"
	"github.com/sionirvine/calen/web/internal/alerts"
	"github.com/sionirvine/calen/web/internal/dav"
	"github.com/sionirvine/calen/web/internal/store"
)

type Config struct {
	BaseURL string   // https://calen.example.com
	Emails  []string // who may sign in, from ParseEmails
	Mail    func(to, subject, body string) error
	Version string
	Static  fs.FS
}

type Server struct {
	st      *store.Store
	book    *agenda.Book
	sync    *dav.Manager
	alerts  *alerts.Service
	hub     hub
	undo    undoStack
	baseURL string
	secure  bool
	version string
	handler http.Handler

	allowed     map[string]bool
	mail        func(to, subject, body string) error
	mailTrouble atomic.Bool // the last code couldn't be sent
	codes       challenges
	asks        *limiter // codes asked for, per visitor address
	mails       *limiter // codes asked for, per email address
	wrong       *limiter // wrong codes, per visitor address
}

func New(cfg Config, st *store.Store) (*Server, error) {
	if len(cfg.Emails) == 0 || cfg.Mail == nil {
		return nil, errors.New("nobody can sign in: no email addresses or mail server")
	}
	allowed := map[string]bool{}
	for _, e := range cfg.Emails {
		allowed[e] = true
	}
	s := &Server{st: st, book: agenda.New(st), sync: dav.NewManager(st), version: cfg.Version,
		baseURL: cfg.BaseURL, secure: strings.HasPrefix(cfg.BaseURL, "https://"), allowed: allowed, mail: cfg.Mail,
		codes: challenges{open: map[string]*challenge{}},
		asks:  newLimiter(5, 15*time.Minute), mails: newLimiter(6, time.Hour), wrong: newLimiter(10, 15*time.Minute)}
	s.hub.tabs = map[chan event]bool{}
	s.alerts = alerts.New(st, s.book, cfg.BaseURL)
	s.alerts.OnAlert = func(n alerts.Notice) { s.hub.send("alert", n) }
	s.sync.OnStatus = func(x dav.Status) { s.hub.send("status", x) }
	s.sync.OnNote = func(t string) { s.hub.send("note", t) }
	s.sync.OnData = func() { s.book.Invalidate(); s.hub.send("data", nil) }

	files, err := staticFiles(cfg.Static)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", files)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if err := st.Ping(); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok\n"))
	})
	mux.Handle("POST /api/login/code", s.api(s.requestCode))
	mux.Handle("POST /api/login", s.api(s.login))
	private := func(pattern string, f func(http.ResponseWriter, *http.Request) error) {
		mux.Handle(pattern, s.api(func(w http.ResponseWriter, r *http.Request) error {
			if !s.signedIn(w, r) {
				return failure(http.StatusUnauthorized, "Sign in first")
			}
			return f(w, r)
		}))
	}
	private("POST /api/logout", s.logout)
	private("GET /api/bootstrap", s.bootstrap)
	private("GET /api/occurrences", s.occurrences)
	private("GET /api/event", s.getEvent)
	private("POST /api/event", s.createEvent)
	private("POST /api/event/change", s.changeEvent)
	private("POST /api/undo", s.undoLast)
	private("POST /api/quickadd", s.quickAdd)
	private("GET /api/search", s.search)
	private("PUT /api/settings", s.putSettings)
	private("POST /api/calendars", s.setCalendar)
	private("POST /api/accounts", s.addAccount)
	private("DELETE /api/accounts", s.removeAccount)
	private("POST /api/sync", func(http.ResponseWriter, *http.Request) error { s.sync.SyncNow(); return nil })
	private("GET /api/storage", s.getStorage)
	private("PUT /api/storage", s.putStorage)
	private("POST /api/storage/test", s.testStorage)
	private("POST /api/images", s.uploadImages)
	private("GET /api/stream", s.stream)
	private("POST /api/push/subscribe", s.pushSubscribe)
	private("POST /api/push/unsubscribe", s.pushUnsubscribe)
	private("POST /api/push/test", s.pushTest)
	private("POST /api/alerts/snooze", s.snooze)

	s.handler = s.headers(http.NewCrossOriginProtection().Handler(mux))
	return s, nil
}

// Run starts syncing and reminders; it returns when ctx ends.
func (s *Server) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { s.sync.Run(ctx) })
	wg.Go(func() { s.alerts.Run(ctx) })
	wg.Wait()
	s.hub.close(true)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }

func (s *Server) headers(next http.Handler) http.Handler {
	img := "https: data: blob:"
	if !s.secure {
		img += " http:"
	}
	csp := "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' " + img + "; connect-src 'self'; manifest-src 'self'; " +
		"worker-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Content-Type-Options", "nosniff")
		if s.secure {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// ---------- JSON helpers ----------

// apiError is a message meant for the user.
type apiError struct {
	code int
	msg  string
}

func (e *apiError) Error() string { return e.msg }

func failure(code int, format string, args ...any) error {
	return &apiError{code, fmt.Sprintf(format, args...)}
}

func (s *Server) api(f func(http.ResponseWriter, *http.Request) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		err := f(w, r)
		if err == nil {
			return // nothing written = 200 without a body
		}
		var ae *apiError
		if !errors.As(err, &ae) {
			slog.Error("request failed", "path", r.URL.Path, "error", err)
			ae = &apiError{http.StatusInternalServerError, "Something went wrong on the server"}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(ae.code)
		json.NewEncoder(w).Encode(map[string]string{"error": ae.msg})
	})
}

func reply(w http.ResponseWriter, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
	return nil
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		return failure(http.StatusBadRequest, "Invalid request")
	}
	return nil
}

// ---------- live updates ----------

type event struct {
	name string
	data []byte
}

type hub struct {
	mu     sync.Mutex
	tabs   map[chan event]bool
	closed bool
}

func (h *hub) send(name string, v any) {
	b, _ := json.Marshal(v)
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.tabs {
		select {
		case c <- event{name, b}:
		default: // a tab that can't keep up reconnects and reloads
			delete(h.tabs, c)
			close(c)
		}
	}
}

func (h *hub) join() chan event {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := make(chan event, 32)
	if h.closed {
		close(c)
	} else {
		h.tabs[c] = true
	}
	return c
}

func (h *hub) leave(c chan event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tabs[c] {
		delete(h.tabs, c)
		close(c)
	}
}

// close disconnects every tab; with forever, new ones are refused too.
func (h *hub) close(forever bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = forever
	for c := range h.tabs {
		delete(h.tabs, c)
		close(c)
	}
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) error {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	c := s.hub.join()
	defer s.hub.leave(c)
	b, _ := json.Marshal(s.sync.Status())
	fmt.Fprintf(w, "retry: 3000\nevent: status\ndata: %s\n\n", b)
	beat := time.NewTicker(25 * time.Second)
	defer beat.Stop()
	for {
		if rc.Flush() != nil {
			return nil
		}
		select {
		case <-r.Context().Done():
			return nil
		case <-beat.C:
			fmt.Fprint(w, ": still here\n\n")
		case e, ok := <-c:
			if !ok {
				return nil
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.name, e.data)
		}
	}
}

// ---------- static files ----------

func staticFiles(dir fs.FS) (http.Handler, error) {
	type file struct {
		body        []byte
		etag, ctype string
	}
	files := map[string]file{}
	err := fs.WalkDir(dir, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".go") {
			return err
		}
		b, err := fs.ReadFile(dir, p)
		if err != nil {
			return err
		}
		h := sha256.Sum256(b)
		ct := map[string]string{".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".webmanifest": "application/manifest+json",
			".html": "text/html; charset=utf-8", ".svg": "image/svg+xml", ".png": "image/png"}[path.Ext(p)]
		if ct == "" {
			ct = mime.TypeByExtension(path.Ext(p))
		}
		files["/"+p] = file{b, `"` + hex.EncodeToString(h[:12]) + `"`, ct}
		return nil
	})
	if err != nil {
		return nil, err
	}
	files["/"] = files["/index.html"]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("ETag", f.etag)
		h.Set("Cache-Control", "no-cache") // always ask, usually answered with 304
		if r.Header.Get("If-None-Match") == f.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		h.Set("Content-Type", f.ctype)
		h.Set("Content-Length", fmt.Sprint(len(f.body)))
		w.Write(f.body)
	}), nil
}
