package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

// ---------- password hash ----------

const (
	argonTime, argonMemory, argonThreads = 3, 64 * 1024, 2
	MinPassword                          = 10
)

// HashPassword returns an argon2id hash in the usual $argon2id$… form.
func HashPassword(password string) (string, error) {
	if len([]rune(password)) < MinPassword {
		return "", fmt.Errorf("the password needs at least %d characters", MinPassword)
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	k := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, 32)
	b := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads, b.EncodeToString(salt), b.EncodeToString(k)), nil
}

type passwordHash struct {
	time, memory uint32
	threads      uint8
	salt, key    []byte
}

func parseHash(s string) (h passwordHash, err error) {
	p := strings.Split(strings.TrimSpace(s), "$")
	bad := errors.New("the password file doesn't hold a hash made by \"calen-web hash-password\"")
	if len(p) != 6 || p[1] != "argon2id" || p[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return h, bad
	}
	if _, err := fmt.Sscanf(p[3], "m=%d,t=%d,p=%d", &h.memory, &h.time, &h.threads); err != nil || h.time < 1 || h.threads < 1 || h.memory > 1<<21 {
		return h, bad
	}
	var err1, err2 error
	h.salt, err1 = base64.RawStdEncoding.DecodeString(p[4])
	h.key, err2 = base64.RawStdEncoding.DecodeString(p[5])
	if err1 != nil || err2 != nil || len(h.key) < 16 || len(h.salt) < 8 {
		return h, bad
	}
	return h, nil
}

func (h passwordHash) matches(password string) bool {
	k := argon2.IDKey([]byte(password), h.salt, h.time, h.memory, h.threads, uint32(len(h.key)))
	return subtle.ConstantTimeCompare(k, h.key) == 1
}

// ---------- login attempts ----------

const (
	maxFailures   = 5
	failureWindow = 10 * time.Minute
)

type limiter struct {
	mu    sync.Mutex
	fails map[string][]time.Time
}

// wait is how long addr has to wait before it may try again.
func (l *limiter) wait(addr string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	keep := l.fails[addr][:0]
	for _, t := range l.fails[addr] {
		if now.Sub(t) < failureWindow {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(l.fails, addr)
		return 0
	}
	l.fails[addr] = keep
	if len(keep) < maxFailures {
		return 0
	}
	return failureWindow - now.Sub(keep[len(keep)-maxFailures])
}

func (l *limiter) fail(addr string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.fails) > 10_000 { // drop old entries rather than grow forever
		for a, f := range l.fails {
			if now.Sub(f[len(f)-1]) >= failureWindow {
				delete(l.fails, a)
			}
		}
	}
	l.fails[addr] = append(l.fails[addr], now)
}

func (l *limiter) reset(addr string) { l.mu.Lock(); delete(l.fails, addr); l.mu.Unlock() }

// clientAddr is the visitor's address. X-Forwarded-For is believed only when
// the connection itself comes from this machine or a private network, i.e. from
// the reverse proxy, and then only its last entry, which that proxy added.
func clientAddr(r *http.Request) string {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	a := ap.Addr().Unmap()
	if a.IsLoopback() || a.IsPrivate() {
		h := r.Header.Values("X-Forwarded-For")
		if len(h) > 0 {
			last := h[len(h)-1]
			last = strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:])
			if x, err := netip.ParseAddr(last); err == nil {
				a = x.Unmap()
			}
		}
	}
	if a.Is6() { // one household usually has a whole /64
		if p, err := a.Prefix(64); err == nil {
			return p.String()
		}
	}
	return a.String()
}

// ---------- sessions ----------

const sessionAge = 90 * 24 * time.Hour

func (s *Server) cookieName() string {
	if s.secure {
		return "__Host-calen"
	}
	return "calen"
}

func (s *Server) setCookie(w http.ResponseWriter, value string, age time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(), Value: value, Path: "/", MaxAge: int(age / time.Second), HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode})
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (s *Server) newSession(w http.ResponseWriter) error {
	token := rand.Text() + rand.Text()
	if err := s.st.AddSession(tokenHash(token), time.Now().Add(sessionAge)); err != nil {
		return err
	}
	s.setCookie(w, token, sessionAge)
	return nil
}

// signedIn checks the session cookie and extends it about once a day.
func (s *Server) signedIn(w http.ResponseWriter, r *http.Request) bool {
	c, err := r.Cookie(s.cookieName())
	if err != nil || c.Value == "" {
		return false
	}
	h := tokenHash(c.Value)
	exp := s.st.SessionExpiry(h)
	if exp.IsZero() {
		return false
	}
	if time.Until(exp) < sessionAge-24*time.Hour {
		if s.st.AddSession(h, time.Now().Add(sessionAge)) == nil {
			s.setCookie(w, c.Value, sessionAge)
		}
	}
	return true
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Password string }
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	addr := clientAddr(r)
	// One check at a time: each needs 64 MB, and it slows down guessing.
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	if d := s.limit.wait(addr, time.Now()); d > 0 {
		w.Header().Set("Retry-After", fmt.Sprint(int(d.Seconds())+1))
		return failure(http.StatusTooManyRequests, "Too many attempts. Try again in %d min", int(d.Minutes())+1)
	}
	if len(in.Password) > 1000 || !s.password.matches(in.Password) {
		s.limit.fail(addr, time.Now())
		return failure(http.StatusUnauthorized, "Wrong password")
	}
	s.limit.reset(addr)
	return s.newSession(w)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Everywhere bool }
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	s.setCookie(w, "", -time.Second)
	if in.Everywhere {
		err := s.st.DeleteAllSessions()
		s.hub.close(false) // reconnecting asks for the password
		return err
	}
	if c, err := r.Cookie(s.cookieName()); err == nil {
		return s.st.DeleteSession(tokenHash(c.Value))
	}
	return nil
}
