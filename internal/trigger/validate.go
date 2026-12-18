package trigger

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/match"
	"github.com/Aether-Runtime/wireway/internal/render"
)

type validator struct {
	path            string
	lines           []string
	startLine       int
	multi           bool
	skipUnknownKeys bool
	kinds           []string
	clock           *Schedule
	problems        []Problem
}

func (v *validator) report(key, message string) {
	line := v.startLine + 1
	for i := v.startLine; i < len(v.lines); i++ {
		if i > v.startLine && v.multi && isTriggerHeader(v.lines[i]) {
			break
		}
		name, _, _ := strings.Cut(v.lines[i], "=")
		if strings.Trim(name, " \t[]") == key {
			line = i + 1
			break
		}
	}
	v.problems = append(v.problems, Problem{v.path, line, "error", message})
}

func (v *validator) validate(spec Trigger, fields map[string]any) {
	if !Name.MatchString(spec.Name) || !strings.HasSuffix(v.path, ".toml") {
		if v.multi {
			v.report("name", "invalid trigger name")
		} else {
			v.report("", "invalid trigger name")
		}
	}
	if strings.TrimSpace(spec.Run) == "" {
		v.report("run", "run is required")
	}
	v.keys(fields)
	v.events(spec.On)
	v.clock = spec.Schedule
	v.schedule(spec, fields)
	v.limit(spec.Limits, fields)
	v.busyPolicy(spec, fields)
	for key, condition := range spec.Match {
		if err := match.Validate(condition); err != nil {
			v.report("match", key+": "+err.Error())
			continue
		}
		if len(v.kinds) > 0 {
			types := v.fieldTypes(key)
			if len(types) == 0 {
				if !isNegated(condition) {
					v.report("match", "unknown match field "+key)
				}
				continue
			}
			if msg := checkConditionTypes(key, condition, types); msg != "" {
				v.report("match", msg)
			}
		}
	}
	v.placeholders("thread", spec.Thread)
	v.placeholders("dir", spec.Dir)
	v.placeholders("lock", spec.Lock)
	v.command("ensure", spec.Ensure)
	v.command("run", spec.Run)
	for _, req := range spec.Requires {
		v.requirement(req)
	}
}

func (v *validator) keys(fields map[string]any) {
	for key, value := range fields {
		switch key {
		case "dir", "ensure", "thread", "lock":
			if value == "" {
				v.report(key, "empty "+key)
			}
		case "on", "match", "schedule", "limits", "run", "requires", "on_busy", "debounce", "existing_thread":
		case "name":
			if !v.multi && !v.skipUnknownKeys {
				v.report(key, "unknown key "+key)
			}
		default:
			if !v.skipUnknownKeys {
				v.report(key, "unknown key "+key)
			}
		}
	}
}

func (v *validator) events(patterns []string) {
	if len(patterns) == 0 {
		v.report("on", "on is required")
	}
	for _, pattern := range patterns {
		kinds := match.Types(pattern)
		if len(kinds) == 0 {
			v.report("on", "unknown event type "+pattern)
		}
		if pattern == "schedule" && len(patterns) != 1 {
			v.report("on", "schedule must be the only event")
		}
		v.kinds = append(v.kinds, kinds...)
	}
	slices.Sort(v.kinds)
	v.kinds = slices.Compact(v.kinds)
}

func (v *validator) schedule(spec Trigger, fields map[string]any) {
	if spec.Schedule == nil {
		if slices.Contains(spec.On, "schedule") {
			v.report("on", "missing schedule table")
		}
		return
	}
	if fields["on"] != "schedule" {
		v.report("on", `schedule requires on = "schedule"`)
	}
	values, _ := fields["schedule"].(map[string]any)
	if at, ok := values["at"]; ok {
		if _, zoned := at.(time.Time); !zoned {
			v.report("schedule", "at requires a TOML datetime with an offset")
		}
		if len(values) != 1 {
			v.report("schedule", "at must be the only schedule key")
		}
		return
	}
	if _, err := spec.Schedule.CronSpec(); err != nil {
		v.report("schedule", err.Error())
	}
}

func (v *validator) limit(limits Limits, fields map[string]any) {
	raw, _ := fields["limits"].(map[string]any)
	if _, set := raw["time"]; set && !ValidDuration(limits.Time) {
		v.report("limits", "invalid time limit")
	}
	if _, set := raw["turns"]; set && limits.Turns <= 0 {
		v.report("limits", "invalid turn limit")
	}
}

func (v *validator) busyPolicy(spec Trigger, fields map[string]any) {
	if _, set := fields["on_busy"]; set {
		switch spec.OnBusy {
		case "queue", "cancel", "coalesce":
		default:
			v.report("on_busy", "invalid on_busy (expected queue, cancel, or coalesce)")
		}
	}
	if _, set := fields["debounce"]; set {
		if !ValidDuration(spec.Debounce) {
			v.report("debounce", "invalid debounce duration")
		}
	}
}

func ValidDuration(value string) bool {
	duration, err := time.ParseDuration(value)
	return err == nil && duration > 0
}

func (v *validator) command(key, src string) {
	if err := render.Validate(src); err != nil {
		v.report(key, err.Error())
	}
	v.placeholders(key, src)
}

func (v *validator) placeholders(key, src string) {
	for _, name := range render.Names(src) {
		if name == "dir" || name == "thread" || name == "thread.dir" {
			if key == "thread" || key == "dir" && name == "dir" {
				v.report(key, "cannot use {"+name+"} in "+key)
			}
			continue
		}
		for _, kind := range v.kinds {
			if !v.hasField(kind, name) {
				v.report(key, "unknown placeholder {"+name+"} for "+kind)
				break
			}
		}
	}
}

func isNegated(condition any) bool {
	m, ok := condition.(map[string]any)
	if !ok || len(m) != 1 {
		return false
	}
	_, hasNot := m["not"]
	return hasNot
}

func (v *validator) fieldTypes(name string) []string {
	seen := map[string]bool{}
	var out []string
	for _, kind := range v.kinds {
		if !v.hasField(kind, name) {
			continue
		}
		types, ok := event.FieldTypes(kind, name)
		if !ok {
			continue
		}
		for _, t := range types {
			if !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	return out
}

func checkConditionTypes(key string, condition any, allowed []string) string {
	if slices.Contains(allowed, "any") {
		return ""
	}
	switch val := condition.(type) {
	case []any:
		for _, item := range val {
			if msg := checkConditionTypes(key, item, allowed); msg != "" {
				return msg
			}
		}
	case map[string]any:
		for op, arg := range val {
			switch op {
			case "not":
				if msg := checkConditionTypes(key, arg, allowed); msg != "" {
					return msg
				}
			case "is", "glob", "contains", "prefix", "regex":
				if !slices.Contains(allowed, "string") {
					return "match field " + key + " expects " + strings.Join(allowed, "/") + ", got string operator " + op
				}
			}
		}
	case string:
		if !slices.Contains(allowed, "string") {
			return "match field " + key + " expects " + strings.Join(allowed, "/") + ", got string"
		}
	case bool:
		if !slices.Contains(allowed, "boolean") {
			return "match field " + key + " expects " + strings.Join(allowed, "/") + ", got boolean"
		}
	case int, int64, float64, json.Number:
		if !slices.Contains(allowed, "number") {
			return "match field " + key + " expects " + strings.Join(allowed, "/") + ", got number"
		}
	}
	return ""
}

func (v *validator) hasField(kind, name string) bool {
	if kind == "schedule.fired" && v.clock != nil {
		switch name {
		case "cron", "data.cron":
			return v.clock.At.IsZero()
		case "data.at":
			return !v.clock.At.IsZero()
		}
	}
	return event.HasField(kind, name)
}

func (v *validator) requirement(req Requirement) {
	if len(req) != 1 {
		v.report("requires", "expected a single requirement")
		return
	}
	for kind, value := range req {
		if value == "" {
			v.report("requires", "empty requirement")
			return
		}
		switch kind {
		case "cli", "file":
		case "secret":
			if !Secret(value) {
				v.report("requires", "invalid secret name")
			}
		case "check":
			v.command("requires", value)
		default:
			v.report("requires", "unknown requirement "+kind)
		}
	}
}
