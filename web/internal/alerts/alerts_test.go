package alerts

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sionirvine/calen/web/internal/agenda"
	"github.com/sionirvine/calen/web/internal/cal"
	"github.com/sionirvine/calen/web/internal/store"
)

func setup(t *testing.T) (*Service, *store.Store, *[]Notice) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"), []byte("key"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	id, _ := st.AddAccount("a", "https://x/", "me", "pw")
	st.SaveCalendar(store.Calendar{ID: "c", AccountID: id, Href: "/c/", Name: "C"})
	s := New(st, agenda.New(st), "https://calen.example.com")
	got := &[]Notice{}
	s.OnAlert = func(n Notice) { *got = append(*got, n) }
	return s, st, got
}

func add(st *store.Store, start time.Time, alarm int, notes string) {
	ev := cal.NewEvent("Standup", cal.At(start), cal.At(start.Add(time.Hour)))
	ev.Alarms = []int{alarm}
	ev.Location = "Room 1"
	ev.Description = notes
	st.SaveLocal("c", ev.UID, cal.NewObject(ev).ICS())
}

func TestFiresOnceAndSnoozes(t *testing.T) {
	s, st, got := setup(t)
	now := time.Now().Truncate(time.Second)
	add(st, now.Add(10*time.Minute), 10, "https://zoom.us/j/123")
	add(st, now.Add(-20*time.Minute), 0, "") // too old
	add(st, now.Add(time.Hour), 10, "")      // not yet
	s.check(t.Context(), now)
	s.check(t.Context(), now.Add(20*time.Second))
	if len(*got) != 1 {
		t.Fatalf("%+v", *got)
	}
	n := (*got)[0]
	if !strings.HasPrefix(n.Body, "In 10 min · ") || !strings.HasSuffix(n.Body, " · Room 1") || n.Join != "https://zoom.us/j/123" {
		t.Errorf("%+v", n)
	}
	s.Snooze(n.Key)
	s.check(t.Context(), now.Add(time.Minute))
	if len(*got) != 1 {
		t.Fatal("snooze came back too early")
	}
	s.check(t.Context(), now.Add(6*time.Minute))
	if len(*got) != 2 || !strings.HasPrefix((*got)[1].Body, "In 4 min") {
		t.Fatalf("%+v", *got)
	}
}

func TestDoNotDisturb(t *testing.T) {
	s, st, got := setup(t)
	p := agenda.LoadPrefs(st)
	p.DNDUntil = -1
	p.Save(st)
	add(st, time.Now(), 0, "")
	s.check(t.Context(), time.Now())
	p.DNDUntil = 0
	p.Save(st)
	s.check(t.Context(), time.Now())
	if len(*got) != 0 {
		t.Fatalf("%+v", *got)
	}
}

func TestPush(t *testing.T) {
	s, st, _ := setup(t)
	status, hits := 201, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") || r.Header.Get("Content-Encoding") != "aes128gcm" {
			t.Error(r.Header)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	b := base64.RawURLEncoding
	raw, _ := json.Marshal(map[string]any{"endpoint": srv.URL, "keys": map[string]string{"p256dh": b.EncodeToString(k.PublicKey().Bytes()), "auth": b.EncodeToString(auth)}})
	if s.Subscribe(raw) == nil {
		t.Error("accepted an http endpoint")
	}
	st.AddPushSub(srv.URL, string(raw))
	if n, err := s.Test(context.Background()); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	status = 410
	s.Test(context.Background())
	if subs, _ := st.PushSubs(); len(subs) != 0 || hits != 2 {
		t.Error("a gone subscription was kept", hits)
	}
}
