package dav

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sionirvine/calen/web/internal/store"
)

// Status is what the toolbar shows.
type Status struct {
	State   string `json:"state"` // none, idle, syncing, synced, offline, error
	Error   string `json:"error,omitempty"`
	Last    int64  `json:"last,omitempty"` // unix seconds of the last good sync
	Pending int    `json:"pending"`
}

const (
	every    = 5 * time.Minute
	debounce = 2 * time.Second
)

// Manager runs syncs: every 5 minutes, 2 seconds after a local change, on
// request, and again with growing delays after a failure.
type Manager struct {
	st *store.Store
	// OnStatus is called when the status changes, OnData after data may have
	// changed, OnNote with a message worth showing once.
	OnStatus func(Status)
	OnData   func()
	OnNote   func(string)

	mu     sync.Mutex
	status Status
	now    chan struct{}
	dirty  chan struct{}
}

func NewManager(st *store.Store) *Manager {
	return &Manager{st: st, status: Status{State: "idle"}, now: make(chan struct{}, 1), dirty: make(chan struct{}, 1),
		OnStatus: func(Status) {}, OnData: func() {}, OnNote: func(string) {}}
}

func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// SyncNow asks for a sync right away.
func (m *Manager) SyncNow() { poke(m.now) }

// LocalChanged asks for a sync shortly, so a burst of edits goes up together.
func (m *Manager) LocalChanged() {
	m.set(func(*Status) {})
	poke(m.dirty)
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.status
	s.Pending = m.st.PendingCount()
	return s
}

func (m *Manager) set(f func(*Status)) {
	m.mu.Lock()
	f(&m.status)
	m.mu.Unlock()
	m.OnStatus(m.Status())
}

// Run syncs until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	backoff := 15 * time.Second
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.now:
		case <-timer.C:
		case <-m.dirty:
			select {
			case <-ctx.Done():
				return
			case <-m.now:
			case <-time.After(debounce):
			}
			select { // edits made while waiting are included
			case <-m.dirty:
			default:
			}
		}
		next := every
		if m.sync(ctx) {
			backoff = 15 * time.Second
			if m.st.PendingCount() > 0 {
				next = debounce // edited meanwhile, or a conflicted copy to upload
			}
		} else {
			next = backoff
			backoff = min(backoff*2, every)
		}
		timer.Reset(next)
	}
}

// sync reports whether everything went through.
func (m *Manager) sync(ctx context.Context) bool {
	accounts, err := m.st.Accounts()
	if err == nil && len(accounts) == 0 {
		m.set(func(s *Status) { *s = Status{State: "none"} })
		return true
	}
	m.set(func(s *Status) { s.State, s.Error = "syncing", "" })
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	var total Report
	var errs []string
	offline := false
	fail := func(a store.Account, err error) {
		if isOffline(err) {
			offline = true
			slog.Info("offline", "account", a.Name, "error", err)
			return
		}
		slog.Warn("sync failed", "account", a.Name, "error", err)
		msg := err.Error()
		if len(accounts) > 1 {
			msg = a.Name + ": " + msg
		}
		errs = append(errs, msg)
	}
	if err != nil {
		errs = append(errs, err.Error())
	}
	for _, a := range accounts {
		pass, err := m.st.Password(a.ID)
		if err == nil && pass == "" {
			err = errors.New("no saved password. Connect the account again")
		}
		if err != nil {
			fail(a, err)
			continue
		}
		rep, err := SyncAccount(ctx, m.st, a, pass)
		total.add(rep)
		if err != nil {
			fail(a, err)
		}
	}
	if total.Conflicts > 0 {
		m.OnNote(fmt.Sprintf("%d event(s) changed elsewhere — kept your version as a copy", total.Conflicts))
	}
	if total.Pulled+total.Deleted+total.Conflicts > 0 {
		m.OnData()
	}
	if len(total.Refused) > 0 {
		errs = append(errs, "The server refused: "+strings.Join(total.Refused, ", "))
	}
	m.set(func(s *Status) {
		switch {
		case len(errs) > 0:
			s.State, s.Error = "error", strings.Join(errs, "\n")
		case offline:
			s.State = "offline"
		default:
			s.State, s.Last = "synced", time.Now().Unix()
		}
	})
	return len(errs) == 0 && !offline
}
