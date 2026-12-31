// Package alerts sends each event reminder once, as a Web Push notification and
// to open tabs. Port of app/src/notify.rs.
package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/SherClockHolmes/webpush-go"

	"github.com/sionirvine/calen/web/internal/agenda"
	"github.com/sionirvine/calen/web/internal/store"
)

// Notice is what a device shows.
type Notice struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Join  string `json:"join,omitempty"`
}

// alert is a notice before its "In 10 min" is known, so a snoozed one is right too.
type alert struct {
	Key, Title, When, Location, Join string
	Start                            int64
}

func (a alert) notice(now time.Time) Notice {
	body := lead(time.Unix(a.Start, 0).Sub(now)) + " · " + a.When
	if a.Location != "" {
		body += " · " + a.Location
	}
	return Notice{a.Key, a.Title, body, a.Join}
}

func lead(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	switch {
	case m < 0 && m > -60:
		return fmt.Sprintf("Started %d min ago", -m)
	case m < 0:
		return "Started"
	case m == 0:
		return "Starting now"
	case m < 60:
		return fmt.Sprintf("In %d min", m)
	case m == 1440:
		return "In 1 day"
	case m > 1440:
		return fmt.Sprintf("In %d days", m/1440)
	case m%60 == 0:
		return fmt.Sprintf("In %d h", m/60)
	}
	return fmt.Sprintf("In %d h %d min", m/60, m%60)
}

const (
	tick  = 20 * time.Second
	stale = 10 * time.Minute // older alarms are skipped (the server was off)
	ahead = 8 * 24 * time.Hour
)

type Service struct {
	st   *store.Store
	book *agenda.Book
	base string
	// OnAlert tells open tabs.
	OnAlert func(Notice)
	http    *http.Client

	keyMu     sync.Mutex
	pub, priv string
}

func New(st *store.Store, book *agenda.Book, baseURL string) *Service {
	return &Service{st: st, book: book, base: baseURL, OnAlert: func(Notice) {}, http: &http.Client{Timeout: 20 * time.Second}}
}

// Run checks for due reminders until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(tick)
	defer t.Stop()
	pruned := time.Time{}
	for {
		s.check(ctx, time.Now())
		if time.Since(pruned) > time.Hour {
			s.st.PruneAlarms(30 * 24 * time.Hour)
			pruned = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) check(ctx context.Context, now time.Time) {
	p := agenda.LoadPrefs(s.st)
	if !p.Notifications {
		return
	}
	quiet := p.Quiet(now)
	if !quiet {
		again, err := s.st.DueSnoozes(now)
		if err != nil {
			slog.Error("snoozed alerts", "error", err)
		}
		for _, raw := range again {
			var a alert
			if json.Unmarshal([]byte(raw), &a) == nil {
				s.fire(ctx, a, now)
			}
		}
	}
	loc := agenda.Zone(s.st)
	for _, o := range s.book.Occurrences(now.Add(-time.Hour), now.Add(ahead), loc) {
		for _, m := range o.Event.Alarms {
			at := o.Start.Add(-time.Duration(m) * time.Minute)
			if at.After(now) || at.Before(now.Add(-stale)) {
				continue
			}
			inst := int64(0)
			if o.RecurrenceID != nil {
				inst = o.RecurrenceID.Key()
			}
			// The start is part of the key, so a moved event reminds again.
			key := fmt.Sprintf("%s|%s|%d|%d|%d", o.CalID, o.UID, inst, o.Start.Unix(), m)
			if !s.st.ClaimAlarm(key) || quiet {
				continue
			}
			a := alert{Key: key, Title: agenda.Title(o.Event), When: "All day", Location: o.Event.DisplayLocation(), Start: o.Start.Unix()}
			if !o.AllDay {
				a.When = p.Clock(o.Start) + " – " + p.Clock(o.End)
			}
			if meet, _ := o.Event.Links(); meet != nil {
				a.Join = meet.URL
			}
			s.fire(ctx, a, now)
		}
	}
}

func (s *Service) fire(ctx context.Context, a alert, now time.Time) {
	raw, _ := json.Marshal(a)
	if err := s.st.RememberAlert(a.Key, string(raw)); err != nil {
		slog.Error("saving an alert", "error", err)
	}
	n := a.notice(now)
	s.OnAlert(n)
	if _, err := s.push(ctx, n); err != nil {
		slog.Warn("push failed", "error", err)
	}
}

// Snooze sends an alert again in 5 minutes.
func (s *Service) Snooze(key string) error { return s.st.Snooze(key, time.Now().Add(5*time.Minute)) }

// Test pushes a sample to every device and says how many accepted it.
func (s *Service) Test(ctx context.Context) (int, error) {
	return s.push(ctx, Notice{Key: "test", Title: "Calen test alert", Body: "This is how event alerts will look"})
}

// PublicKey is the VAPID key a browser needs to subscribe. Made on first use.
func (s *Service) PublicKey() (string, error) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if s.pub != "" {
		return s.pub, nil
	}
	raw, err := s.st.Secret("vapid")
	if err != nil {
		return "", err
	}
	priv, pub, ok := strings.Cut(raw, " ")
	if !ok {
		if priv, pub, err = webpush.GenerateVAPIDKeys(); err != nil {
			return "", err
		}
		if err := s.st.SetSecret("vapid", priv+" "+pub); err != nil {
			return "", err
		}
	}
	s.pub, s.priv = pub, priv
	return pub, nil
}

// Subscribe stores a browser's PushSubscription.
func (s *Service) Subscribe(raw []byte) error {
	var sub webpush.Subscription
	if err := json.Unmarshal(raw, &sub); err != nil {
		return err
	}
	u, err := url.Parse(sub.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || sub.Keys.Auth == "" || sub.Keys.P256dh == "" {
		return errors.New("invalid push subscription")
	}
	return s.st.AddPushSub(sub.Endpoint, string(raw))
}

func (s *Service) push(ctx context.Context, n Notice) (int, error) {
	subs, err := s.st.PushSubs()
	if err != nil || len(subs) == 0 {
		return 0, err
	}
	pub, err := s.PublicKey()
	if err != nil {
		return 0, err
	}
	// Push messages are limited to about 4 KB.
	n.Title, n.Body = clip(n.Title, 200), clip(n.Body, 400)
	if len(n.Join) > 1500 {
		n.Join = ""
	}
	msg, _ := json.Marshal(n)
	var wg sync.WaitGroup
	var mu sync.Mutex
	sent := 0
	var errs []error
	for _, raw := range subs {
		wg.Go(func() {
			err := s.send(ctx, raw, msg, pub)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
			} else {
				sent++
			}
		})
	}
	wg.Wait()
	return sent, errors.Join(errs...)
}

func (s *Service) send(ctx context.Context, raw string, msg []byte, pub string) error {
	var sub webpush.Subscription
	if err := json.Unmarshal([]byte(raw), &sub); err != nil {
		return err
	}
	resp, err := webpush.SendNotificationWithContext(ctx, msg, &sub, &webpush.Options{
		HTTPClient: s.http, Subscriber: s.base, TTL: 1800, Urgency: webpush.UrgencyHigh, VAPIDPublicKey: pub, VAPIDPrivateKey: s.priv,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		s.st.RemovePushSub(sub.Endpoint) // the browser unsubscribed
		return errors.New("a device is no longer subscribed")
	case resp.StatusCode/100 != 2:
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("push service answered %d: %s", resp.StatusCode, b)
	}
	return nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
