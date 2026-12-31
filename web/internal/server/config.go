package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sionirvine/calen/web/internal/agenda"
	"github.com/sionirvine/calen/web/internal/dav"
	"github.com/sionirvine/calen/web/internal/images"
	"github.com/sionirvine/calen/web/internal/store"
)

func parseInt(s string) (int64, error) { return strconv.ParseInt(s, 10, 64) }

func (s *Server) bootstrap(w http.ResponseWriter, r *http.Request) error {
	s.zone(r)
	accounts, err := s.st.Accounts()
	if err != nil {
		return err
	}
	cals := []store.Calendar{}
	for _, c := range s.book.Calendars() {
		c.Color = agenda.Color(c.Color)
		cals = append(cals, c)
	}
	return reply(w, map[string]any{"accounts": accounts, "calendars": cals, "settings": agenda.LoadPrefs(s.st), "status": s.sync.Status(),
		"imageHost": s.storage().Host, "version": s.version})
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) error {
	p := agenda.LoadPrefs(s.st)
	// Only the keys that are sent change, so two tabs don't undo each other.
	if err := readJSON(w, r, &p); err != nil {
		return err
	}
	if err := p.Save(s.st); err != nil {
		return err
	}
	s.hub.send("settings", p)
	return reply(w, p)
}

func (s *Server) setCalendar(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		ID      string
		Visible bool
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	if err := s.st.SetVisible(in.ID, in.Visible); err != nil {
		return err
	}
	s.book.Invalidate()
	s.hub.send("data", nil)
	return nil
}

// ---------- CalDAV accounts ----------

func (s *Server) addAccount(w http.ResponseWriter, r *http.Request) error {
	var in struct{ URL, Username, Password string }
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	base, err := dav.NormalizeURL(in.URL)
	if err != nil {
		return failure(400, "%s", sentence(err))
	}
	in.Username = strings.TrimSpace(in.Username)
	if in.Username == "" || in.Password == "" {
		return failure(400, "Enter the username and password")
	}
	c, err := dav.NewClient(base, in.Username, in.Password)
	if err != nil {
		return failure(400, "%s", sentence(err))
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	found, err := c.Discover(ctx)
	if err != nil {
		return failure(400, "%s", sentence(err))
	}
	if len(found) == 0 {
		return failure(400, "Signed in, but there are no calendars there")
	}
	accounts, err := s.st.Accounts()
	if err != nil {
		return err
	}
	known := false
	for _, a := range accounts {
		if a.URL == base && a.Username == in.Username {
			known = true
			if err := s.st.SetPassword(a.ID, in.Password); err != nil {
				return err
			}
		}
	}
	if !known {
		u, _ := url.Parse(base)
		if _, err := s.st.AddAccount(u.Hostname(), base, in.Username, in.Password); err != nil {
			return err
		}
	}
	s.sync.SyncNow()
	s.hub.send("data", nil)
	return reply(w, map[string]int{"calendars": len(found)})
}

func (s *Server) removeAccount(w http.ResponseWriter, r *http.Request) error {
	id, err := parseInt(r.FormValue("id"))
	if err != nil {
		return failure(400, "Invalid account")
	}
	if err := s.st.RemoveAccount(id); err != nil {
		return err
	}
	s.book.Invalidate()
	s.sync.SyncNow()
	s.hub.send("data", nil)
	return nil
}

func sentence(err error) string {
	m := err.Error()
	if m == "" {
		return m
	}
	return strings.ToUpper(m[:1]) + m[1:]
}

// ---------- image storage ----------

const (
	storageKey = "images"
	maxUpload  = 90 << 20 // Cloudflare Tunnel refuses requests over 100 MB
)

func secretName(h images.Host) string { return "images:" + string(h) }

func (s *Server) storage() images.Config {
	c := images.Config{Host: images.Off, Public: true}
	s.st.Setting(storageKey, &c)
	return c
}

func (s *Server) getStorage(w http.ResponseWriter, _ *http.Request) error {
	keys := map[string]bool{}
	for _, h := range []images.Host{images.Felix, images.ImgBB, images.S3} {
		k, _ := s.st.Secret(secretName(h))
		keys[string(h)] = k != ""
	}
	return reply(w, map[string]any{"config": s.storage(), "saved": keys})
}

type storageInput struct {
	Config images.Config `json:"config"`
	Key    string        `json:"key"` // empty = keep the saved one
}

func (s *Server) readStorage(w http.ResponseWriter, r *http.Request) (in storageInput, err error) {
	if err = readJSON(w, r, &in); err != nil {
		return
	}
	switch in.Config.Host {
	case images.Off:
		return
	case images.S3:
		if err := in.Config.S3.Check(); err != nil {
			return in, failure(400, "%s", sentence(err))
		}
	case images.Felix, images.ImgBB:
	default:
		return in, failure(400, "Unknown image host")
	}
	in.Config.Key = strings.TrimSpace(in.Key)
	if in.Config.Key == "" {
		if in.Config.Key, err = s.st.Secret(secretName(in.Config.Host)); err != nil {
			return in, failure(400, "%s", sentence(err))
		}
		// A saved S3 secret may only go to the server it was entered for.
		if old := s.storage().S3; in.Config.Host == images.S3 && in.Config.Key != "" && old.Endpoint != in.Config.S3.Endpoint {
			return in, failure(400, "Enter the secret key again for the new endpoint")
		}
	}
	if in.Config.Key == "" {
		return in, failure(400, "Enter the key")
	}
	return in, nil
}

func (s *Server) putStorage(w http.ResponseWriter, r *http.Request) error {
	in, err := s.readStorage(w, r)
	if err != nil {
		return err
	}
	if in.Config.Host == images.Off {
		c := s.storage() // keep the rest for when it's turned on again
		c.Host = images.Off
		in.Config = c
	} else if err := s.st.SetSecret(secretName(in.Config.Host), in.Config.Key); err != nil {
		return err
	}
	if err := s.st.SetSetting(storageKey, in.Config); err != nil {
		return err
	}
	s.hub.send("data", nil)
	return nil
}

func (s *Server) testStorage(w http.ResponseWriter, r *http.Request) error {
	in, err := s.readStorage(w, r)
	if err != nil {
		return err
	}
	if in.Config.Host != images.S3 {
		return failure(400, "Only S3 storage can be tested without posting an image")
	}
	link, err := in.Config.S3.Test(r.Context(), in.Config.Key)
	if err != nil {
		return failure(400, "%s", sentence(err))
	}
	return reply(w, map[string]string{"url": link})
}

func (s *Server) uploadImages(w http.ResponseWriter, r *http.Request) error {
	cfg := s.storage()
	if cfg.Host == images.Off || cfg.Host == "" {
		return failure(400, "Choose where to store images first")
	}
	tooBig := failure(http.StatusRequestEntityTooLarge, "That's more than 90 MB at once. Add fewer images at a time")
	if r.ContentLength > maxUpload+1<<20 {
		return tooBig
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload+1<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return tooBig
		}
		return failure(400, "The upload was interrupted")
	}
	defer r.MultipartForm.RemoveAll()
	var files []images.File
	for _, h := range r.MultipartForm.File["file"] {
		f, err := h.Open()
		if err != nil {
			return err
		}
		defer f.Close()
		img, err := images.Open(h.Filename, h.Size, f)
		if err != nil {
			return failure(400, "%s", sentence(err))
		}
		files = append(files, img)
	}
	var err error
	if cfg.Key, err = s.st.Secret(secretName(cfg.Host)); err != nil {
		return failure(400, "%s", sentence(err))
	}
	urls, err := images.Upload(r.Context(), cfg, files, strings.TrimSpace(r.FormValue("title")))
	if err != nil && len(urls) == 0 {
		return failure(http.StatusBadGateway, "%s", sentence(err))
	}
	out := map[string]any{"urls": urls}
	if err != nil {
		out["error"] = fmt.Sprintf("%d of %d images uploaded. %s", len(urls), len(files), sentence(err))
	}
	return reply(w, out)
}

// ---------- push ----------

func (s *Server) pushSubscribe(w http.ResponseWriter, r *http.Request) error {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		return failure(400, "Invalid request")
	}
	if len(b) == 0 { // first step: which key to subscribe with
		k, err := s.alerts.PublicKey()
		if err != nil {
			return failure(500, "%s", sentence(err))
		}
		return reply(w, map[string]string{"key": k})
	}
	if err := s.alerts.Subscribe(b); err != nil {
		return failure(400, "%s", sentence(err))
	}
	return nil
}

func (s *Server) pushUnsubscribe(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Endpoint string }
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	return s.st.RemovePushSub(in.Endpoint)
}

func (s *Server) pushTest(w http.ResponseWriter, r *http.Request) error {
	n, err := s.alerts.Test(r.Context())
	if n == 0 {
		if err != nil {
			return failure(http.StatusBadGateway, "%s", sentence(err))
		}
		return failure(400, "No device has alerts turned on")
	}
	return reply(w, map[string]int{"devices": n})
}

func (s *Server) snooze(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Key string }
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	return s.alerts.Snooze(in.Key)
}
