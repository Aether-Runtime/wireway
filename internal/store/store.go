// Package store is the daemon's single-writer SQLite journal.
package store

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/run"
)

//go:embed schema.sql
var schema string

type Store struct {
	db *sql.DB
	tx *sql.Tx
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(schema)
	if err != nil {
		db.Close()
		return nil, err
	}
	if path != ":memory:" {
		_ = os.Chmod(path, 0600)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func must(err error) {
	if err != nil {
		panic(fmt.Errorf("wireway journal: %w", err))
	}
}

func (s *Store) Atomic(fn func()) {
	if s.tx != nil {
		fn()
		return
	}
	tx, err := s.db.Begin()
	must(err)
	s.tx = tx
	defer func() {
		s.tx = nil
		tx.Rollback()
	}()
	fn()
	must(tx.Commit())
}

type connection interface {
	Exec(string, ...any) (sql.Result, error)
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

func (s *Store) conn() connection {
	if s.tx != nil {
		return s.tx
	}
	return s.db
}

func (s *Store) exec(query string, args ...any) int64 {
	result, err := s.conn().Exec(query, args...)
	must(err)
	affected, err := result.RowsAffected()
	must(err)
	return affected
}

func (s *Store) column(query string, args ...any) []string {
	rows, err := s.conn().Query(query, args...)
	must(err)
	defer rows.Close()
	values := []string{}
	for rows.Next() {
		var value string
		must(rows.Scan(&value))
		values = append(values, value)
	}
	must(rows.Err())
	return values
}

func (s *Store) one(query string, args ...any) string {
	var result string
	err := s.conn().QueryRow(query, args...).Scan(&result)
	if err == sql.ErrNoRows {
		return ""
	}
	must(err)
	return result
}

func (s *Store) Get(k string) string { return s.one("SELECT val FROM meta WHERE key=?", k) }

func (s *Store) Set(k, v string) { s.exec("INSERT OR REPLACE INTO meta VALUES (?,?)", k, v) }

func JSON(v any) []byte {
	b, err := json.Marshal(v)
	must(err)
	return b
}

func Decode[T any](s string) (v T) {
	if s != "" {
		must(event.DecodeJSON([]byte(s), &v))
	}
	return
}

func (s *Store) Job(id string) run.Job {
	return Decode[run.Job](s.one("SELECT record FROM runs WHERE id=?", id))
}

func (s *Store) jobs(where string, args ...any) []run.Job {
	var out []run.Job
	for _, v := range s.column("SELECT record FROM runs "+where, args...) {
		out = append(out, Decode[run.Job](v))
	}
	return out
}

func (s *Store) Put(j run.Job, order int64) {
	s.exec(`INSERT INTO runs(id,status,ord,record,created)
        VALUES(?,?,?,?,?)
        ON CONFLICT(id) DO UPDATE SET
            status=excluded.status, record=excluded.record`,
		j.ID, j.Status, order, JSON(j), j.Created.UnixNano())
}

func (s *Store) Last() int64 { return Decode[int64](s.one("SELECT COALESCE(MAX(seq),0) FROM events")) }

func (s *Store) NextTurn(t string) int {
	s.exec("INSERT INTO turns VALUES(?,1) ON CONFLICT(thread) DO UPDATE SET turn=turn+1", t)
	return Decode[int](s.one("SELECT turn FROM turns WHERE thread=?", t))
}

func (s *Store) Expire() []string {
	cutoff := time.Now().Add(-30 * 24 * time.Hour).UnixNano()
	ids := s.column("SELECT id FROM runs WHERE status NOT IN ('queued','running') AND created<?", cutoff)
	s.exec("DELETE FROM runs WHERE status NOT IN ('queued','running') AND created<?", cutoff)
	s.exec("DELETE FROM delivered WHERE event IN (SELECT id FROM events WHERE received<?)", cutoff)
	s.exec("DELETE FROM events WHERE received<?", cutoff)
	return ids
}
