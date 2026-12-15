package store

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Aether-Runtime/wireway/internal/run"
)

func journal(t *testing.T) *Store {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "wireway.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestEventPagesStopAtSnapshot(t *testing.T) {
	db := journal(t)
	db.Atomic(func() {
		for n := 1; n <= 135; n++ {
			id := fmt.Sprint(n)
			if !db.AppendEvent(id, []byte(id)) {
				t.Fatalf("event %s was dropped", id)
			}
		}
	})
	through := db.Last()
	db.AppendEvent("late", []byte("late"))
	if db.AppendEvent("1", []byte("duplicate")) {
		t.Fatal("accepted duplicate")
	}
	var cursor int64
	for cursor < through {
		page := db.EventsAfter(cursor, through)
		if len(page) == 0 {
			t.Fatalf("stopped early at %d", cursor)
		}
		for _, entry := range page {
			cursor++
			if cursor > through || entry.Sequence != cursor || string(entry.Body) != fmt.Sprint(cursor) {
				t.Fatalf("expected event %d within snapshot, got %v", cursor, entry)
			}
		}
	}
	if cursor != 135 {
		t.Fatalf("got %d events", cursor)
	}
}

func TestDeliveryReservationRollsBackWithEvent(t *testing.T) {
	db := journal(t)
	interrupted := fmt.Errorf("interrupted")
	func() {
		defer func() {
			if value := recover(); value != interrupted {
				t.Fatalf("unexpected panic %v", value)
			}
		}()
		db.Atomic(func() {
			db.AppendEvent("e", []byte("{}"))
			db.ReserveDelivery("s", "e")
			db.Set("cursor", "1")
			panic(interrupted)
		})
	}()
	if db.Last() != 0 || db.Get("cursor") != "" {
		t.Fatal("partial event was committed")
	}
	if !db.ReserveDelivery("s", "e") || db.ReserveDelivery("s", "e") {
		t.Fatal("reservation is not atomic")
	}
}

func TestHistoryFiltersAndOrder(t *testing.T) {
	db := journal(t)
	now := time.Now()
	for i, status := range []string{"done", "running", "queued", "queued"} {
		job := run.Job{ID: fmt.Sprint(i), Trigger: "build", Dir: "/one", Created: now.Add(time.Duration(i) * time.Minute)}
		if i == 3 {
			job.Dir = "/two"
		}
		job.Status = status
		db.Put(job, int64(10-i))
	}
	active := db.History(RunFilter{Active: true, ExcludeID: "1", Dir: "/one"})
	if len(active) != 1 || active[0].ID != "2" {
		t.Fatalf("wrong active history %v", active)
	}
	recent := db.History(RunFilter{Since: now.Add(2 * time.Minute), Trigger: "build"})
	if len(recent) != 2 || recent[0].ID != "3" || recent[1].ID != "2" {
		t.Fatalf("wrong recent history %v", recent)
	}
	if got := db.History(RunFilter{Trigger: "other"}); len(got) != 0 {
		t.Fatal(got)
	}
}
