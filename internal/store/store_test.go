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

// Records written before trigger.Trigger had json tags used Go field names
// for the spec. Keys match tags case-insensitively, so they still load.
func TestRecordLoadsGoCasedSpec(t *testing.T) {
	db := journal(t)
	record := `{"id":"run_1","thread":"T","turn":1,"dir":"/w","cause":"evt_1","depth":0,"cursor":0,` +
		`"spec":{"Name":"review","On":["github.pull_request.opened"],"Match":{"repo":"acme/web"},"Dir":"/w","Run":"claude","Ensure":"",` +
		`"Requires":[{"secret":"API_KEY"}],"Thread":"{repo}","Schedule":{"Cron":"0 9 * * *","TZ":"UTC","At":"0001-01-01T00:00:00Z"},"Limits":{"Time":"45m"}},` +
		`"status":"queued","exit_code":0}`
	db.exec("INSERT INTO runs(id,status,ord,record,created) VALUES('run_1','queued',1,?,1)", record)
	spec := db.Job("run_1").Spec
	if spec.Name != "review" || spec.Requires[0]["secret"] != "API_KEY" || spec.Limits.Time != "45m" || spec.Schedule.TZ != "UTC" || spec.Match["repo"] != "acme/web" {
		t.Fatalf("lost spec fields: %+v", spec)
	}
	if queued := db.Queued(); len(queued) != 1 || queued[0].Spec.Limits.Time != "45m" {
		t.Fatalf("queued %+v", queued)
	}
}

func TestRecordRejectsUnknownKeys(t *testing.T) {
	db := journal(t)
	db.Put(run.Job{ID: "run_1", Result: run.Result{Status: "done"}}, 1)
	if err := db.CheckRuns(); err != nil {
		t.Fatal(err)
	}
	db.exec(`UPDATE runs SET record=json_set(CAST(record AS TEXT),'$.spec.timeout','45m') WHERE id='run_1'`)
	want := `load runs record run_1: json: unknown field "timeout"`
	if err := db.CheckRuns(); err == nil || err.Error() != want {
		t.Fatalf("CheckRuns: %v, want %s", err, want)
	}
	defer func() {
		if message := fmt.Sprint(recover()); message != "wireway journal: "+want {
			t.Fatalf("panic %q", message)
		}
	}()
	db.History(RunFilter{})
}

func TestThreadsLifecycle(t *testing.T) {
	db := journal(t)
	db.RecordThread("tid-1", "acme/web#10", "/w/10", "pr-chat", "run_1")
	if turn := db.NextTurn("tid-1"); turn != 1 {
		t.Fatalf("expected turn 1, got %d", turn)
	}
	if turn := db.NextTurn("tid-1"); turn != 2 {
		t.Fatalf("expected turn 2, got %d", turn)
	}
	th, ok := db.Thread("acme/web#10")
	if !ok || th.ID != "tid-1" || th.Turn != 2 || th.Status != "open" || th.Dir != "/w/10" {
		t.Fatalf("unexpected thread by key: %+v ok=%v", th, ok)
	}
	closed, ok := db.SetThreadStatus("acme/web#10", "closed")
	if !ok || closed.Status != "closed" {
		t.Fatalf("close failed: %+v ok=%v", closed, ok)
	}
	if open := db.Threads(true); len(open) != 0 {
		t.Fatalf("expected 0 open threads, got %+v", open)
	}
	if all := db.Threads(false); len(all) != 1 || all[0].Status != "closed" {
		t.Fatalf("expected 1 closed thread, got %+v", all)
	}
	reopened, ok := db.SetThreadStatus("tid-1", "open")
	if !ok || reopened.Status != "open" {
		t.Fatalf("reopen failed: %+v ok=%v", reopened, ok)
	}
	aliased, ok := db.AliasThread("acme/web#10", "github:acme/web#130")
	if !ok || len(aliased.Aliases) != 1 || aliased.Aliases[0] != "github:acme/web#130" {
		t.Fatalf("alias failed: %+v ok=%v", aliased, ok)
	}
	if resolved := db.ResolveAlias("github:acme/web#130"); resolved != "tid-1" {
		t.Fatalf("ResolveAlias = %q, want tid-1", resolved)
	}
	byAlias, ok := db.Thread("github:acme/web#130")
	if !ok || byAlias.ID != "tid-1" || byAlias.Dir != "/w/10" {
		t.Fatalf("Thread by alias = %+v ok=%v", byAlias, ok)
	}
	if _, ok := db.SetThreadStatus("missing", "closed"); ok {
		t.Fatal("expected unknown thread close to fail")
	}
}
