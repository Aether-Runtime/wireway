package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/match"
	"github.com/Aether-Runtime/wireway/internal/render"
	"github.com/Aether-Runtime/wireway/internal/run"
	"github.com/Aether-Runtime/wireway/internal/store"
	"github.com/Aether-Runtime/wireway/internal/trigger"
)

const (
	maxChainDepth  = 8
	maxBatchEvents = 100
)

var namespace = uuid.MustParse("0d8a6c5e-7b1f-4c3a-9e2d-5f4b3a2c1d0e")

func Thread(key string) string {
	if key == "" {
		return uuid.NewString()
	}
	if id, e := uuid.Parse(key); e == nil {
		return id.String()
	}
	return keyedThread(key)
}

func keyedThread(key string) string {
	return uuid.NewSHA1(namespace, []byte(key)).String()
}

func depth(e event.Event) int {
	if strings.HasPrefix(e.Type, "wireway.run.") {
		number, _ := e.Data["depth"].(json.Number)
		n, _ := number.Int64()
		return int(n) + 1
	}
	return 0
}

func (d *Daemon) resolveThread(t trigger.Trigger, e event.Event) (threadID, key string, existing store.Thread, found bool, err error) {
	if t.Thread == "" {
		return uuid.NewString(), "", store.Thread{}, false, nil
	}
	key, err = render.Context{Event: e}.Text(t.Thread)
	if err != nil {
		return uuid.NewString(), "", store.Thread{}, false, err
	}
	if aliased := d.db.ResolveAlias(key); aliased != "" {
		threadID = aliased
	} else {
		threadID = keyedThread(key)
	}
	existing, found = d.db.Thread(threadID)
	return threadID, key, existing, found, nil
}

func (d *Daemon) prepare(t trigger.Trigger, e event.Event, raw []byte) (run.Job, string) {
	j := run.Job{Trigger: t.Name, Spec: t, Cause: e.ID, Input: raw, Depth: depth(e)}
	threadID, key, existing, _, err := d.resolveThread(t, e)
	j.Thread = threadID
	j.ThreadKey = key
	if err != nil {
		return j, err.Error()
	}
	ctx := render.Context{Event: e, Thread: j.Thread, ThreadDir: existing.Dir}
	if t.Dir == "" {
		j.Default = true
		j.Dir = filepath.Join(d.cfg.Roots[0], t.Name)
	} else {
		j.Dir, err = ctx.Directory(t.Dir)
		if err != nil {
			return j, err.Error()
		}
	}
	return j, ""
}

func eventOrder(seq int64) int64 { return seq * 2 }

func (d *Daemon) nextManualOrder() int64 { return eventOrder(d.db.Last()) + 1 }

func (d *Daemon) ingest(raw []byte, replay bool) error {
	var e event.Event
	if err := event.DecodeJSON(raw, &e); err != nil || e.ID == "" || e.Type == "" || e.Data == nil {
		return fmt.Errorf("invalid event")
	}
	if !replay && !d.db.AppendEvent(e.ID, raw) {
		return nil
	}
	if e.Actor.Self {
		return nil
	}
	seq := d.db.Last()
	order := eventOrder(seq)
	if replay {
		order = d.nextManualOrder()
		d.db.MarkSkipped(e.ID, "")
	}
	d.matchTriggers(e, raw, order)
	for _, s := range d.subs() {
		d.deliver(s, e, raw, seq)
	}
	return nil
}

func (d *Daemon) matchTriggers(e event.Event, raw []byte, order int64) {
	for _, spec := range d.triggers {
		if !d.matches(spec, e) {
			continue
		}
		if spec.ExistingThread {
			if _, _, _, found, err := d.resolveThread(spec, e); err != nil || !found {
				continue
			}
		}
		if !d.ready(spec) {
			d.db.MarkSkipped(e.ID, "trigger_red")
			continue
		}
		job, reason := d.prepare(spec, e, raw)
		d.enqueuePolicy(&job, spec, order, reason)
		d.checkedForDispatch[job.ID] = true
	}
}

func (d *Daemon) matches(spec trigger.Trigger, e event.Event) bool {
	return match.Trigger(e, spec.Name, spec.On, spec.Match, d.cfg.Identities[e.Source])
}

func badDirDetail(dir string, roots []string) string {
	return fmt.Sprintf("%s is outside configured roots (%s)", dir, strings.Join(roots, ", "))
}

func (d *Daemon) resolveJob(j *run.Job, reason string) (string, string) {
	if j.Depth > maxChainDepth {
		reason = "chain_too_deep"
	}
	if reason != "" {
		return reason, ""
	}
	dir, root, err := render.Resolve(j.Dir, d.cfg.Roots)
	if err != nil {
		return "bad_dir", badDirDetail(j.Dir, d.cfg.Roots)
	}
	j.Dir = dir
	j.Root = root
	if j.Spec.Lock != "" {
		lock, err := j.Context().Text(j.Spec.Lock)
		if err != nil {
			return err.Error(), ""
		}
		j.Lock = lock
	}
	return "", ""
}

func (d *Daemon) enqueuePolicy(j *run.Job, spec trigger.Trigger, order int64, reason string) {
	reason, detail := d.resolveJob(j, reason)
	if reason != "" {
		d.enqueueRefused(j, order, reason, detail)
		return
	}
	thread, _ := d.db.Thread(j.Thread)
	if thread.Status == "closed" {
		d.enqueueRefused(j, order, "thread_closed", "thread "+j.Thread+" is closed (reopen with wireway threads reopen)")
		return
	}
	if spec.Limits.Turns > 0 && thread.Turn >= spec.Limits.Turns {
		d.enqueueRefused(j, order, "turn_limit", fmt.Sprintf("thread reached limit of %d turns", spec.Limits.Turns))
		return
	}
	now := time.Now().UTC()
	debounce := spec.DebounceDuration()
	var readyAt time.Time
	if debounce > 0 {
		readyAt = now.Add(debounce)
	}
	if spec.OnBusy == "cancel" {
		for _, active := range d.active {
			if active.thread == j.Thread {
				active.cancel()
			}
		}
	}
	if d.coalesceQueued(j, spec, now, readyAt) {
		d.db.RecordThread(j.Thread, j.ThreadKey, j.Dir, j.Trigger, j.ID)
		if !readyAt.IsZero() {
			d.scheduleDispatch(readyAt)
		}
		return
	}
	j.ID = event.ID("run")
	j.Created = now
	j.ReadyAt = readyAt
	j.Status = "queued"
	d.db.Put(*j, order)
	d.db.RecordThread(j.Thread, j.ThreadKey, j.Dir, j.Trigger, j.ID)
	if !readyAt.IsZero() {
		d.scheduleDispatch(readyAt)
	}
}

func (d *Daemon) coalesceQueued(j *run.Job, spec trigger.Trigger, now, readyAt time.Time) bool {
	if j.Trigger == "" {
		return false
	}
	coalesceAny := spec.OnBusy == "coalesce" || spec.OnBusy == "cancel"
	coalesceDebouncing := spec.DebounceDuration() > 0
	if !coalesceAny && !coalesceDebouncing {
		return false
	}
	queued := d.db.Queued()
	for i := len(queued) - 1; i >= 0; i-- {
		existing := queued[i]
		if existing.Thread != j.Thread || existing.Trigger != j.Trigger || existing.Sub != "" {
			continue
		}
		if !coalesceAny && (existing.ReadyAt.IsZero() || !now.Before(existing.ReadyAt)) {
			continue
		}
		if len(existing.Causes) == 0 && existing.Cause != "" {
			existing.Causes = []string{existing.Cause}
			existing.Batch = [][]byte{existing.Input}
		}
		existing.Causes = append(existing.Causes, j.Cause)
		existing.Batch = append(existing.Batch, j.Input)
		if len(existing.Causes) > maxBatchEvents {
			existing.Causes = existing.Causes[len(existing.Causes)-maxBatchEvents:]
			existing.Batch = existing.Batch[len(existing.Batch)-maxBatchEvents:]
		}
		existing.Cause = j.Cause
		existing.Input = j.Input
		existing.Dir = j.Dir
		existing.Root = j.Root
		existing.Lock = j.Lock
		existing.Default = j.Default
		existing.Spec = j.Spec
		existing.Depth = j.Depth
		existing.Created = now
		existing.ReadyAt = readyAt
		if j.ThreadKey != "" {
			existing.ThreadKey = j.ThreadKey
		}
		d.db.Put(existing, 0)
		*j = existing
		return true
	}
	return false
}

func (d *Daemon) enqueueRefused(j *run.Job, order int64, reason, detail string) {
	j.ID = event.ID("run")
	j.Created = time.Now().UTC()
	j.Status = "queued"
	d.db.Put(*j, order)
	d.finish(j, run.RefuseDetail(reason, detail))
}

func (d *Daemon) enqueue(j *run.Job, order int64, reason string) {
	reason, detail := d.resolveJob(j, reason)
	if reason != "" {
		d.enqueueRefused(j, order, reason, detail)
		return
	}
	j.ID = event.ID("run")
	j.Created = time.Now().UTC()
	j.Status = "queued"
	d.db.Put(*j, order)
}

func (d *Daemon) finish(j *run.Job, result run.Result) {
	j.PID = 0
	j.Result = result
	j.End = time.Now().UTC()
	d.db.Put(*j, 0)
	delete(d.active, j.ID)
	if in := d.stdin[j.ID]; in != nil {
		in.Close()
		delete(d.stdin, j.ID)
	}
	d.waitingFor.removeRun(j.ID)
	if j.Depth > maxChainDepth {
		return
	}
	completed := j.CompletionEvent(tail(output(j.ID, "stdout")))
	d.ingest(store.JSON(completed), false)
}

func output(id, stream string) string { return filepath.Join(config.State(), "runs", id, stream) }

func tail(path string) string {
	const tailSize = 4096
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return ""
	}
	start := max(0, info.Size()-tailSize)
	buf := make([]byte, tailSize)
	n, _ := file.ReadAt(buf, start)
	return string(buf[:n])
}
