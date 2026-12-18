package run

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/render"
	"github.com/Aether-Runtime/wireway/internal/trigger"
)

type Result struct {
	Status string `json:"status"`
	Code   int    `json:"exit_code"`
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func (r Result) Exit() int {
	switch r.Status {
	case "done":
		return 0
	case "lost":
		return 75
	case "limited":
		return 124
	case "refused":
		return 78
	}
	return 1
}

func Refuse(reason string) Result { return Result{Status: "refused", Reason: reason, Code: 78} }

func RefuseDetail(reason, detail string) Result {
	return Result{Status: "refused", Reason: reason, Detail: detail, Code: 78}
}

type Job struct {
	ID        string          `json:"id"`
	Thread    string          `json:"thread"`
	ThreadKey string          `json:"thread_key,omitempty"`
	Lock      string          `json:"lock,omitempty"`
	Turn      int             `json:"turn"`
	Dir       string          `json:"dir"`
	Root      string          `json:"root,omitempty"`
	Default   bool            `json:"default,omitempty"`
	Trigger   string          `json:"trigger,omitempty"`
	Sub       string          `json:"subscription,omitempty"`
	Cause     string          `json:"cause"`
	Causes    []string        `json:"causes,omitempty"`
	Depth     int             `json:"depth"`
	Created   time.Time       `json:"created,omitzero"`
	ReadyAt   time.Time       `json:"ready_at,omitzero"`
	Start     time.Time       `json:"started,omitzero"`
	End       time.Time       `json:"ended,omitzero"`
	Cursor    int64           `json:"cursor"`
	Spec      trigger.Trigger `json:"spec"`
	Args      []string        `json:"args,omitempty"`
	Input     []byte          `json:"event,omitempty"`
	Batch     [][]byte        `json:"batch,omitempty"`
	Term      string          `json:"term,omitempty"`
	PID       int             `json:"pid,omitempty"`
	Result
}

func (j Job) Event() (e event.Event) {
	if j.Input != nil {
		event.DecodeJSON(j.Input, &e)
	}
	return
}

func (j Job) Context() render.Context {
	return render.Context{Event: j.Event(), Dir: j.Dir, Thread: j.Thread, ThreadDir: j.Dir}
}

func (j Job) Environment(c config.Config, secrets map[string]string) []string {
	env := map[string]string{
		"SHELL":               c.Shell,
		"PATH":                c.EffectivePath(),
		"WIREWAY_RUN":         j.ID,
		"WIREWAY_THREAD":      j.Thread,
		"WIREWAY_THREAD_TURN": fmt.Sprint(j.Turn),
		"WIREWAY_DIR":         j.Dir,
		"WIREWAY_SOCKET":      config.Socket(),
		"WIREWAY_DEPTH":       fmt.Sprint(j.Depth),
	}
	for _, k := range []string{"HOME", "LOGNAME", "USER", "LANG", "LC_ALL", "TMPDIR", "TZ"} {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	if j.Term != "" {
		env["TERM"] = j.Term
	}
	if j.Trigger != "" {
		env["WIREWAY_TRIGGER"] = j.Trigger
	}
	if j.Sub != "" {
		env["WIREWAY_SUB"] = j.Sub
	}
	if e := j.Event(); e.ID != "" {
		env["WIREWAY_EVENT_ID"] = e.ID
		env["WIREWAY_SUBJECT"] = e.Subject
	}
	if len(j.Input) > 0 {
		count := 1
		if len(j.Batch) > 1 {
			count = len(j.Batch)
		}
		env["WIREWAY_BATCH_COUNT"] = fmt.Sprint(count)
		env["WIREWAY_EVENTS_FILE"] = filepath.Join(config.State(), "runs", j.ID, "events.jsonl")
	}
	for _, req := range j.Spec.Requires {
		if k := req["secret"]; k != "" {
			if s, ok := secrets[k]; ok {
				env[k] = s
			}
		}
	}
	var out []string
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

func (j Job) Active() bool { return j.Status == "running" || j.Status == "queued" }

func (j Job) CompletionEvent(tail string) event.Event {
	kind := "wireway.run.finished"
	fields := event.Data{
		"run":         j.ID,
		"dir":         j.Dir,
		"thread":      j.Thread,
		"status":      j.Status,
		"exit_code":   j.Code,
		"cause":       j.Cause,
		"depth":       j.Depth,
		"output_tail": tail,
	}
	if j.Trigger != "" {
		fields["trigger"] = j.Trigger
	}
	if j.Sub != "" {
		fields["subscription"] = j.Sub
	}
	if j.Status != "done" {
		kind = "wireway.run.failed"
		fields["reason"] = j.Reason
	}
	completed := event.New(kind, "wireway:"+j.ID, fields)
	return completed
}
