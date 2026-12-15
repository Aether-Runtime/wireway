package daemon

import (
	"fmt"
	"os"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/store"
	"github.com/Aether-Runtime/wireway/internal/trigger"
)

func (d *Daemon) schedules(now time.Time) {
	for _, spec := range d.triggers {
		if spec.Schedule != nil {
			d.schedule(spec.Name, *spec.Schedule, now)
		}
	}
}

func (d *Daemon) schedule(name string, s trigger.Schedule, now time.Time) {
	key := "clock:" + name + ":" + string(store.JSON(s))
	last, _ := time.Parse(time.RFC3339Nano, d.db.Get(key))
	data := event.Data{"trigger": name}
	if !s.At.IsZero() {
		if !last.IsZero() || now.Before(s.At) {
			return
		}
		data["at"] = s.At.UTC().Format(time.RFC3339)
	} else {
		if last.IsZero() {
			d.db.Set(key, now.Format(time.RFC3339Nano))
			return
		}
		occurrences := dueCount(s, last, now)
		if occurrences == 0 {
			return
		}
		if occurrences > 1 {
			summary := fmt.Sprintf("%s: %d before %s", name, occurrences-1, now.Format(time.RFC3339))
			d.db.Set("skipped:"+name, summary)
		}
		data["cron"] = s.Cron
	}
	d.db.Set(key, now.Format(time.RFC3339Nano))
	fmt.Fprintf(os.Stderr, "wireway: schedule fired %s\n", name)
	fired := event.New("schedule.fired", "schedule:"+name, data)
	d.ingest(store.JSON(fired), false)
}

func dueCount(s trigger.Schedule, last, now time.Time) int {
	plan, err := s.CronSpec()
	if err != nil {
		return 0
	}
	count := 0
	for next := plan.Next(last); !next.IsZero() && !next.After(now); next = plan.Next(next) {
		count++
	}
	return count
}
