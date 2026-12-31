package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/mail"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Signing in: the visitor enters an email address. If it is on the list, a
// 7-digit code is mailed to it. The code works once, for a few minutes, and
// only in the browser that asked for it. The replies are the same for addresses
// that aren't on the list, so nobody can find out which ones are.

const (
	codeDigits    = 7
	codeAge       = 10 * time.Minute
	codeTries     = 3
	maxChallenges = 5000
)

// ParseEmails reads a list of addresses separated by commas or spaces.
func ParseEmails(list string) ([]string, error) {
	var out []string
	for _, e := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\r' || r == '\t' }) {
		n := normalEmail(e)
		if n == "" {
			return nil, fmt.Errorf("%q isn't an email address", e)
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, errors.New("no email address may sign in")
	}
	return out, nil
}

// normalEmail returns the address in lower case, or "" if it isn't one.
func normalEmail(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if a, err := mail.ParseAddress(s); err != nil || a.Address != s || len(s) > 254 {
		return ""
	}
	return s
}

// ---------- limits ----------

// limiter counts events per key, such as an address, in a sliding window.
type limiter struct {
	max    int
	window time.Duration
	mu     sync.Mutex
	seen   map[string][]time.Time
}

func newLimiter(max int, window time.Duration) *limiter {
	return &limiter{max: max, window: window, seen: map[string][]time.Time{}}
}

// wait is how long key has to wait before it may try again.
func (l *limiter) wait(key string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	keep := l.seen[key][:0]
	for _, t := range l.seen[key] {
		if now.Sub(t) < l.window {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(l.seen, key)
		return 0
	}
	l.seen[key] = keep
	if len(keep) < l.max {
		return 0
	}
	return l.window - now.Sub(keep[len(keep)-l.max])
}

func (l *limiter) add(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.seen) > 10_000 { // drop old entries rather than grow forever
		for k, f := range l.seen {
			if now.Sub(f[len(f)-1]) >= l.window {
				delete(l.seen, k)
			}
		}
	}
	l.seen[key] = append(l.seen[key], now)
}

func (l *limiter) reset(key string) { l.mu.Lock(); delete(l.seen, key); l.mu.Unlock() }

func tooMany(w http.ResponseWriter, d time.Duration) error {
	w.Header().Set("Retry-After", fmt.Sprint(int(d.Seconds())+1))
	return failure(http.StatusTooManyRequests, "Too many attempts. Try again in %d min", int(d.Minutes())+1)
}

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

// ---------- codes ----------

type challenge struct {
	email   string // as entered
	code    string // empty if the address isn't on the list: no code is right
	expires time.Time
	tries   int
}

type challenges struct {
	mu   sync.Mutex
	open map[string]*challenge // by hash of the browser's cookie
}

func (c *challenges) add(id string, x *challenge, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.open) >= maxChallenges {
		for k, o := range c.open {
			if now.After(o.expires) {
				delete(c.open, k)
			}
		}
		if len(c.open) >= maxChallenges {
			return false
		}
	}
	c.open[id] = x
	return true
}

func (c *challenges) drop(id string) { c.mu.Lock(); delete(c.open, id); c.mu.Unlock() }

// try checks a code. left is how many tries remain; 0 = ask for a new code.
func (c *challenges) try(id, code string, now time.Time) (email string, ok bool, left int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	x := c.open[id]
	if x == nil || now.After(x.expires) {
		delete(c.open, id)
		return "", false, 0
	}
	x.tries++
	ok = x.code != "" && subtle.ConstantTimeCompare([]byte(x.code), []byte(code)) == 1
	if ok || x.tries >= codeTries {
		delete(c.open, id)
	}
	return x.email, ok, codeTries - x.tries
}

func newCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(10_000_000))
	if err != nil {
		panic(err) // never happens: crypto/rand ends the program itself
	}
	return fmt.Sprintf("%0*d", codeDigits, n)
}

func (s *Server) requestCode(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Email string }
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	email := normalEmail(in.Email)
	if email == "" {
		return failure(http.StatusBadRequest, "Enter your email address")
	}
	now, addr := time.Now(), clientAddr(r)
	if d := max(s.asks.wait(addr, now), s.mails.wait(email, now)); d > 0 {
		return tooMany(w, d)
	}
	s.asks.add(addr, now)
	s.mails.add(email, now)

	x := &challenge{email: email, expires: now.Add(codeAge)}
	if s.allowed[email] {
		x.code = newCode()
	}
	if c, err := r.Cookie(s.cookieName() + "-code"); err == nil {
		s.codes.drop(tokenHash(c.Value)) // a new code replaces this browser's old one
	}
	token := rand.Text() + rand.Text()
	if !s.codes.add(tokenHash(token), x, now) {
		return failure(http.StatusServiceUnavailable, "Too many people are signing in. Try again in a few minutes")
	}
	s.setCookie(w, "-code", token, codeAge)
	trouble := s.mailTrouble.Load()
	if x.code != "" {
		// In the background, so that the reply takes as long for any address.
		go s.mailCode(email, x.code)
	}
	return reply(w, map[string]any{"digits": codeDigits, "minutes": int(codeAge.Minutes()), "trouble": trouble})
}

func (s *Server) mailCode(email, code string) {
	body := fmt.Sprintf(`Your sign-in code for Calen is:

%s

It works once, for %d minutes, in the browser where you asked for it.
Enter it only at %s

If you didn't ask for it, ignore this message. Nobody can sign in without the code.
`, code, int(codeAge.Minutes()), s.baseURL)
	err := s.mail(email, code+" is your Calen sign-in code", body)
	s.mailTrouble.Store(err != nil)
	if err != nil {
		slog.Error("a sign-in code couldn't be sent", "error", err)
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Code string }
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	now, addr := time.Now(), clientAddr(r)
	if d := s.wrong.wait(addr, now); d > 0 {
		return tooMany(w, d)
	}
	id := ""
	if c, err := r.Cookie(s.cookieName() + "-code"); err == nil {
		id = tokenHash(c.Value)
	}
	code := strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' || r == '\n' {
			return -1
		}
		return r
	}, in.Code)
	email, ok, left := s.codes.try(id, code, now)
	if !ok {
		s.wrong.add(addr, now)
		if email == "" {
			return failure(http.StatusGone, "That code has expired. Ask for a new one")
		}
		if left <= 0 {
			return failure(http.StatusGone, "Too many wrong codes. Ask for a new one")
		}
		return failure(http.StatusUnauthorized, "That code isn't right")
	}
	s.wrong.reset(addr)
	s.asks.reset(addr)
	s.mails.reset(email)
	s.setCookie(w, "-code", "", -time.Second)
	slog.Info("signed in", "from", addr)
	return s.newSession(w, email)
}

// ---------- sessions ----------

// Browsers keep a cookie for at most 400 days. Every visit starts that anew.
const sessionAge = 400 * 24 * time.Hour

func (s *Server) cookieName() string {
	if s.secure {
		return "__Host-calen"
	}
	return "calen"
}

func (s *Server) setCookie(w http.ResponseWriter, suffix, value string, age time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieName() + suffix, Value: value, Path: "/", MaxAge: int(age / time.Second), HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode})
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (s *Server) newSession(w http.ResponseWriter, email string) error {
	token := rand.Text() + rand.Text()
	if err := s.st.AddSession(tokenHash(token), email, time.Now().Add(sessionAge)); err != nil {
		return err
	}
	s.setCookie(w, "", token, sessionAge)
	return nil
}

// signedIn checks the session cookie and extends it about once a day. Sessions
// of an address that was taken off the list no longer count.
func (s *Server) signedIn(w http.ResponseWriter, r *http.Request) bool {
	c, err := r.Cookie(s.cookieName())
	if err != nil || c.Value == "" {
		return false
	}
	h := tokenHash(c.Value)
	email, exp := s.st.Session(h)
	if exp.IsZero() || !s.allowed[email] {
		return false
	}
	if time.Until(exp) < sessionAge-24*time.Hour {
		if s.st.AddSession(h, email, time.Now().Add(sessionAge)) == nil {
			s.setCookie(w, "", c.Value, sessionAge)
		}
	}
	return true
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Everywhere bool }
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	s.setCookie(w, "", "", -time.Second)
	if in.Everywhere {
		err := errors.Join(s.st.DeleteAllSessions(), s.st.DeleteAllPushSubs())
		s.hub.close(false) // reconnecting asks to sign in
		return err
	}
	if c, err := r.Cookie(s.cookieName()); err == nil {
		return s.st.DeleteSession(tokenHash(c.Value))
	}
	return nil
}
