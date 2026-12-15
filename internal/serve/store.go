package serve

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Aether-Runtime/wireway/event"
)

const (
	batchSize = 64
	retention = 30 * 24 * time.Hour
)

var errConflict = errors.New("hook already exists")

//go:embed schema.sql
var schema string

type store struct {
	sql *sql.DB

	mu      sync.Mutex
	waiters map[chan struct{}]struct{}
}

func openStore(ctx context.Context, path string) (*store, error) {
	if path != ":memory:" {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return nil, err
			}
		}
	}
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		conn.Close()
		return nil, err
	}
	if path != ":memory:" {
		_ = os.Chmod(path, 0600)
	}
	return &store{
		sql:     conn,
		waiters: map[chan struct{}]struct{}{},
	}, nil
}

func (s *store) Close() error { return s.sql.Close() }

func (s *store) Ping(ctx context.Context) error { return s.sql.PingContext(ctx) }

func hashSecret(v string) string {
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}

func randomSecret() string { return rand.Text() }

// ensureSecret returns override if non-empty, otherwise loads or generates a
// persistent secret in the meta table. The bool reports whether a new secret
// was generated on this call.
func (s *store) ensureSecret(ctx context.Context, key, override string) (string, bool, error) {
	if override != "" {
		return override, false, nil
	}
	var existing string
	err := s.sql.QueryRowContext(ctx, `SELECT val FROM meta WHERE key=?`, key).Scan(&existing)
	if err == nil && existing != "" {
		return existing, false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	value := randomSecret() + randomSecret()
	if _, err := s.sql.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key, val) VALUES(?, ?)`, key, value); err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (s *store) getMeta(ctx context.Context, key string) (string, error) {
	var val string
	err := s.sql.QueryRowContext(ctx, `SELECT val FROM meta WHERE key=?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

func (s *store) subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.waiters[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.waiters, ch)
		s.mu.Unlock()
	}
}

func (s *store) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *store) metaInt(ctx context.Context, tx *sql.Tx, key string) (int64, error) {
	var raw string
	var err error
	if tx != nil {
		err = tx.QueryRowContext(ctx, `SELECT val FROM meta WHERE key=?`, key).Scan(&raw)
	} else {
		err = s.sql.QueryRowContext(ctx, `SELECT val FROM meta WHERE key=?`, key).Scan(&raw)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(raw, 10, 64)
}

func setMetaInt(ctx context.Context, tx *sql.Tx, key string, val int64) error {
	_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key, val) VALUES(?, ?)`, key, strconv.FormatInt(val, 10))
	return err
}

func (s *store) Expire(ctx context.Context) error {
	cutoff := time.Now().Add(-retention).UnixNano()
	tx, err := s.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var maxGone sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(seq) FROM log WHERE received<=?`, cutoff).Scan(&maxGone); err != nil {
		return err
	}
	if maxGone.Valid {
		floor, err := s.metaInt(ctx, tx, "floor")
		if err != nil {
			return err
		}
		if maxGone.Int64 > floor {
			if err := setMetaInt(ctx, tx, "floor", maxGone.Int64); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM log WHERE received<=?`, cutoff); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM deliveries WHERE received<=?`, cutoff); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) Maintain(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.Expire(ctx)
		}
	}
}

func (s *store) Append(ctx context.Context, source, scope, delivery string, events []event.Event) error {
	if len(events) == 0 {
		return nil
	}
	now := time.Now().UnixNano()
	tx, err := s.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO deliveries(source, scope, id, received) VALUES(?, ?, ?, ?)`,
		source, scope, delivery, now)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil || affected == 0 {
		return err
	}
	seq, err := s.metaInt(ctx, tx, "seq")
	if err != nil {
		return err
	}
	for _, e := range events {
		seq++
		body, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO log(seq, received, body) VALUES(?, ?, ?)`, seq, now, body); err != nil {
			return err
		}
	}
	if err := setMetaInt(ctx, tx, "seq", seq); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.notify()
	return nil
}

func (s *store) StreamFloor(ctx context.Context) (int64, error) {
	floor, err := s.metaInt(ctx, nil, "floor")
	if err != nil {
		return 0, err
	}
	cutoff := time.Now().Add(-retention).UnixNano()
	var expired sql.NullInt64
	if err := s.sql.QueryRowContext(ctx, `SELECT MAX(seq) FROM log WHERE received<=?`, cutoff).Scan(&expired); err != nil {
		return 0, err
	}
	if expired.Valid && expired.Int64 > floor {
		floor = expired.Int64
	}
	return floor, nil
}

func (s *store) Read(ctx context.Context, after int64) ([]event.Message, error) {
	cutoff := time.Now().Add(-retention).UnixNano()
	rows, err := s.sql.QueryContext(ctx, `SELECT seq, body FROM log
        WHERE seq>? AND received>?
        ORDER BY seq LIMIT ?`, after, cutoff, batchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []event.Message
	for rows.Next() {
		var m event.Message
		var b []byte
		if err := rows.Scan(&m.Seq, &b); err != nil {
			return nil, err
		}
		m.Event = b
		list = append(list, m)
	}
	return list, rows.Err()
}

func (s *store) CreateHook(ctx context.Context, name string) (string, string, error) {
	id, secret := randomSecret(), randomSecret()+randomSecret()
	_, err := s.sql.ExecContext(ctx, `INSERT INTO hooks(id, name, hash) VALUES(?, ?, ?)`,
		id, name, hashSecret(secret))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return "", "", errConflict
		}
		return "", "", err
	}
	return id, secret, nil
}

func (s *store) HookName(ctx context.Context, id, secret string) (string, bool) {
	var name, hash string
	err := s.sql.QueryRowContext(ctx, `SELECT name, hash FROM hooks WHERE id=?`, id).Scan(&name, &hash)
	if err != nil {
		return "", false
	}
	return name, subtle.ConstantTimeCompare([]byte(hash), []byte(hashSecret(secret))) == 1
}

func (s *store) getPollState(ctx context.Context, kind, key string) (string, bool, error) {
	var val string
	err := s.sql.QueryRowContext(ctx, `SELECT val FROM poll_state WHERE kind=? AND key=?`, kind, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return val, err == nil, err
}

func (s *store) setPollState(ctx context.Context, kind, key, val string) error {
	_, err := s.sql.ExecContext(ctx, `INSERT OR REPLACE INTO poll_state(kind, key, val) VALUES(?, ?, ?)`, kind, key, val)
	return err
}

func (s *store) deletePollState(ctx context.Context, kind, key string) error {
	_, err := s.sql.ExecContext(ctx, `DELETE FROM poll_state WHERE kind=? AND key=?`, kind, key)
	return err
}

func (s *store) listPollState(ctx context.Context, kind string) (map[string]string, error) {
	rows, err := s.sql.QueryContext(ctx, `SELECT key, val FROM poll_state WHERE kind=?`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}
