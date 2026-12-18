package trigger

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/pelletier/go-toml/v2"
	"github.com/robfig/cron/v3"

	"github.com/Aether-Runtime/wireway/internal/config"
)

var Name = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func Secret(s string) bool { return config.ValidSecret(s) }

type Requirement = map[string]string
type Schedule struct {
	Cron string    `toml:"cron" json:"cron,omitempty"`
	TZ   string    `toml:"tz" json:"tz,omitempty"`
	At   time.Time `toml:"at" json:"at,omitzero"`
}

func (s Schedule) CronSpec() (cron.Schedule, error) {
	if len(strings.Fields(s.Cron)) != 5 {
		return nil, errors.New("cron needs five fields")
	}
	spec := s.Cron
	if s.TZ != "" {
		if _, err := time.LoadLocation(s.TZ); err != nil {
			return nil, err
		}
		spec = "CRON_TZ=" + s.TZ + " " + spec
	}
	return cron.ParseStandard(spec)
}

type Limits struct {
	Time  string `toml:"time" json:"time,omitempty"`
	Turns int    `toml:"turns" json:"turns,omitempty"`
}

type Trigger struct {
	Name string   `toml:"-" json:"name,omitempty"`
	On   []string `toml:"-" json:"on,omitempty"`

	Match    map[string]any `toml:"match" json:"match,omitempty"`
	Dir      string         `toml:"dir" json:"dir,omitempty"`
	Run      string         `toml:"run" json:"run,omitempty"`
	Ensure   string         `toml:"ensure" json:"ensure,omitempty"`
	Requires []Requirement  `toml:"requires" json:"requires,omitempty"`
	Thread         string         `toml:"thread" json:"thread,omitempty"`
	ExistingThread bool           `toml:"existing_thread" json:"existing_thread,omitempty"`
	Lock           string         `toml:"lock" json:"lock,omitempty"`
	OnBusy   string         `toml:"on_busy" json:"on_busy,omitempty"`
	Debounce string         `toml:"debounce" json:"debounce,omitempty"`
	Schedule *Schedule      `toml:"schedule" json:"schedule,omitempty"`
	Limits   Limits         `toml:"limits" json:"limits,omitzero"`
}

func (t Trigger) DebounceDuration() time.Duration {
	if t.Debounce == "" {
		return 0
	}
	d, err := time.ParseDuration(t.Debounce)
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

type Problem struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

func (p Problem) String() string {
	return fmt.Sprintf("%s:%d: %s: %s", p.File, p.Line, p.Level, p.Message)
}

func Read(path string) (Trigger, []Problem) {
	specs, problems := ReadAll(path)
	if len(specs) == 0 {
		return Trigger{Name: triggerName(path)}, problems
	}
	return specs[0], problems
}

func ReadAll(path string) ([]Trigger, []Problem) {
	data, err := os.ReadFile(path)
	if err != nil {
		return []Trigger{{Name: triggerName(path)}}, []Problem{{path, 1, "error", err.Error()}}
	}
	return ParseAll(path, data)
}

func triggerName(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".toml")
}

func Parse(path string, data []byte) (Trigger, []Problem) {
	specs, problems := ParseAll(path, data)
	if len(specs) == 0 {
		return Trigger{Name: triggerName(path)}, problems
	}
	return specs[0], problems
}

func ParseAll(path string, data []byte) ([]Trigger, []Problem) {
	var fields map[string]any
	if err := toml.Unmarshal(data, &fields); err != nil {
		return []Trigger{{Name: triggerName(path)}}, decodeProblems(path, err)
	}
	if _, isMulti := fields["trigger"]; isMulti {
		return parseMulti(path, data, fields)
	}
	return parseSingle(path, data, fields)
}

func decodeStrict(path string, data []byte, dest any) (strictProblems []Problem, fatal []Problem) {
	decoder := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		var unknown *toml.StrictMissingError
		if !errors.As(err, &unknown) {
			return nil, decodeProblems(path, err)
		}
		strictProblems = decodeProblems(path, err)
		if err := toml.Unmarshal(data, dest); err != nil {
			return strictProblems, decodeProblems(path, err)
		}
	}
	return strictProblems, nil
}

func parseSingle(path string, data []byte, fields map[string]any) ([]Trigger, []Problem) {
	spec := Trigger{Name: triggerName(path)}
	var document struct {
		Trigger
		Patterns any `toml:"on"`
	}
	strictProblems, fatal := decodeStrict(path, data, &document)
	if len(fatal) > 0 {
		return []Trigger{spec}, fatal
	}
	spec = document.Trigger
	spec.Name = triggerName(path)
	spec.On = eventPatterns(document.Patterns)
	v := validator{path: path, lines: strings.Split(string(data), "\n"), skipUnknownKeys: len(strictProblems) > 0}
	v.validate(spec, fields)
	return []Trigger{spec}, append(strictProblems, v.problems...)
}

type triggerDefaults struct {
	Match    map[string]any `toml:"match"`
	Dir      string         `toml:"dir"`
	Ensure   string         `toml:"ensure"`
	Requires []Requirement  `toml:"requires"`
	Thread         string         `toml:"thread"`
	ExistingThread *bool          `toml:"existing_thread"`
	Lock           string         `toml:"lock"`
	OnBusy   string         `toml:"on_busy"`
	Debounce string         `toml:"debounce"`
	Limits   Limits         `toml:"limits"`
}

func cloneRequirements(reqs []Requirement) []Requirement {
	if len(reqs) == 0 {
		return nil
	}
	out := make([]Requirement, len(reqs))
	for i, r := range reqs {
		cp := make(Requirement, len(r))
		for k, v := range r {
			cp[k] = v
		}
		out[i] = cp
	}
	return out
}

func applyDefaults(spec *Trigger, d *triggerDefaults, itemFields, defaultFields map[string]any) map[string]any {
	if d == nil {
		return itemFields
	}
	merged := make(map[string]any, len(itemFields)+len(defaultFields))
	for k, v := range itemFields {
		merged[k] = v
	}
	if _, set := itemFields["dir"]; !set && d.Dir != "" {
		spec.Dir = d.Dir
		merged["dir"] = d.Dir
	}
	if _, set := itemFields["ensure"]; !set && d.Ensure != "" {
		spec.Ensure = d.Ensure
		merged["ensure"] = d.Ensure
	}
	if _, set := itemFields["thread"]; !set && d.Thread != "" {
		spec.Thread = d.Thread
		merged["thread"] = d.Thread
	}
	if _, set := itemFields["existing_thread"]; !set && d.ExistingThread != nil {
		spec.ExistingThread = *d.ExistingThread
		merged["existing_thread"] = *d.ExistingThread
	}
	if _, set := itemFields["lock"]; !set && d.Lock != "" {
		spec.Lock = d.Lock
		merged["lock"] = d.Lock
	}
	if _, set := itemFields["on_busy"]; !set && defaultFields["on_busy"] != nil {
		spec.OnBusy = d.OnBusy
		merged["on_busy"] = defaultFields["on_busy"]
	}
	if _, set := itemFields["debounce"]; !set && defaultFields["debounce"] != nil {
		spec.Debounce = d.Debounce
		merged["debounce"] = defaultFields["debounce"]
	}
	if _, set := itemFields["limits"]; !set && defaultFields["limits"] != nil {
		spec.Limits = d.Limits
		merged["limits"] = defaultFields["limits"]
	}
	if _, set := itemFields["requires"]; !set && len(d.Requires) > 0 {
		spec.Requires = cloneRequirements(d.Requires)
		merged["requires"] = defaultFields["requires"]
	}
	if len(d.Match) > 0 {
		m := make(map[string]any, len(d.Match)+len(spec.Match))
		for k, v := range d.Match {
			m[k] = v
		}
		for k, v := range spec.Match {
			m[k] = v
		}
		spec.Match = m
		merged["match"] = m
	}
	return merged
}

func parseMulti(path string, data []byte, fields map[string]any) ([]Trigger, []Problem) {
	var document struct {
		Defaults *triggerDefaults `toml:"defaults"`
		Triggers []struct {
			Name string `toml:"name"`
			Trigger
			Patterns any `toml:"on"`
		} `toml:"trigger"`
	}
	strictProblems, fatal := decodeStrict(path, data, &document)
	if len(fatal) > 0 {
		return []Trigger{{Name: triggerName(path)}}, fatal
	}
	if len(document.Triggers) == 0 {
		return []Trigger{{Name: triggerName(path)}}, append(strictProblems, Problem{path, 1, "error", "empty trigger list"})
	}
	lines := strings.Split(string(data), "\n")
	blockStarts := triggerBlockStarts(lines)
	rawItems, _ := fields["trigger"].([]any)
	defaultFields, _ := fields["defaults"].(map[string]any)
	var specs []Trigger
	problems := append([]Problem(nil), strictProblems...)
	if document.Defaults != nil {
		dv := validator{path: path, lines: lines}
		for _, k := range []string{"dir", "ensure", "thread", "lock"} {
			if v, ok := defaultFields[k]; ok && v == "" {
				dv.report(k, "empty "+k)
			}
		}
		problems = append(problems, dv.problems...)
	}
	seen := map[string]bool{}
	for i, item := range document.Triggers {
		spec := item.Trigger
		spec.Name = item.Name
		spec.On = eventPatterns(item.Patterns)
		var itemFields map[string]any
		if i < len(rawItems) {
			itemFields, _ = rawItems[i].(map[string]any)
		}
		mergedFields := applyDefaults(&spec, document.Defaults, itemFields, defaultFields)
		startLine := 0
		if i < len(blockStarts) {
			startLine = blockStarts[i]
		}
		v := validator{path: path, lines: lines, startLine: startLine, multi: true, skipUnknownKeys: len(strictProblems) > 0}
		v.validate(spec, mergedFields)
		if spec.Name != "" {
			if seen[spec.Name] {
				v.report("name", "duplicate trigger name "+spec.Name)
			}
			seen[spec.Name] = true
		}
		specs = append(specs, spec)
		problems = append(problems, v.problems...)
	}
	return specs, problems
}

func isTriggerHeader(line string) bool {
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), "[[trigger]]")
	if !ok {
		return false
	}
	rest = strings.TrimSpace(rest)
	return rest == "" || strings.HasPrefix(rest, "#")
}

func triggerBlockStarts(lines []string) []int {
	var starts []int
	for i, line := range lines {
		if isTriggerHeader(line) {
			starts = append(starts, i)
		}
	}
	return starts
}

func eventPatterns(value any) []string {
	switch raw := value.(type) {
	case string:
		return []string{raw}
	case []any:
		patterns := make([]string, len(raw))
		for i, item := range raw {
			patterns[i], _ = item.(string)
		}
		return patterns
	}
	return nil
}

func decodeProblems(path string, err error) []Problem {
	var unknown *toml.StrictMissingError
	if errors.As(err, &unknown) {
		var problems []Problem
		for _, field := range unknown.Errors {
			line, _ := field.Position()
			problems = append(problems, Problem{path, line, "error", "unknown key " + strings.Join(field.Key(), ".")})
		}
		return problems
	}
	line := 1
	var problem *toml.DecodeError
	if errors.As(err, &problem) {
		line, _ = problem.Position()
	}
	return []Problem{{path, line, "error", err.Error()}}
}
