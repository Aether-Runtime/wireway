package daemon

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/Aether-Runtime/wireway/internal/check"
	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/run"
	"github.com/Aether-Runtime/wireway/internal/trigger"
)

type activeRun struct {
	thread string
	lock   string
	cancel context.CancelFunc
}

func (d *Daemon) dispatch() {
	defer clear(d.checkedForDispatch)
	if d.ctx.Err() != nil || d.runnableCount() >= d.cfg.Max {
		return
	}
	busyThreads := map[string]bool{}
	busyLocks := map[string]bool{}
	for _, active := range d.active {
		busyThreads[active.thread] = true
		if active.lock != "" {
			busyLocks[active.lock] = true
		}
	}
	needed := d.waitingFor.threads()
	now := time.Now().UTC()
	for _, job := range d.db.Queued() {
		if d.runnableCount() >= d.cfg.Max {
			return
		}
		if busyThreads[job.Thread] || (job.Lock != "" && busyLocks[job.Lock]) {
			continue
		}
		if !job.ReadyAt.IsZero() && now.Before(job.ReadyAt) {
			busyThreads[job.Thread] = true
			continue
		}
		if len(d.active) >= d.cfg.Max && !needed[job.Thread] {
			continue
		}
		if d.canStart(&job) {
			d.start(job)
			busyThreads[job.Thread] = true
			if job.Lock != "" {
				busyLocks[job.Lock] = true
			}
		}
	}
}

func (d *Daemon) scheduleDispatch(at time.Time) {
	delay := time.Until(at)
	if delay <= 0 {
		return
	}
	d.tasks.Go(func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-d.ctx.Done():
			return
		case <-timer.C:
		}
		d.mu.Lock()
		d.dispatch()
		d.mu.Unlock()
	})
}

func (d *Daemon) canStart(job *run.Job) bool {
	if job.Sub != "" && !config.Exists(job.Dir) {
		d.db.Atomic(func() {
			d.db.RemoveSubscription(job.Sub)
			d.finish(job, run.Refuse("dir_missing"))
		})
		return false
	}
	if job.Trigger != "" && !d.checkedForDispatch[job.ID] && !d.queuedTriggerReady(job.Spec) {
		d.db.Atomic(func() {
			d.db.MarkSkipped(job.Cause, "trigger_red")
			d.finish(job, run.Refuse("trigger_red"))
		})
		return false
	}
	if job.Trigger != "" || job.Sub != "" {
		thread, _ := d.db.Thread(job.Thread)
		if thread.Status == "closed" {
			d.db.Atomic(func() {
				d.finish(job, run.RefuseDetail("thread_closed", "thread "+job.Thread+" is closed (reopen with wireway threads reopen)"))
			})
			return false
		}
		if job.Spec.Limits.Turns > 0 && thread.Turn >= job.Spec.Limits.Turns {
			d.db.Atomic(func() {
				d.finish(job, run.RefuseDetail("turn_limit", fmt.Sprintf("thread reached limit of %d turns", job.Spec.Limits.Turns)))
			})
			return false
		}
	}
	return true
}

func (d *Daemon) queuedTriggerReady(snapshot trigger.Trigger) bool {
	for _, current := range d.triggers {
		if current.Name != snapshot.Name {
			continue
		}
		if slices.Equal(current.On, snapshot.On) && slices.EqualFunc(current.Requires, snapshot.Requires, maps.Equal) {
			return d.ready(current)
		}
	}
	return len(d.hostProblems()) == 0 && len(check.Trigger(d.cfg, snapshot, d.secrets)) == 0
}

func (d *Daemon) runnableCount() int {
	return len(d.active) - len(d.waitingFor)
}

func (d *Daemon) start(job run.Job) {
	ctx, cancel := context.WithCancel(d.ctx)
	d.active[job.ID] = &activeRun{thread: job.Thread, lock: job.Lock, cancel: cancel}
	d.db.Atomic(func() {
		job.Start = time.Now().UTC()
		job.Cursor = d.db.Last()
		job.Status = "running"
		d.db.RecordThread(job.Thread, job.ThreadKey, job.Dir, job.Trigger, job.ID)
		d.db.Put(job, 0)
	})
	cfg, secrets, input := d.cfg, d.secrets, d.stdin[job.ID]
	d.tasks.Go(func() {
		defer cancel()
		result := d.execute(ctx, &job, cfg, secrets, input)
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.ctx.Err() != nil {
			return
		}
		d.db.Atomic(func() { d.finish(&job, result) })
		d.dispatch()
	})
}

func (d *Daemon) execute(ctx context.Context, job *run.Job, cfg config.Config, secrets map[string]string, input *os.File) run.Result {
	if err := os.MkdirAll(filepath.Dir(output(job.ID, "stdout")), 0700); err != nil {
		return run.Refuse("output_error")
	}
	if len(job.Input) > 0 {
		var buf bytes.Buffer
		if len(job.Batch) > 1 {
			for _, item := range job.Batch {
				buf.Write(bytes.TrimSpace(item))
				buf.WriteByte('\n')
			}
		} else {
			buf.Write(bytes.TrimSpace(job.Input))
			buf.WriteByte('\n')
		}
		if err := os.WriteFile(output(job.ID, "events.jsonl"), buf.Bytes(), 0600); err != nil {
			return run.Refuse("output_error")
		}
	}
	stdout, err := os.OpenFile(output(job.ID, "stdout"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return run.Refuse("output_error")
	}
	defer stdout.Close()
	stderr, err := os.OpenFile(output(job.ID, "stderr"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return run.Refuse("output_error")
	}
	defer stderr.Close()
	pipes := run.IO{
		Out: stdout, Err: stderr,
		PID: func(pid int) { d.recordPID(job, pid) },
		OnStart: func() int { return d.beginTurn(job) },
	}
	if input != nil {
		pipes.In = input
	} else if job.Input != nil {
		pipes.In = bytes.NewReader(job.Input)
	}
	return d.directories.Run(ctx, cfg, *job, secrets, pipes)
}

func (d *Daemon) beginTurn(job *run.Job) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.db.Atomic(func() {
		job.Turn = d.db.NextTurn(job.Thread)
		d.db.Put(*job, 0)
	})
	return job.Turn
}

func (d *Daemon) recordPID(job *run.Job, pid int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	job.PID = pid
	d.db.Put(*job, 0)
}

func (d *Daemon) cancel(id string) {
	if active := d.active[id]; active != nil {
		active.cancel()
	} else if j := d.db.Job(id); j.Status == "queued" {
		d.db.Atomic(func() {
			d.finish(&j, run.Canceled())
		})
	}
}
