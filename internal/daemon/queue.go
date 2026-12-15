package daemon

import (
	"bytes"
	"context"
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
	cancel context.CancelFunc
}

func (d *Daemon) dispatch() {
	defer clear(d.checkedForDispatch)
	if d.ctx.Err() != nil || d.runnableCount() >= d.cfg.Max {
		return
	}
	busy := map[string]bool{}
	for _, active := range d.active {
		busy[active.thread] = true
	}
	needed := d.waitingFor.threads()
	for _, job := range d.db.Queued() {
		if d.runnableCount() >= d.cfg.Max {
			return
		}
		if busy[job.Thread] {
			continue
		}
		if len(d.active) >= d.cfg.Max && !needed[job.Thread] {
			continue
		}
		if d.canStart(&job) {
			d.start(job)
			busy[job.Thread] = true
		}
	}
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
	d.active[job.ID] = &activeRun{thread: job.Thread, cancel: cancel}
	d.db.Atomic(func() {
		job.Start = time.Now().UTC()
		job.Cursor = d.db.Last()
		job.Status = "running"
		job.Turn = d.db.NextTurn(job.Thread)
		d.db.Put(job, 0)
	})
	cfg, secrets, input := d.cfg, d.secrets, d.stdin[job.ID]
	d.tasks.Go(func() {
		defer cancel()
		result := d.execute(ctx, job, cfg, secrets, input)
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.ctx.Err() != nil {
			return
		}
		d.db.Atomic(func() { d.finish(&job, result) })
		d.dispatch()
	})
}

func (d *Daemon) execute(ctx context.Context, job run.Job, cfg config.Config, secrets map[string]string, input *os.File) run.Result {
	if err := os.MkdirAll(filepath.Dir(output(job.ID, "stdout")), 0700); err != nil {
		return run.Refuse("output_error")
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
	}
	if input != nil {
		pipes.In = input
	} else if job.Input != nil {
		pipes.In = bytes.NewReader(job.Input)
	}
	return d.directories.Run(ctx, cfg, job, secrets, pipes)
}

func (d *Daemon) recordPID(job run.Job, pid int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	job.PID = pid
	d.db.Put(job, 0)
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
