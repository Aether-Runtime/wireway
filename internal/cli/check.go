package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Aether-Runtime/wireway/internal/check"
	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/daemon"
	"github.com/Aether-Runtime/wireway/internal/match"
	"github.com/Aether-Runtime/wireway/internal/serve"
	"github.com/Aether-Runtime/wireway/internal/trigger"
	ghsource "github.com/Aether-Runtime/wireway/source/github"
)

func (o options) add(args []string) int {
	if len(args) != 1 {
		return o.fail(64, usage)
	}
	path := args[0]
	data, err := os.ReadFile(path)
	if err != nil {
		return o.fail(1, err)
	}
	if _, problems := trigger.ParseAll(path, data); len(problems) > 0 {
		return o.fail(1, problems[0])
	}
	dest := filepath.Join(config.ConfigDir(), "triggers", filepath.Base(path))
	if err := config.Write(dest, data); err != nil {
		return o.fail(1, err)
	}
	if _, err := checkDaemon(true); err != nil && !offline(err) {
		return o.fail(75, fmt.Errorf("saved %s but daemon reload failed: %w", dest, err))
	}
	return o.show(dest)
}

func offline(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

func checkDaemon(reload bool) ([]trigger.Problem, error) {
	if !reload {
		conn, err := dialDaemon()
		if err != nil {
			return nil, err
		}
		conn.Close()
		return nil, nil
	}
	ack, err := sendDaemon(daemon.Request{Op: "reload"}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if ack.Message != "" {
		return nil, errors.New(ack.Message)
	}
	if !ack.Done || ack.Code != 0 {
		return nil, errors.New("missing reload acknowledgement")
	}
	var issues []trigger.Problem
	if ack.Value != nil {
		err = json.Unmarshal(ack.Value, &issues)
	}
	return issues, err
}

func triggerFiles(paths []string) []string {
	if len(paths) == 0 {
		files, _ := filepath.Glob(config.ConfigDir() + "/triggers/*.toml")
		return files
	}
	var files []string
	for _, path := range paths {
		if !config.Exists(path) {
			files = append(files, path)
			continue
		}
		matches, _ := filepath.Glob(filepath.Join(path, "*.toml"))
		files = append(files, matches...)
	}
	return files
}

func hostCheck() (config.Config, map[string]string, []trigger.Problem) {
	var problems []trigger.Problem
	report := func(path, level, message string) {
		problems = append(problems, trigger.Problem{File: path, Line: 1, Level: level, Message: message})
	}
	path := config.ConfigDir() + "/config.toml"
	cfg, err := config.Read()
	if err != nil {
		report(path, "error", err.Error())
	}
	for _, message := range check.Host(cfg) {
		report(path, "error", message)
	}
	if cfg.Path != "" && cfg.Path != os.Getenv("PATH") {
		report(path, "warning", "path differs from terminal PATH")
	}
	secrets, err := config.Secrets()
	if err != nil {
		report(config.ConfigDir()+"/secrets.toml", "error", err.Error())
	}
	return cfg, secrets, problems
}

func checkFiles(paths []string, static bool) []trigger.Problem {
	var cfg config.Config
	var secrets map[string]string
	var problems []trigger.Problem
	if !static {
		cfg, secrets, problems = hostCheck()
		installed, err := checkDaemon(len(paths) == 0)
		switch {
		case offline(err):
			problems = append(problems, trigger.Problem{File: config.ConfigDir() + "/config.toml", Line: 1, Level: "warning", Message: "daemon is not running (run wireway daemon install or wireway daemon)"})
		case err != nil:
			return append(problems, trigger.Problem{File: config.Socket(), Line: 1, Level: "error", Message: err.Error()})
		case installed != nil:
			problems = append(problems, installed...)
			problems = append(problems, daemonStreamProblems()...)
			if cfg.Server == "local" {
				problems = append(problems, localPollProblems(paths)...)
			}
			return problems
		default:
			problems = append(problems, daemonStreamProblems()...)
		}
	}
	seen := map[string]string{}
	var allSpecs []trigger.Trigger
	for _, path := range triggerFiles(paths) {
		specs, issues := trigger.ReadAll(path)
		problems = append(problems, issues...)
		for _, spec := range specs {
			if spec.Name != "" {
				if prev, dup := seen[spec.Name]; dup && prev != path {
					problems = append(problems, trigger.Problem{File: path, Line: 1, Level: "error", Message: "duplicate trigger name " + spec.Name})
				} else {
					seen[spec.Name] = path
				}
			}
			if static || len(issues) > 0 {
				continue
			}
			allSpecs = append(allSpecs, spec)
			for _, msg := range check.Trigger(cfg, spec, secrets) {
				problems = append(problems, trigger.Problem{File: path, Line: 1, Level: "error", Message: msg})
			}
		}
	}
	if !static && cfg.Server == "local" {
		problems = append(problems, checkLocalPollCoverage(allSpecs, seen)...)
	}
	return problems
}

func daemonStreamProblems() []trigger.Problem {
	ack, err := sendDaemon(daemon.Request{Op: "status"}, 5*time.Second)
	if err != nil || ack.Value == nil {
		return nil
	}
	var st struct {
		Stream string `json:"stream"`
	}
	if err := json.Unmarshal(ack.Value, &st); err != nil {
		return nil
	}
	if strings.HasPrefix(st.Stream, "error:") || strings.HasPrefix(st.Stream, "poll error:") {
		return []trigger.Problem{{
			File:    config.ConfigDir() + "/config.toml",
			Line:    1,
			Level:   "warning",
			Message: "event stream unhealthy: " + st.Stream,
		}}
	}
	return nil
}

func localPollProblems(paths []string) []trigger.Problem {
	fileByTrigger := map[string]string{}
	var specs []trigger.Trigger
	for _, path := range triggerFiles(paths) {
		loaded, issues := trigger.ReadAll(path)
		if len(issues) > 0 {
			continue
		}
		for _, spec := range loaded {
			fileByTrigger[spec.Name] = path
			specs = append(specs, spec)
		}
	}
	return checkLocalPollCoverage(specs, fileByTrigger)
}

func matchStrings(v any) []string {
	switch raw := v.(type) {
	case string:
		if raw != "" {
			return []string{raw}
		}
	case []any:
		var out []string
		for _, item := range raw {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		var out []string
		for _, s := range raw {
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func checkLocalPollCoverage(specs []trigger.Trigger, fileByTrigger map[string]string) []trigger.Problem {
	cfgPath := serveConfigPath()
	fileCfg, err := serve.LoadConfig(cfgPath, false)
	if err != nil {
		return []trigger.Problem{{File: cfgPath, Line: 1, Level: "error", Message: err.Error()}}
	}
	queries := fileCfg.GitHub.Queries
	if len(queries) == 0 {
		queries = serve.DefaultLocalQueries
	}
	var problems []trigger.Problem
	for _, spec := range specs {
		file := fileByTrigger[spec.Name]
		if file == "" {
			file = cfgPath
		}
		var watchesIssueLabeled, watchesPR bool
		for _, pat := range spec.On {
			for _, kind := range match.Types(pat) {
				if kind == "github.issue.labeled" {
					watchesIssueLabeled = true
				}
				if kind == "github.check.failed" || strings.HasPrefix(kind, "github.pull_request.") {
					watchesPR = true
				}
			}
		}
		repos := matchStrings(spec.Match["repo"])
		if len(repos) == 0 {
			continue
		}
		if watchesIssueLabeled {
			for _, label := range matchStrings(spec.Match["label"]) {
				for _, repo := range repos {
					if !ghsource.PollQueriesCoverIssue(queries, repo, label) {
						problems = append(problems, trigger.Problem{
							File:    file,
							Line:    1,
							Level:   "warning",
							Message: fmt.Sprintf("trigger %s watches %s label:%s, but no poll query covers it", spec.Name, repo, label),
						})
					}
				}
			}
		}
		if watchesPR {
			for _, repo := range repos {
				if !ghsource.PollQueriesCoverPRs(queries, repo) {
					problems = append(problems, trigger.Problem{
						File:    file,
						Line:    1,
						Level:   "warning",
						Message: fmt.Sprintf("trigger %s watches PRs on %s, but no poll query covers PRs for it", spec.Name, repo),
					})
				}
			}
		}
	}
	return problems
}

func (o options) check(paths []string, static bool) int {
	code := 0
	for _, problem := range checkFiles(paths, static) {
		if o.json {
			o.show(problem)
		} else {
			fmt.Println(problem.String())
		}
		if problem.Level == "error" {
			code = 1
		}
	}
	return code
}
