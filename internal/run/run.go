package run

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Aether-Runtime/wireway/internal/check"
)

type execution struct {
	ctx     context.Context
	config  check.Config
	job     Job
	plan    Plan
	env     []string
	pipes   IO
	secrets map[string]string
}

func (dirs *Directories) Run(parent context.Context, config check.Config, job Job, secrets map[string]string, pipes IO) Result {
	ctx := parent
	if duration, err := time.ParseDuration(job.Spec.Limits.Time); err == nil && duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, duration)
		defer cancel()
	}
	plan, err := job.Plan()
	if err != nil {
		return Refuse(err.Error())
	}
	task := execution{
		ctx: ctx, config: config, job: job,
		plan: plan, env: job.Environment(config, secrets),
		secrets: secrets, pipes: pipes,
	}
	result := task.run(dirs)
	switch ctx.Err() {
	case context.DeadlineExceeded:
		return Result{Status: "limited", Code: 124, Reason: "limited"}
	case context.Canceled:
		return Canceled()
	}
	return result
}

func Canceled() Result {
	return Result{Status: "failed", Code: 143, Reason: "exit_nonzero", Detail: "canceled"}
}

func (e *execution) run(dirs *Directories) Result {
	if reason := dirs.prepare(e.ctx, e.job.Dir, e.ensureDirectory); reason != "" {
		return Refuse(reason)
	}
	if !e.validDirectory() {
		return Refuse("bad_dir")
	}
	if failures := e.unmetRequirements(); len(failures) > 0 {
		result := Refuse("requirement_failed")
		result.Detail = strings.Join(failures, ", ")
		return result
	}
	if !e.validDirectory() {
		return Refuse("bad_dir")
	}
	code := execute(e.ctx, e.config, e.job.Dir, e.env, e.plan.Main, e.pipes)
	if code != 0 {
		return Result{Status: "failed", Code: code, Reason: "exit_nonzero"}
	}
	return Result{Status: "done"}
}

func (e *execution) auxiliary(dir string, cmd Command) int {
	pipes := e.pipes
	pipes.In = bytes.NewReader(e.job.Input)
	return execute(e.ctx, e.config, dir, e.env, cmd, pipes)
}

func (e *execution) unmetRequirements() []string {
	var failed []string
	for _, req := range e.plan.Requirements {
		if !e.satisfies(req) {
			failed = append(failed, req.Kind+" "+req.Value)
		}
	}
	return failed
}

func (e *execution) satisfies(req Requirement) bool {
	switch req.Kind {
	case "file":
		_, err := os.Stat(filepath.Join(e.job.Dir, req.Value))
		return err == nil
	case "secret":
		_, ok := e.secrets[req.Value]
		return ok
	case "check":
		return e.auxiliary(e.job.Dir, req.Check) == 0
	}
	return false
}
