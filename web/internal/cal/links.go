package cal

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Meeting is a Zoom, Google Meet or Teams link.
type Meeting struct {
	Kind string `json:"kind"`
	URL  string `json:"url"`
}

// MapsLink is a Google Maps link and what its URL reveals.
type MapsLink struct {
	URL   string
	Place string
	Geo   *Geo
}

var meetingRes = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"Zoom", regexp.MustCompile(`https://(?:[a-z0-9-]+\.)?zoom\.us/(?:j|my|w|s)/[A-Za-z0-9._?=&%/-]+`)},
	{"Google Meet", regexp.MustCompile(`https://meet\.google\.com/[a-z]{3}-[a-z]{4}-[a-z]{3}(?:\?[A-Za-z0-9=&%._-]*)?`)},
	{"Microsoft Teams", regexp.MustCompile(`https://teams\.(?:microsoft|live)\.com/(?:l/meetup-join|meet)/[^\s<>]+`)},
}

var mapsRe = regexp.MustCompile(`https://(?:(?:www\.)?google\.[a-z.]+/maps[^\s<>]*|maps\.google\.[a-z.]+/[^\s<>]*|maps\.app\.goo\.gl/[A-Za-z0-9]+|goo\.gl/maps/[A-Za-z0-9]+)`)

func trimURL(u string) string { return strings.TrimRight(u, `.,)]>"'`) }

// FindMeeting returns the first meeting link in text, or nil.
func FindMeeting(text string) *Meeting {
	var best *Meeting
	pos := len(text)
	for _, m := range meetingRes {
		if loc := m.re.FindStringIndex(text); loc != nil && loc[0] < pos {
			pos, best = loc[0], &Meeting{m.kind, trimURL(text[loc[0]:loc[1]])}
		}
	}
	return best
}

// FindMaps returns the first Google Maps link in text, or nil.
func FindMaps(text string) *MapsLink {
	if m := mapsRe.FindString(text); m != "" {
		return parseMapsURL(trimURL(m))
	}
	return nil
}

func unescapeQuery(s string) string {
	if d, err := url.QueryUnescape(s); err == nil {
		return d
	}
	return s
}

func cutAny(s, chars string) string {
	if i := strings.IndexAny(s, chars); i >= 0 {
		return s[:i]
	}
	return s
}

func parseMapsURL(u string) *MapsLink {
	m := &MapsLink{URL: u, Geo: mapsGeo(u)}
	if _, rest, ok := strings.Cut(u, "/place/"); ok {
		m.Place = strings.TrimSpace(unescapeQuery(cutAny(rest, "/?@")))
	}
	if m.Place == "" {
		eachQuery(u, func(k, v string) bool {
			// q=lat,lng is coordinates, not a name.
			if (k == "q" || k == "query") && v != "" && parsePair(v) == nil {
				m.Place = v
				return true
			}
			return false
		})
	}
	return m
}

func eachQuery(u string, f func(k, v string) bool) {
	_, q, _ := strings.Cut(u, "?")
	for _, kv := range strings.Split(cutAny(q, "?#"), "&") {
		if k, v, ok := strings.Cut(kv, "="); ok && f(k, unescapeQuery(v)) {
			return
		}
	}
}

func mapsGeo(u string) *Geo {
	// Precise pin: !3d<lat>!4d<lng>
	_, a, ok1 := strings.Cut(u, "!3d")
	_, b, ok2 := strings.Cut(u, "!4d")
	if ok1 && ok2 {
		if g := parsePair(cutAny(a, "!") + "," + cutAny(b, "!?/")); g != nil {
			return g
		}
	}
	if _, tail, ok := strings.Cut(u, "@"); ok {
		if p := strings.SplitN(tail, ",", 3); len(p) >= 2 {
			return parsePair(p[0] + "," + cutAny(p[1], "/?"))
		}
		return nil
	}
	var g *Geo
	eachQuery(u, func(k, v string) bool {
		if k == "q" || k == "query" || k == "ll" {
			g = parsePair(v)
		}
		return g != nil
	})
	return g
}

func parsePair(s string) *Geo {
	a, b, ok := strings.Cut(s, ",")
	if !ok {
		return nil
	}
	lat, err1 := strconv.ParseFloat(strings.TrimSpace(a), 64)
	lng, err2 := strconv.ParseFloat(strings.TrimSpace(b), 64)
	if err1 != nil || err2 != nil || !(lat >= -90 && lat <= 90) || !(lng >= -180 && lng <= 180) {
		return nil
	}
	return &Geo{lat, lng}
}

// MapsSearchURL opens Google Maps for a free-text place or coordinates.
func MapsSearchURL(location string, geo *Geo) string {
	q := location
	if geo != nil {
		q = strconv.FormatFloat(geo.Lat, 'f', -1, 64) + "," + strconv.FormatFloat(geo.Lng, 'f', -1, 64)
	}
	return "https://www.google.com/maps/search/?api=1&query=" + url.QueryEscape(q)
}

// Links scans the fields of an event where links usually live.
func (e *Event) Links() (*Meeting, *MapsLink) {
	hay := e.Location + "\n" + e.URL + "\n" + e.Description
	for _, n := range []string{"X-GOOGLE-CONFERENCE", "CONFERENCE"} {
		for _, p := range e.Component.PropsNamed(n) {
			hay += "\n" + p.Value
		}
	}
	return FindMeeting(hay), FindMaps(hay)
}
