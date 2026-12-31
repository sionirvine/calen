// Package dav is a minimal CalDAV client (RFC 4791 + RFC 6578) and the
// offline-first sync engine. Port of crates/calen-sync.
package dav

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	ErrAuth         = errors.New("the server rejected the username or password")
	ErrConflict     = errors.New("the event changed on the server")
	ErrNotFound     = errors.New("not found on the server")
	errTokenExpired = errors.New("sync token expired")
)

// OfflineError means the server couldn't be reached.
type OfflineError struct{ Err error }

func (e *OfflineError) Error() string { return "can't reach the server (" + e.Err.Error() + ")" }
func (e *OfflineError) Unwrap() error { return e.Err }

// HTTPError is an unexpected status.
type HTTPError struct {
	Code int
	Body string
}

func (e *HTTPError) Error() string {
	s := fmt.Sprintf("server error: %d %s", e.Code, http.StatusText(e.Code))
	if e.Body != "" {
		s += " " + e.Body
	}
	return s
}

type RemoteCalendar struct {
	Href, Name, Color string
	ReadOnly          bool
}

type item struct{ href, etag, ics string }

type changes struct {
	changed []item
	deleted []string
	token   string
}

type Client struct {
	http       *http.Client
	base       *url.URL
	user, pass string
}

// NormalizeURL adds https:// and a trailing slash.
func NormalizeURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		s = "https://" + s
	}
	if !strings.HasSuffix(s, "/") {
		s += "/"
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", errors.New("that server address isn't valid")
	}
	return s, nil
}

func NewClient(base, user, pass string) (*Client, error) {
	s, err := NormalizeURL(base)
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(s)
	return &Client{
		http: &http.Client{
			Timeout: 60 * time.Second,
			// Go turns a redirected PROPFIND into a GET, so follow them here.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		base: u, user: user, pass: pass,
	}, nil
}

func (c *Client) url(href string) (*url.URL, error) { return c.base.Parse(href) }

// path is an href's decoded path, to compare hrefs that are escaped differently.
func (c *Client) path(href string) string {
	u, err := c.url(href)
	if err != nil {
		return href
	}
	return u.Path
}

// href shortens u to a path when it's on the account's own server.
func (c *Client) href(u *url.URL) string {
	if u.Host == c.base.Host && u.Scheme == c.base.Scheme {
		return u.EscapedPath()
	}
	return u.String()
}

// sameSite says if the password may follow a redirect from a to b.
func sameSite(a, b *url.URL) bool {
	if a.Host == b.Host {
		return a.Scheme == b.Scheme || b.Scheme == "https"
	}
	tail := func(h string) string {
		p := strings.Split(h, ".")
		return strings.Join(p[max(0, len(p)-2):], ".")
	}
	return b.Scheme == "https" && tail(a.Hostname()) == tail(b.Hostname())
}

const maxReply = 256 << 20

func (c *Client) send(ctx context.Context, method string, u *url.URL, body string, headers map[string]string) (*http.Response, error) {
	for range 6 {
		req, err := http.NewRequestWithContext(ctx, method, u.String(), strings.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.SetBasicAuth(c.user, c.pass)
		req.Header.Set("User-Agent", "Calen-Web")
		if method == "PUT" {
			req.Header.Set("Content-Type", "text/calendar; charset=utf-8")
		} else if body != "" {
			req.Header.Set("Content-Type", "application/xml; charset=utf-8")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err // leave the address out of the message
			}
			return nil, &OfflineError{err}
		}
		switch code := resp.StatusCode; {
		case code == 301 || code == 302 || code == 307 || code == 308:
			resp.Body.Close()
			next, err := u.Parse(resp.Header.Get("Location"))
			if err != nil || !sameSite(u, next) {
				return nil, fmt.Errorf("the server redirects to another site (%s); use that address instead", next)
			}
			u = next
			continue
		case code == 401:
			resp.Body.Close()
			return nil, ErrAuth
		case code == 412:
			resp.Body.Close()
			return nil, ErrConflict
		case code == 404 || code == 410:
			resp.Body.Close()
			return nil, ErrNotFound
		case code == 502 || code == 503 || code == 504:
			resp.Body.Close()
			return nil, &OfflineError{&HTTPError{Code: code}}
		}
		resp.Request.URL = u
		return resp, nil
	}
	return nil, errors.New("the server redirects in a loop")
}

func (c *Client) xml(ctx context.Context, method, href, depth, body string) (*node, *url.URL, error) {
	u, err := c.url(href)
	if err != nil {
		return nil, nil, err
	}
	resp, err := c.send(ctx, method, u, body, map[string]string{"Depth": depth})
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	if err != nil {
		return nil, nil, &OfflineError{err}
	}
	if resp.StatusCode/100 != 2 {
		if bytes.Contains(data, []byte("valid-sync-token")) {
			return nil, nil, errTokenExpired
		}
		return nil, nil, &HTTPError{Code: resp.StatusCode}
	}
	n, err := parseXML(bytes.NewReader(data))
	if err != nil {
		return nil, nil, fmt.Errorf("couldn't understand the server's reply: %w", err)
	}
	return n, resp.Request.URL, nil
}

const ns = `xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:cs="http://calendarserver.org/ns/" xmlns:ic="http://apple.com/ns/ical/"`

func (c *Client) propfind(ctx context.Context, href, depth, props string) ([]*node, *url.URL, error) {
	root, u, err := c.xml(ctx, "PROPFIND", href, depth, `<?xml version="1.0" encoding="utf-8"?><d:propfind `+ns+`><d:prop>`+props+`</d:prop></d:propfind>`)
	if err != nil {
		return nil, nil, err
	}
	return root.all("response"), u, nil
}

// Discover follows principal → calendar-home-set → calendars.
func (c *Client) Discover(ctx context.Context) ([]RemoteCalendar, error) {
	// hrefIn finds <prop><href>…</href></prop> and resolves it against its page.
	hrefIn := func(rs []*node, u *url.URL, prop string) *url.URL {
		for _, r := range rs {
			if h := r.find(prop).textOf("href"); h != "" {
				if x, err := u.Parse(h); err == nil {
					return x
				}
			}
		}
		return nil
	}
	var principal *url.URL
	lastErr := errors.New("no CalDAV service found at that address")
	for _, p := range []string{c.base.String(), "/.well-known/caldav", "/remote.php/dav/"} {
		rs, u, err := c.propfind(ctx, p, "0", "<d:current-user-principal/>")
		var off *OfflineError
		if errors.Is(err, ErrAuth) || errors.As(err, &off) {
			return nil, err
		}
		if err == nil {
			if principal = hrefIn(rs, u, "current-user-principal"); principal != nil {
				break
			}
		}
	}
	if principal == nil {
		return nil, lastErr
	}
	rs, u, err := c.propfind(ctx, principal.String(), "0", "<c:calendar-home-set/>")
	if err != nil {
		return nil, err
	}
	home := hrefIn(rs, u, "calendar-home-set")
	if home == nil {
		return nil, errors.New("the server doesn't say where its calendars are")
	}
	rs, u, err = c.propfind(ctx, home.String(), "1",
		"<d:resourcetype/><d:displayname/><ic:calendar-color/><c:supported-calendar-component-set/><d:current-user-privilege-set/>")
	if err != nil {
		return nil, err
	}
	out := []RemoteCalendar{}
	for _, r := range rs {
		ok := r.ok()
		rt := ok.find("resourcetype")
		if rt.child("calendar") == nil || rt.child("subscribed") != nil {
			continue
		}
		if comps := ok.find("supported-calendar-component-set").all("comp"); len(comps) > 0 {
			events := false
			for _, x := range comps {
				events = events || strings.EqualFold(x.attrs["name"], "VEVENT")
			}
			if !events {
				continue
			}
		}
		h, err := u.Parse(r.textOf("href"))
		if err != nil {
			continue
		}
		cal := RemoteCalendar{Href: c.href(h), Name: ok.textOf("displayname"), Color: ok.textOf("calendar-color")}
		if cal.Name == "" {
			p := strings.Split(strings.Trim(h.Path, "/"), "/")
			cal.Name = p[len(p)-1]
		}
		if p := ok.find("current-user-privilege-set"); p != nil {
			cal.ReadOnly = p.find("write") == nil && p.find("write-content") == nil && p.find("all") == nil
		}
		out = append(out, cal)
	}
	return out, nil
}

// syncCollection lists changes since token ("" = everything).
func (c *Client) syncCollection(ctx context.Context, cal, token string) (*changes, error) {
	out := &changes{token: token}
	self := c.path(cal)
	for range 1000 {
		root, _, err := c.xml(ctx, "REPORT", cal, "1", `<?xml version="1.0" encoding="utf-8"?><d:sync-collection xmlns:d="DAV:"><d:sync-token>`+
			esc(out.token)+`</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop></d:sync-collection>`)
		if err != nil {
			return nil, err
		}
		prev, more := out.token, false
		if ms := root.child("multistatus"); ms != nil {
			out.token = ""
			if t := ms.child("sync-token"); t != nil {
				out.token = strings.TrimSpace(t.text)
			}
		} else {
			return nil, errors.New("couldn't understand the server's reply to a sync request")
		}
		for _, r := range root.all("response") {
			href, status := r.textOf("href"), ""
			if s := r.child("status"); s != nil {
				status = s.text
			}
			switch {
			case href == "":
			case c.path(href) == self:
				more = more || strings.Contains(status, " 507") // truncated: ask again
			case strings.Contains(status, " 404"):
				out.deleted = append(out.deleted, href)
			case strings.HasSuffix(href, ".ics") || r.find("getetag") != nil:
				out.changed = append(out.changed, item{href: href, etag: r.textOf("getetag")})
			}
		}
		if !more || out.token == "" || out.token == prev {
			return out, nil
		}
	}
	return nil, errors.New("the server keeps sending partial results")
}

// listETags is the fallback for servers without sync-collection.
func (c *Client) listETags(ctx context.Context, cal string) ([]item, error) {
	rs, _, err := c.propfind(ctx, cal, "1", "<d:getetag/><d:resourcetype/>")
	if err != nil {
		return nil, err
	}
	var out []item
	self := c.path(cal)
	for _, r := range rs {
		if h := r.textOf("href"); h != "" && c.path(h) != self && r.find("collection") == nil {
			out = append(out, item{href: h, etag: r.textOf("getetag")})
		}
	}
	return out, nil
}

func (c *Client) multiget(ctx context.Context, cal string, hrefs []string) ([]item, error) {
	var out []item
	for len(hrefs) > 0 {
		n := min(100, len(hrefs))
		var list strings.Builder
		for _, h := range hrefs[:n] {
			list.WriteString("<d:href>" + esc(h) + "</d:href>")
		}
		hrefs = hrefs[n:]
		root, _, err := c.xml(ctx, "REPORT", cal, "1",
			`<?xml version="1.0" encoding="utf-8"?><c:calendar-multiget `+ns+`><d:prop><d:getetag/><c:calendar-data/></d:prop>`+list.String()+`</c:calendar-multiget>`)
		if err != nil {
			return nil, err
		}
		for _, r := range root.all("response") {
			if data := r.find("calendar-data"); data != nil && strings.TrimSpace(data.text) != "" {
				out = append(out, item{r.textOf("href"), r.textOf("getetag"), strings.TrimSpace(data.text) + "\r\n"})
			}
		}
	}
	return out, nil
}

func statusErr(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	return &HTTPError{resp.StatusCode, strings.TrimSpace(string(b))}
}

// put uploads an object; etag "" means it must not exist yet. Returns the new
// ETag, or "" if the server doesn't say.
func (c *Client) put(ctx context.Context, href, ics, etag string) (string, error) {
	u, err := c.url(href)
	if err != nil {
		return "", err
	}
	h := map[string]string{"If-None-Match": "*"}
	if etag != "" {
		h = map[string]string{"If-Match": etag}
	}
	resp, err := c.send(ctx, "PUT", u, ics, h)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", statusErr(resp)
	}
	return resp.Header.Get("ETag"), nil
}

func (c *Client) delete(ctx context.Context, href, etag string) error {
	u, err := c.url(href)
	if err != nil {
		return err
	}
	h := map[string]string{}
	if etag != "" {
		h["If-Match"] = etag
	}
	resp, err := c.send(ctx, "DELETE", u, "", h)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return statusErr(resp)
	}
	return nil
}
