package daemon

import (
	"io"
	"os"

	"github.com/Aether-Runtime/wireway/internal/run"
)

func (d *Daemon) manual(req *Request, stdin io.Reader) Frame {
	if len(req.Args) == 0 {
		return problem(64, "missing command")
	}
	parent := d.db.Job(req.Parent)
	threadID := Thread(req.Thread)
	if req.Thread != "" {
		if aliased := d.db.ResolveAlias(req.Thread); aliased != "" {
			threadID = aliased
		}
	}
	job := run.Job{
		Args: req.Args, Thread: threadID, ThreadKey: req.Thread, Dir: req.Dir,
		Cause: "manual", Term: req.Term,
	}
	job.Spec.Ensure = req.Ensure
	if req.Parent != "" {
		if parent.Status != "running" {
			return problem(64, "inactive parent")
		}
		job.Cause = parent.ID
		job.Depth = parent.Depth + 1
	}
	reason := d.manualRefusal(parent, job, req.Detach)
	d.db.Atomic(func() { d.enqueue(&job, d.nextManualOrder(), reason) })
	req.ID = job.ID
	if job.Status != "queued" {
		return Frame{}
	}
	if req.Detach {
		return reply(job.ID)
	}
	if err := d.attach(job.ID, stdin); err != nil {
		d.cancel(job.ID)
		return problem(75, err.Error())
	}
	if parent.ID != "" {
		d.waitingFor.add(parent.ID, job)
		if parent.Thread == job.Thread {
			d.start(job)
		}
	}
	return Frame{}
}

func (d *Daemon) manualRefusal(parent, job run.Job, detach bool) string {
	if len(d.hostProblems()) > 0 {
		return "requirement_failed"
	}
	if detach || parent.ID == "" || parent.Thread == job.Thread {
		return ""
	}
	if d.wouldCreateWaitCycle(parent.ID, job) {
		return "wait_cycle"
	}
	return ""
}

func (d *Daemon) attach(id string, stdin io.Reader) error {
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	d.stdin[id] = reader
	go func() {
		defer writer.Close()
		io.Copy(writer, stdin)
	}()
	return nil
}

func (d *Daemon) control(req Request) Frame {
	job := d.db.Job(req.ID)
	if job.ID == "" {
		return problem(64, "unknown run")
	}
	if req.Op == "cancel" {
		d.cancel(req.ID)
		return reply(req.ID)
	}
	if req.Op == "wait" && d.active[req.Parent] != nil && job.Active() {
		if d.wouldCreateWaitCycle(req.Parent, job) {
			return problem(78, "wait_cycle")
		}
		d.waitingFor.add(req.Parent, job)
	}
	return Frame{}
}
