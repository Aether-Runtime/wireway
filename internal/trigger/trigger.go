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
)

var Name = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
var secret = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func Secret(s string) bool { return secret.MatchString(s) && !strings.HasPrefix(s, "WIREWAY_") }

type Requirement = map[string]string
type Schedule struct {
	Cron string    `toml:"cron"`
	TZ   string    `toml:"tz"`
	At   time.Time `toml:"at"`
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
	Time string `toml:"time"`
}

type Trigger struct {
	Name string   `toml:"-"`
	On   []string `toml:"-"`

	Match    map[string]any `toml:"match"`
	Dir      string         `toml:"dir"`
	Run      string         `toml:"run"`
	Ensure   string         `toml:"ensure"`
	Requires []Requirement  `toml:"requires"`
	Thread   string         `toml:"thread"`
	Schedule *Schedule      `toml:"schedule"`
	Limits   Limits         `toml:"limits"`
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

func parseSingle(path string, data []byte, fields map[string]any) ([]Trigger, []Problem) {
	spec := Trigger{Name: triggerName(path)}
	var document struct {
		Trigger
		Patterns any `toml:"on"`
	}
	decoder := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return []Trigger{spec}, decodeProblems(path, err)
	}
	spec = document.Trigger
	spec.Name = triggerName(path)
	spec.On = eventPatterns(document.Patterns)
	v := validator{path: path, lines: strings.Split(string(data), "\n")}
	v.validate(spec, fields)
	return []Trigger{spec}, v.problems
}

func parseMulti(path string, data []byte, fields map[string]any) ([]Trigger, []Problem) {
	var document struct {
		Triggers []struct {
			Name string `toml:"name"`
			Trigger
			Patterns any `toml:"on"`
		} `toml:"trigger"`
	}
	decoder := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return []Trigger{{Name: triggerName(path)}}, decodeProblems(path, err)
	}
	if len(document.Triggers) == 0 {
		return []Trigger{{Name: triggerName(path)}}, []Problem{{path, 1, "error", "empty trigger list"}}
	}
	lines := strings.Split(string(data), "\n")
	blockStarts := triggerBlockStarts(lines)
	rawItems, _ := fields["trigger"].([]any)
	var specs []Trigger
	var problems []Problem
	seen := map[string]bool{}
	for i, item := range document.Triggers {
		spec := item.Trigger
		spec.Name = item.Name
		spec.On = eventPatterns(item.Patterns)
		var itemFields map[string]any
		if i < len(rawItems) {
			itemFields, _ = rawItems[i].(map[string]any)
		}
		startLine := 0
		if i < len(blockStarts) {
			startLine = blockStarts[i]
		}
		v := validator{path: path, lines: lines, startLine: startLine, multi: true}
		v.validate(spec, itemFields)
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
