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

const maxChainDepth = 8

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

func (d *Daemon) prepare(t trigger.Trigger, e event.Event, raw []byte) (run.Job, string) {
	j := run.Job{Trigger: t.Name, Spec: t, Cause: e.ID, Input: raw, Depth: depth(e)}
	ctx := render.Context{Event: e}
	if t.Thread == "" {
		j.Thread = uuid.NewString()
	} else {
		key, err := ctx.Text(t.Thread)
		if err != nil {
			j.Thread = uuid.NewString()
			return j, err.Error()
		}
		j.Thread = keyedThread(key)
	}
	ctx.Thread = j.Thread
	if t.Dir == "" {
		j.Default = true
		j.Dir = filepath.Join(d.cfg.Roots[0], t.Name)
	} else {
		var err error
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
		if !d.ready(spec) {
			d.db.MarkSkipped(e.ID, "trigger_red")
			continue
		}
		job, reason := d.prepare(spec, e, raw)
		d.enqueue(&job, order, reason)
		d.checkedForDispatch[job.ID] = true
	}
}

func (d *Daemon) matches(spec trigger.Trigger, e event.Event) bool {
	return match.Trigger(e, spec.Name, spec.On, spec.Match, d.cfg.Identities[e.Source])
}

func badDirDetail(dir string, roots []string) string {
	return fmt.Sprintf("%s is outside configured roots (%s)", dir, strings.Join(roots, ", "))
}

func (d *Daemon) enqueue(j *run.Job, order int64, reason string) {
	j.ID = event.ID("run")
	j.Created = time.Now().UTC()
	j.Status = "queued"
	if j.Depth > maxChainDepth {
		reason = "chain_too_deep"
	}
	var detail string
	if reason == "" {
		dir, root, err := render.Resolve(j.Dir, d.cfg.Roots)
		if err != nil {
			reason = "bad_dir"
			detail = badDirDetail(j.Dir, d.cfg.Roots)
		} else {
			j.Dir = dir
			j.Root = root
		}
	}
	d.db.Put(*j, order)
	if reason != "" {
		d.finish(j, run.RefuseDetail(reason, detail))
	}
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
