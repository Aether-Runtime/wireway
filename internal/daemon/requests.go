package daemon

import (
	"fmt"
	"io"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/render"
	"github.com/Aether-Runtime/wireway/internal/run"
	"github.com/Aether-Runtime/wireway/internal/store"
)

func (d *Daemon) request(req *Request, stdin io.Reader) Frame {
	switch req.Op {
	case "reload":
		problems := d.reload(true)
		d.mu.Lock()
		defer d.mu.Unlock()
		defer d.dispatch()
		return reply(problems)
	case "triggers":
		d.reload(true)
	case "status", "test", "replay":
		d.reload(false)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.dispatch()
	switch req.Op {
	case "triggers":
		return d.triggerList()
	case "status":
		return d.status()
	case "test":
		return d.preview(*req)
	case "replay":
		return d.replay(req.ID)
	case "on":
		return d.register(*req)
	case "subs":
		return reply(d.subs())
	case "rm":
		if !d.db.RemoveSubscription(req.ID) {
			return problem(64, "unknown subscription")
		}
		return reply(req.ID)
	case "runs":
		return d.listRuns(*req)
	case "threads":
		return reply(d.db.Threads(req.Active))
	case "thread_close":
		return d.closeThread(req.ID)
	case "thread_reopen":
		return d.reopenThread(req.ID)
	case "thread_alias":
		return d.aliasThread(*req)
	case "run":
		return d.manual(req, stdin)
	case "cancel", "log", "wait":
		return d.control(*req)
	default:
		return problem(64, fmt.Sprintf("unknown operation %q", req.Op))
	}
}

func (d *Daemon) status() Frame {
	return reply(map[string]any{
		"daemon":            "running",
		"connections":       d.cfg.Identities,
		"stream":            d.stream,
		"gap":               d.db.Get("gap") == "true",
		"queued":            d.db.QueuedIDs(),
		"running":           len(d.active),
		"red":               d.red,
		"skipped_schedules": d.db.SkippedSchedules(),
		"config_error":      d.configError,
		"skipped_events":    d.db.SkippedEvents(),
	})
}

func (d *Daemon) triggerList() Frame {
	result := make([]map[string]string, 0, len(d.triggers))
	for _, spec := range d.triggers {
		status := "green"
		if d.red[spec.Name] != "" {
			status = "red"
		}
		result = append(result, map[string]string{
			"name":     spec.Name,
			"status":   status,
			"reason":   d.red[spec.Name],
			"last_run": d.db.LastRun(spec.Name),
		})
	}
	return reply(result)
}

func (d *Daemon) preview(req Request) Frame {
	raw := req.Event
	if raw == nil {
		raw = d.db.Event(req.ID)
	}
	var e event.Event
	if event.DecodeJSON(raw, &e) != nil {
		return problem(64, "invalid event")
	}
	for _, spec := range d.triggers {
		if spec.Name != req.Trigger {
			continue
		}
		if !d.matches(spec, e) {
			return reply(map[string]bool{"matches": false})
		}
		if spec.ExistingThread {
			if _, _, _, found, err := d.resolveThread(spec, e); err != nil || !found {
				return reply(map[string]bool{"matches": false})
			}
		}
		job, reason := d.prepare(spec, e, raw)
		if reason != "" {
			return problem(78, reason)
		}
		return d.previewJob(job)
	}
	return problem(64, "unknown trigger")
}

func (d *Daemon) previewJob(job run.Job) Frame {
	dir, _, err := render.Resolve(job.Dir, d.cfg.Roots)
	if err != nil {
		return problem(78, "bad_dir: "+badDirDetail(job.Dir, d.cfg.Roots))
	}
	job.Dir = dir
	if job.Spec.Lock != "" {
		lock, err := job.Context().Text(job.Spec.Lock)
		if err != nil {
			return problem(78, err.Error())
		}
		job.Lock = lock
	}
	plan, err := job.Plan()
	if err != nil {
		return problem(78, err.Error())
	}
	var checks []map[string]any
	for _, req := range plan.Requirements {
		if req.Kind == "check" {
			checks = append(checks, map[string]any{"check": req.Check.Source, "env": req.Check.Env})
		}
	}
	out := map[string]any{
		"matches":    true,
		"dir":        dir,
		"thread":     job.Thread,
		"checks":     checks,
		"run":        plan.Main.Source,
		"env":        plan.Main.Env,
		"ensure":     plan.Ensure.Source,
		"ensure_env": plan.Ensure.Env,
		"red":        d.red[job.Trigger],
	}
	if job.Lock != "" {
		out["lock"] = job.Lock
	}
	return reply(out)
}

func (d *Daemon) replay(id string) Frame {
	raw := d.db.Event(id)
	if len(raw) == 0 {
		return problem(64, "unknown event")
	}
	var err error
	d.db.Atomic(func() { err = d.ingest(raw, true) })
	if err != nil {
		return problem(64, err.Error())
	}
	return reply(id)
}

func (d *Daemon) register(req Request) Frame {
	var id string
	var err error
	d.db.Atomic(func() { id, err = d.subscribe(req.Sub, req.Parent, req.Since) })
	if err == render.ErrBadDir {
		return problem(78, "bad_dir: "+badDirDetail(req.Sub.Dir, d.cfg.Roots))
	}
	if err != nil {
		return problem(64, err.Error())
	}
	return reply(id)
}

func parseSince(value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	if duration, err := time.ParseDuration(value); err == nil {
		return time.Now().Add(-duration), nil
	}
	if at, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return at, nil
	}
	return time.Parse(time.DateOnly, value)
}

func (d *Daemon) listRuns(req Request) Frame {
	since, err := parseSince(req.Since)
	if err != nil {
		return problem(64, "invalid --since")
	}
	if req.Dir != "" {
		rawDir := req.Dir
		req.Dir, err = render.Canonical(req.Dir)
		if err != nil {
			return problem(78, "bad_dir: invalid directory "+rawDir)
		}
	}
	jobs := d.db.History(store.RunFilter{
		Trigger: req.Trigger, Since: since,
		Active: req.Active, ExcludeID: req.Parent, Dir: req.Dir,
	})
	if req.Count {
		return reply(len(jobs))
	}
	return reply(jobs)
}

func (d *Daemon) closeThread(idOrKey string) Frame {
	var thread store.Thread
	var ok bool
	d.db.Atomic(func() {
		thread, ok = d.db.SetThreadStatus(idOrKey, "closed")
		if !ok {
			return
		}
		for _, active := range d.active {
			if active.thread == thread.ID {
				active.cancel()
			}
		}
		for _, q := range d.db.Queued() {
			if q.Thread == thread.ID {
				d.finish(&q, run.Canceled())
			}
		}
	})
	if !ok {
		return problem(64, "unknown thread")
	}
	return reply(thread)
}

func (d *Daemon) reopenThread(idOrKey string) Frame {
	var thread store.Thread
	var ok bool
	d.db.Atomic(func() {
		thread, ok = d.db.SetThreadStatus(idOrKey, "open")
	})
	if !ok {
		return problem(64, "unknown thread")
	}
	return reply(thread)
}

func (d *Daemon) aliasThread(req Request) Frame {
	target := req.Thread
	if target == "" && req.Parent != "" {
		parent := d.db.Job(req.Parent)
		if parent.Status != "running" {
			return problem(64, "inactive parent")
		}
		target = parent.Thread
	}
	if target == "" {
		return problem(64, "--thread required outside a run")
	}
	if req.ID == "" {
		return problem(64, "alias key required")
	}
	var thread store.Thread
	var ok bool
	d.db.Atomic(func() {
		thread, ok = d.db.AliasThread(target, req.ID)
	})
	if !ok {
		return problem(64, "unknown thread")
	}
	return reply(thread)
}
