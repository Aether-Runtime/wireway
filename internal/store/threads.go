package store

import (
	"database/sql"
	"time"
)

type Thread struct {
	ID      string    `json:"id"`
	Key     string    `json:"key,omitempty"`
	Aliases []string  `json:"aliases,omitempty"`
	Status  string    `json:"status"`
	Turn    int       `json:"turn"`
	Dir     string    `json:"dir,omitempty"`
	Trigger string    `json:"trigger,omitempty"`
	LastRun string    `json:"last_run,omitempty"`
	Updated time.Time `json:"updated,omitzero"`
}

func (s *Store) RecordThread(id, key, dir, trig, lastRun string) {
	if id == "" {
		return
	}
	now := time.Now().UTC().UnixNano()
	s.exec(`INSERT INTO threads(id, key, status, turn, dir, trigger, last_run, updated)
		VALUES(?, ?, 'open', 0, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			key = CASE WHEN excluded.key != '' THEN excluded.key ELSE threads.key END,
			dir = CASE WHEN excluded.dir != '' THEN excluded.dir ELSE threads.dir END,
			trigger = CASE WHEN excluded.trigger != '' THEN excluded.trigger ELSE threads.trigger END,
			last_run = CASE WHEN excluded.last_run != '' THEN excluded.last_run ELSE threads.last_run END,
			updated = excluded.updated`,
		id, key, dir, trig, lastRun, now)
}

func (s *Store) ResolveAlias(alias string) string {
	if alias == "" {
		return ""
	}
	return s.one(`SELECT thread_id FROM thread_aliases WHERE alias = ?`, alias)
}

func (s *Store) aliasesOf(threadID string) []string {
	aliases := s.column(`SELECT alias FROM thread_aliases WHERE thread_id = ? ORDER BY alias`, threadID)
	if len(aliases) == 0 {
		return nil
	}
	return aliases
}

func (s *Store) Thread(idOrKey string) (Thread, bool) {
	if aliased := s.ResolveAlias(idOrKey); aliased != "" {
		idOrKey = aliased
	}
	var t Thread
	var updated int64
	err := s.conn().QueryRow(
		`SELECT id, key, status, turn, dir, trigger, last_run, updated
		 FROM threads WHERE id = ? OR (key != '' AND key = ?) LIMIT 1`,
		idOrKey, idOrKey,
	).Scan(&t.ID, &t.Key, &t.Status, &t.Turn, &t.Dir, &t.Trigger, &t.LastRun, &updated)
	if err == sql.ErrNoRows {
		return Thread{ID: idOrKey, Status: "open"}, false
	}
	must(err)
	if updated > 0 {
		t.Updated = time.Unix(0, updated).UTC()
	}
	t.Aliases = s.aliasesOf(t.ID)
	return t, true
}

func (s *Store) AliasThread(idOrKey, alias string) (Thread, bool) {
	if alias == "" {
		return Thread{}, false
	}
	t, ok := s.Thread(idOrKey)
	if !ok {
		return Thread{}, false
	}
	now := time.Now().UTC().UnixNano()
	s.exec(`INSERT OR REPLACE INTO thread_aliases(alias, thread_id, created) VALUES(?, ?, ?)`, alias, t.ID, now)
	t.Aliases = s.aliasesOf(t.ID)
	return t, true
}

func (s *Store) SetThreadStatus(idOrKey, status string) (Thread, bool) {
	t, ok := s.Thread(idOrKey)
	if !ok {
		return Thread{}, false
	}
	now := time.Now().UTC().UnixNano()
	s.exec(`UPDATE threads SET status = ?, updated = ? WHERE id = ?`, status, now, t.ID)
	t.Status = status
	t.Updated = time.Unix(0, now).UTC()
	return t, true
}

func (s *Store) Threads(openOnly bool) []Thread {
	query := `SELECT id, key, status, turn, dir, trigger, last_run, updated FROM threads`
	if openOnly {
		query += ` WHERE status = 'open'`
	}
	query += ` ORDER BY updated DESC, id ASC`
	rows, err := s.conn().Query(query)
	must(err)
	defer rows.Close()
	out := []Thread{}
	for rows.Next() {
		var t Thread
		var updated int64
		must(rows.Scan(&t.ID, &t.Key, &t.Status, &t.Turn, &t.Dir, &t.Trigger, &t.LastRun, &updated))
		if updated > 0 {
			t.Updated = time.Unix(0, updated).UTC()
		}
		out = append(out, t)
	}
	must(rows.Err())
	for i := range out {
		out[i].Aliases = s.aliasesOf(out[i].ID)
	}
	return out
}
