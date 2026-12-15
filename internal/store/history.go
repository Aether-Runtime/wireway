package store

import (
	"time"

	"github.com/Aether-Runtime/wireway/internal/run"
)

type Entry struct {
	Sequence int64
	Body     []byte
}

func (s *Store) AppendEvent(id string, body []byte) bool {
	return s.exec("INSERT OR IGNORE INTO events(id,received,body) VALUES(?,?,?)", id, time.Now().UnixNano(), body) > 0
}

func (s *Store) Event(id string) []byte {
	return []byte(s.one("SELECT body FROM events WHERE id=?", id))
}

func (s *Store) EventsAfter(after, through int64) []Entry {
	rows, err := s.conn().Query(`SELECT seq,body FROM events
        WHERE seq>? AND seq<=? ORDER BY seq LIMIT 64`, after, through)
	must(err)
	defer rows.Close()
	var events []Entry
	for rows.Next() {
		var entry Entry
		must(rows.Scan(&entry.Sequence, &entry.Body))
		events = append(events, entry)
	}
	must(rows.Err())
	return events
}

func (s *Store) Before(at time.Time) int64 {
	var cursor int64
	must(s.conn().QueryRow("SELECT COALESCE(MAX(seq),0) FROM events WHERE received<?", at.UnixNano()).Scan(&cursor))
	return cursor
}

func (s *Store) MarkSkipped(id, reason string) {
	s.exec("UPDATE events SET skipped=? WHERE id=?", reason, id)
}

func (s *Store) SkippedEvents() []string {
	return s.column("SELECT id || ' ' || skipped FROM events WHERE skipped!='' ORDER BY seq")
}

func (s *Store) SkippedSchedules() []string {
	return s.column("SELECT val FROM meta WHERE key LIKE 'skipped:%' ORDER BY key")
}

func (s *Store) QueuedIDs() []string {
	return s.column("SELECT id FROM runs WHERE status='queued' ORDER BY ord,n")
}

func (s *Store) Queued() []run.Job {
	return s.jobs("WHERE status='queued' ORDER BY ord,n")
}

func (s *Store) Interrupted() []run.Job {
	return s.jobs("WHERE status='running'")
}

func (s *Store) LastRun(trigger string) string {
	return s.one(`SELECT id FROM runs WHERE json_extract(CAST(record AS TEXT),'$.trigger')=?
                   ORDER BY n DESC LIMIT 1`, trigger)
}

type RunFilter struct {
	Active    bool
	ExcludeID string
	Since     time.Time
	Trigger   string
	Dir       string
}

func (s *Store) History(filter RunFilter) []run.Job {
	where := "WHERE 1=1"
	var args []any
	if filter.Active {
		where += " AND status IN ('running','queued') AND id!=?"
		args = append(args, filter.ExcludeID)
	}
	if !filter.Since.IsZero() {
		where += " AND created>=?"
		args = append(args, filter.Since.UnixNano())
	}
	if filter.Trigger != "" {
		where += " AND json_extract(CAST(record AS TEXT),'$.trigger')=?"
		args = append(args, filter.Trigger)
	}
	if filter.Dir != "" {
		where += " AND json_extract(CAST(record AS TEXT),'$.dir')=?"
		args = append(args, filter.Dir)
	}
	jobs := s.jobs(where+" ORDER BY n DESC", args...)
	if jobs == nil {
		return []run.Job{}
	}
	for i := range jobs {
		jobs[i].Input = nil
	}
	return jobs
}
