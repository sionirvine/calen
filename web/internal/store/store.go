// Package store is the local SQLite cache. The server reads and writes only
// here; the sync engine reconciles it with CalDAV using the pending_ops queue.
// Port of crates/calen-store, without the desktop's local-only calendar.
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

type Account struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Username string `json:"username"`
}

type Calendar struct {
	ID        string `json:"id"`
	AccountID int64  `json:"account"`
	Href      string `json:"-"`
	Name      string `json:"name"`
	Color     string `json:"color"`
	SyncToken string `json:"-"`
	Visible   bool   `json:"visible"`
	ReadOnly  bool   `json:"readOnly"`
	Sort      int    `json:"-"`
}

// Object is one stored CalDAV resource. Href is empty until it was uploaded.
type Object struct {
	CalID, UID, Href, ETag, ICS string
}

// Rev identifies a version of an object's content.
func Rev(ics string) string {
	h := sha256.Sum256([]byte(ics))
	return hex.EncodeToString(h[:8])
}

// Op is a queued upload or server delete.
type Op struct {
	ID         int64
	CalID, UID string
	Delete     bool
	Href, ETag string
}

type Store struct {
	db   *sql.DB
	aead cipher.AEAD
}

const schema = `
CREATE TABLE IF NOT EXISTS accounts (
	id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, url TEXT NOT NULL, username TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS calendars (
	id TEXT PRIMARY KEY, account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
	href TEXT NOT NULL, name TEXT NOT NULL, color TEXT NOT NULL, sync_token TEXT NOT NULL DEFAULT '',
	visible INTEGER NOT NULL DEFAULT 1, read_only INTEGER NOT NULL DEFAULT 0, sort INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS objects (
	cal_id TEXT NOT NULL REFERENCES calendars(id) ON DELETE CASCADE, uid TEXT NOT NULL,
	href TEXT NOT NULL DEFAULT '', etag TEXT NOT NULL DEFAULT '', ics TEXT NOT NULL, PRIMARY KEY (cal_id, uid));
CREATE TABLE IF NOT EXISTS pending_ops (
	id INTEGER PRIMARY KEY AUTOINCREMENT, cal_id TEXT NOT NULL REFERENCES calendars(id) ON DELETE CASCADE,
	uid TEXT NOT NULL, kind TEXT NOT NULL, href TEXT NOT NULL DEFAULT '', etag TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS secrets (key TEXT PRIMARY KEY, value BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (hash TEXT PRIMARY KEY, email TEXT NOT NULL, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS fired_alarms (key TEXT PRIMARY KEY, fired_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS push_subs (endpoint TEXT PRIMARY KEY, sub TEXT NOT NULL, created INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS alerts (
	key TEXT PRIMARY KEY, payload TEXT NOT NULL, sent INTEGER NOT NULL, snooze_until INTEGER NOT NULL DEFAULT 0);
`

// Open opens (or creates) the database. secretKey encrypts stored passwords.
func Open(path string, secretKey []byte) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("opening the database: %w", err)
	}
	k := sha256.Sum256(append([]byte("calen-web secrets v1\x00"), secretKey...))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	return &Store{db: db, aead: aead}, err
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Ping() error { return s.db.Ping() }

func (s *Store) tx(f func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) exec(q string, args ...any) error {
	_, err := s.db.Exec(q, args...)
	return err
}

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
}

func collect[T any](db querier, scan func(*sql.Rows) (T, error), q string, args ...any) ([]T, error) {
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func first[T any](list []T, err error) (*T, error) {
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// ---------- accounts and calendars ----------

func (s *Store) Accounts() ([]Account, error) {
	return collect(s.db, func(r *sql.Rows) (a Account, err error) {
		err = r.Scan(&a.ID, &a.Name, &a.URL, &a.Username)
		return
	}, "SELECT id, name, url, username FROM accounts ORDER BY id")
}

func accountSecret(id int64) string { return fmt.Sprintf("caldav:%d", id) }

func (s *Store) AddAccount(name, url, username, password string) (int64, error) {
	r, err := s.db.Exec("INSERT INTO accounts (name, url, username) VALUES (?, ?, ?)", name, url, username)
	if err != nil {
		return 0, err
	}
	id, err := r.LastInsertId()
	if err == nil {
		err = s.SetSecret(accountSecret(id), password)
	}
	return id, err
}

// SetPassword replaces the saved password of an account.
func (s *Store) SetPassword(id int64, password string) error {
	return s.SetSecret(accountSecret(id), password)
}

func (s *Store) Password(id int64) (string, error) { return s.Secret(accountSecret(id)) }

func (s *Store) RemoveAccount(id int64) error {
	if err := s.SetSecret(accountSecret(id), ""); err != nil {
		return err
	}
	return s.exec("DELETE FROM accounts WHERE id = ?", id)
}

const calCols = "id, account_id, href, name, color, sync_token, visible, read_only, sort"

func scanCal(r *sql.Rows) (c Calendar, err error) {
	err = r.Scan(&c.ID, &c.AccountID, &c.Href, &c.Name, &c.Color, &c.SyncToken, &c.Visible, &c.ReadOnly, &c.Sort)
	return
}

func (s *Store) Calendars() ([]Calendar, error) {
	return collect(s.db, scanCal, "SELECT "+calCols+" FROM calendars ORDER BY account_id, sort, name")
}

func (s *Store) Calendar(id string) (*Calendar, error) {
	return first(collect(s.db, scanCal, "SELECT "+calCols+" FROM calendars WHERE id = ?", id))
}

// SaveCalendar stores what the server says about a calendar. The user's
// visibility choice and the sync token are kept.
func (s *Store) SaveCalendar(c Calendar) error {
	return s.exec(`INSERT INTO calendars (id, account_id, href, name, color, read_only, sort) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET href = excluded.href, name = excluded.name, color = excluded.color,
		read_only = excluded.read_only, sort = excluded.sort`,
		c.ID, c.AccountID, c.Href, c.Name, c.Color, c.ReadOnly, c.Sort)
}

func (s *Store) DeleteCalendar(id string) error {
	return s.exec("DELETE FROM calendars WHERE id = ?", id)
}

func (s *Store) SetVisible(id string, visible bool) error {
	return s.exec("UPDATE calendars SET visible = ? WHERE id = ?", visible, id)
}

func (s *Store) SetSyncToken(id, token string) error {
	return s.exec("UPDATE calendars SET sync_token = ? WHERE id = ?", token, id)
}

// ---------- objects ----------

func scanObj(r *sql.Rows) (o Object, err error) {
	err = r.Scan(&o.CalID, &o.UID, &o.Href, &o.ETag, &o.ICS)
	return
}

func (s *Store) Objects() ([]Object, error) {
	return collect(s.db, scanObj, "SELECT cal_id, uid, href, etag, ics FROM objects")
}

func (s *Store) ObjectsIn(cal string) ([]Object, error) {
	return collect(s.db, scanObj, "SELECT cal_id, uid, href, etag, ics FROM objects WHERE cal_id = ?", cal)
}

func getObject(db querier, cal, uid string) (*Object, error) {
	return first(collect(db, scanObj, "SELECT cal_id, uid, href, etag, ics FROM objects WHERE cal_id = ? AND uid = ?", cal, uid))
}

func (s *Store) Object(cal, uid string) (*Object, error) { return getObject(s.db, cal, uid) }

// Edit is one local change. An empty ICS deletes the object.
type Edit struct{ CalID, UID, ICS string }

// ErrChanged means an object no longer has the revision the caller expected.
var ErrChanged = errors.New("the event was changed elsewhere")

// Apply makes local edits and queues their upload, all or nothing. expect maps
// an edit's index to the revision the object must still have ("" = absent).
func (s *Store) Apply(edits []Edit, expect map[int]string) error {
	return s.tx(func(tx *sql.Tx) error {
		for i, e := range edits {
			old, err := getObject(tx, e.CalID, e.UID)
			if err != nil {
				return err
			}
			if want, ok := expect[i]; ok {
				have := ""
				if old != nil {
					have = Rev(old.ICS)
				}
				if have != want {
					return ErrChanged
				}
			}
			if e.ICS == "" {
				err = deleteLocal(tx, old)
			} else {
				err = saveLocal(tx, e, old)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// SaveLocal is a single unconditional Apply.
func (s *Store) SaveLocal(cal, uid, ics string) error { return s.Apply([]Edit{{cal, uid, ics}}, nil) }

func saveLocal(tx *sql.Tx, e Edit, old *Object) error {
	if _, err := tx.Exec(`INSERT INTO objects (cal_id, uid, ics) VALUES (?, ?, ?)
		ON CONFLICT(cal_id, uid) DO UPDATE SET ics = excluded.ics`, e.CalID, e.UID, e.ICS); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM pending_ops WHERE cal_id = ? AND uid = ? AND kind = 'put'", e.CalID, e.UID); err != nil {
		return err
	}
	if old == nil {
		old = &Object{}
	}
	_, err := tx.Exec("INSERT INTO pending_ops (cal_id, uid, kind, href, etag) VALUES (?, ?, 'put', ?, ?)", e.CalID, e.UID, old.Href, old.ETag)
	return err
}

func deleteLocal(tx *sql.Tx, old *Object) error {
	if old == nil {
		return nil
	}
	if _, err := tx.Exec("DELETE FROM objects WHERE cal_id = ? AND uid = ?", old.CalID, old.UID); err != nil {
		return err
	}
	// Drop queued uploads, but keep a queued delete of an earlier copy.
	if _, err := tx.Exec("DELETE FROM pending_ops WHERE cal_id = ? AND uid = ? AND kind = 'put'", old.CalID, old.UID); err != nil {
		return err
	}
	if old.Href == "" {
		return nil // never uploaded
	}
	_, err := tx.Exec("INSERT INTO pending_ops (cal_id, uid, kind, href, etag) VALUES (?, ?, 'delete', ?, ?)", old.CalID, old.UID, old.Href, old.ETag)
	return err
}

// ApplyRemote stores data from the server; it queues nothing and never
// overwrites an edit that is still waiting to be uploaded. Reports if it was stored.
func (s *Store) ApplyRemote(o Object) (bool, error) {
	stored := false
	err := s.tx(func(tx *sql.Tx) error {
		if n, err := countPending(tx, o.CalID, o.UID); err != nil || n > 0 {
			return err
		}
		// It might arrive under a different UID than one we hold at the same href.
		if _, err := tx.Exec("DELETE FROM objects WHERE cal_id = ? AND href = ? AND uid != ?", o.CalID, o.Href, o.UID); err != nil {
			return err
		}
		stored = true
		_, err := tx.Exec(`INSERT INTO objects (cal_id, uid, href, etag, ics) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(cal_id, uid) DO UPDATE SET href = excluded.href, etag = excluded.etag, ics = excluded.ics`,
			o.CalID, o.UID, o.Href, o.ETag, o.ICS)
		return err
	})
	return stored, err
}

// RemoveRemote drops an object deleted on the server, unless it has a waiting edit.
func (s *Store) RemoveRemote(cal, uid string) (bool, error) {
	r, err := s.db.Exec(`DELETE FROM objects WHERE cal_id = ?1 AND uid = ?2
		AND NOT EXISTS (SELECT 1 FROM pending_ops WHERE cal_id = ?1 AND uid = ?2)`, cal, uid)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n > 0, err
}

// MarkUploaded records where an uploaded object lives and finishes its op.
func (s *Store) MarkUploaded(op Op, href, etag string) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE objects SET href = ?, etag = ? WHERE cal_id = ? AND uid = ?", href, etag, op.CalID, op.UID); err != nil {
			return err
		}
		// Edited again, or deleted, while the upload was running: the newer op
		// has to know the new location.
		if _, err := tx.Exec("UPDATE pending_ops SET href = ?, etag = ? WHERE cal_id = ? AND uid = ? AND id > ?", href, etag, op.CalID, op.UID, op.ID); err != nil {
			return err
		}
		n, err := count(tx, "SELECT COUNT(*) FROM objects WHERE cal_id = ? AND uid = ?", op.CalID, op.UID)
		if err != nil {
			return err
		}
		if n == 0 {
			// Deleted locally during its first upload, when there was nothing to
			// delete on the server yet. Now there is.
			later, err := count(tx, "SELECT COUNT(*) FROM pending_ops WHERE cal_id = ? AND uid = ? AND id > ?", op.CalID, op.UID, op.ID)
			if err != nil {
				return err
			}
			if later == 0 {
				if _, err := tx.Exec("INSERT INTO pending_ops (cal_id, uid, kind, href, etag) VALUES (?, ?, 'delete', ?, ?)", op.CalID, op.UID, href, etag); err != nil {
					return err
				}
			}
		}
		_, err = tx.Exec("DELETE FROM pending_ops WHERE id = ?", op.ID)
		return err
	})
}

func count(tx *sql.Tx, q string, args ...any) (n int, err error) {
	err = tx.QueryRow(q, args...).Scan(&n)
	return
}

func countPending(tx *sql.Tx, cal, uid string) (int, error) {
	return count(tx, "SELECT COUNT(*) FROM pending_ops WHERE cal_id = ? AND uid = ?", cal, uid)
}

func (s *Store) PendingOps() ([]Op, error) {
	return collect(s.db, func(r *sql.Rows) (o Op, err error) {
		var kind string
		err = r.Scan(&o.ID, &o.CalID, &o.UID, &kind, &o.Href, &o.ETag)
		o.Delete = kind == "delete"
		return
	}, "SELECT id, cal_id, uid, kind, href, etag FROM pending_ops ORDER BY id")
}

func (s *Store) PendingCount() int {
	var n int
	s.db.QueryRow("SELECT COUNT(*) FROM pending_ops").Scan(&n)
	return n
}

func (s *Store) ClearOp(id int64) error { return s.exec("DELETE FROM pending_ops WHERE id = ?", id) }

// ---------- settings and secrets ----------

// Setting loads a JSON value into v; missing keys leave v as it is.
func (s *Store) Setting(key string, v any) error {
	var raw string
	err := s.db.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), v)
}

func (s *Store) SetSetting(key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.exec("INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, string(raw))
}

// SetSecret encrypts and stores a value; an empty value removes it.
func (s *Store) SetSecret(key, value string) error {
	if value == "" {
		return s.exec("DELETE FROM secrets WHERE key = ?", key)
	}
	nonce := make([]byte, s.aead.NonceSize())
	rand.Read(nonce)
	sealed := s.aead.Seal(nonce, nonce, []byte(value), []byte(key))
	return s.exec("INSERT INTO secrets (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, sealed)
}

// Secret returns a stored value, or "" if there is none.
func (s *Store) Secret(key string) (string, error) {
	var sealed []byte
	err := s.db.QueryRow("SELECT value FROM secrets WHERE key = ?", key).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	n := s.aead.NonceSize()
	if len(sealed) < n {
		return "", errors.New("stored secret is damaged")
	}
	plain, err := s.aead.Open(nil, sealed[:n], sealed[n:], []byte(key))
	if err != nil {
		return "", errors.New("can't decrypt a saved password: the secret key has changed. Enter the password again")
	}
	return string(plain), nil
}

// ---------- sessions ----------

func (s *Store) AddSession(hash, email string, expires time.Time) error {
	s.exec("DELETE FROM sessions WHERE expires < ?", time.Now().Unix())
	return s.exec("INSERT OR REPLACE INTO sessions (hash, email, expires) VALUES (?, ?, ?)", hash, email, expires.Unix())
}

// Session returns whose session it is and when it ends, or the zero time if
// it's not valid.
func (s *Store) Session(hash string) (email string, expires time.Time) {
	var e int64
	if s.db.QueryRow("SELECT email, expires FROM sessions WHERE hash = ?", hash).Scan(&email, &e) != nil || e < time.Now().Unix() {
		return "", time.Time{}
	}
	return email, time.Unix(e, 0)
}

func (s *Store) DeleteSession(hash string) error {
	return s.exec("DELETE FROM sessions WHERE hash = ?", hash)
}

func (s *Store) DeleteAllSessions() error { return s.exec("DELETE FROM sessions") }

// DeleteAllPushSubs stops reminders on every device.
func (s *Store) DeleteAllPushSubs() error { return s.exec("DELETE FROM push_subs") }

// ---------- alerts ----------

// ClaimAlarm returns true the first time it is called for key.
func (s *Store) ClaimAlarm(key string) bool {
	r, err := s.db.Exec("INSERT OR IGNORE INTO fired_alarms (key, fired_at) VALUES (?, ?)", key, time.Now().Unix())
	if err != nil {
		return false
	}
	n, _ := r.RowsAffected()
	return n == 1
}

func (s *Store) PruneAlarms(age time.Duration) {
	t := time.Now().Add(-age).Unix()
	s.exec("DELETE FROM fired_alarms WHERE fired_at < ?", t)
	s.exec("DELETE FROM alerts WHERE sent < ? AND snooze_until = 0", t)
}

// RememberAlert keeps a sent alert so it can be snoozed.
func (s *Store) RememberAlert(key, payload string) error {
	return s.exec("INSERT OR REPLACE INTO alerts (key, payload, sent, snooze_until) VALUES (?, ?, ?, 0)", key, payload, time.Now().Unix())
}

func (s *Store) Snooze(key string, until time.Time) error {
	return s.exec("UPDATE alerts SET snooze_until = ? WHERE key = ?", until.Unix(), key)
}

// DueSnoozes returns (and clears) the snoozed alerts to send again.
func (s *Store) DueSnoozes(now time.Time) ([]string, error) {
	return collect(s.db, func(r *sql.Rows) (p string, err error) { err = r.Scan(&p); return },
		"UPDATE alerts SET snooze_until = 0 WHERE snooze_until > 0 AND snooze_until <= ? RETURNING payload", now.Unix())
}

func (s *Store) PushSubs() ([]string, error) {
	return collect(s.db, func(r *sql.Rows) (p string, err error) { err = r.Scan(&p); return }, "SELECT sub FROM push_subs")
}

func (s *Store) AddPushSub(endpoint, sub string) error {
	return s.exec("INSERT OR REPLACE INTO push_subs (endpoint, sub, created) VALUES (?, ?, ?)", endpoint, sub, time.Now().Unix())
}

func (s *Store) RemovePushSub(endpoint string) error {
	return s.exec("DELETE FROM push_subs WHERE endpoint = ?", endpoint)
}
