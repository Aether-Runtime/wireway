package serve

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/check"
	"github.com/Aether-Runtime/wireway/internal/match"
	"github.com/Aether-Runtime/wireway/internal/trigger"
)

var DefaultLocalQueries = []string{
	"is:pr author:@me",
	"is:issue assignee:@me",
}

// GitHubHostname returns the non-default hostname for GitHub Enterprise Server
// derived from apiURL (or GITHUB_API_URL / GH_HOST), or "" for github.com.
func GitHubHostname(apiURL string) string {
	return ghHostname(apiURL)
}

func ghHostname(apiURL string) string {
	base := normalizeGitHubAPIURL(apiURL)
	if base == "" {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	switch strings.ToLower(host) {
	case "", "github.com", "api.github.com", "localhost", "127.0.0.1", "::1":
		return ""
	}
	return host
}

func lookupGH() string {
	if p, err := exec.LookPath("gh"); err == nil {
		return p
	}
	if cfg, err := check.Read(); err == nil && cfg.Path != "" {
		for _, dir := range filepath.SplitList(cfg.Path) {
			if dir == "" {
				continue
			}
			cand := filepath.Join(dir, "gh")
			if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Mode()&0111 != 0 {
				return cand
			}
		}
	}
	return "gh"
}

func ResolveGitHubToken() (string, string) {
	return ResolveGitHubTokenFor("")
}

func ResolveGitHubTokenFor(apiURL string) (string, string) {
	if token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); token != "" {
		return token, "GITHUB_TOKEN"
	}
	args := []string{"auth", "token"}
	source := "gh auth token"
	if host := ghHostname(apiURL); host != "" {
		args = append(args, "--hostname", host)
		source += " --hostname " + host
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, lookupGH(), args...).Output()
	if err != nil {
		return "", ""
	}
	if token := strings.TrimSpace(string(out)); token != "" {
		return token, source
	}
	return "", ""
}

func ResolveGitHubLogin() string {
	return ResolveGitHubLoginFor("")
}

func ResolveGitHubLoginFor(apiURL string) string {
	args := []string{"api"}
	if host := ghHostname(apiURL); host != "" {
		args = append(args, "--hostname", host)
	}
	args = append(args, "user", "--jq", ".login")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, lookupGH(), args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// OpenLocal opens the event server in-process (no TCP listener) using
// ~/.config/wireway/serve.toml when present, defaulting to GitHub poll mode
// via GITHUB_TOKEN or `gh auth token`.
func OpenLocal(ctx context.Context) (*Server, error) {
	fileCfg, err := LoadConfig("", false)
	if err != nil {
		return nil, err
	}
	var interval time.Duration
	if fileCfg.GitHub.Interval != "" {
		interval, err = time.ParseDuration(fileCfg.GitHub.Interval)
		if err != nil || interval <= 0 {
			return nil, fmt.Errorf("invalid github.interval in serve.toml")
		}
	}
	queries := fileCfg.GitHub.Queries
	if len(queries) == 0 {
		queries = DefaultLocalQueries
	}
	ghToken, ghSource := ResolveGitHubTokenFor(fileCfg.GitHub.APIURL)
	bot := os.Getenv("GITHUB_BOT")
	if bot == "" {
		bot = fileCfg.GitHub.Bot
	}
	return Open(ctx, Options{
		NoAuth:             true,
		DBPath:             fileCfg.DB,
		GitHubMode:         "poll",
		GitHubEvents:       fileCfg.GitHub.Events,
		GitHubQueries:      queries,
		GitHubPollInterval: interval,
		GitHubToken:        ghToken,
		GitHubTokenSource:  ghSource,
		GitHubBot:          bot,
		GitHubBase:         fileCfg.GitHub.APIURL,
	})
}

// OnPollStatus registers a callback invoked after each poll cycle with nil on
// success or the first error encountered during that cycle.
func (s *Server) OnPollStatus(fn func(error)) {
	if s.poller == nil {
		return
	}
	s.poller.mu.Lock()
	s.poller.onStatus = fn
	s.poller.mu.Unlock()
}

// StreamLocal runs the poller and streams normalized event messages in-process
// using the same sequence/gap protocol as GET /v1/stream?after=<cursor>.
func (s *Server) StreamLocal(ctx context.Context, after int64, emit func(event.Message) error) error {
	go s.db.Maintain(ctx)
	if s.poller != nil {
		go s.poller.run(ctx)
	}
	floor, err := s.db.StreamFloor(ctx)
	if err != nil {
		return err
	}
	cursor := after
	if cursor < floor {
		if err := emit(event.Message{Gap: true}); err != nil {
			return err
		}
		cursor = floor
	}
	updates, stop := s.db.subscribe()
	defer stop()
	poll := time.NewTicker(5 * time.Second)
	defer poll.Stop()
	for {
		messages, err := s.db.Read(ctx, cursor)
		if err != nil {
			return err
		}
		for _, message := range messages {
			if err := emit(message); err != nil {
				return err
			}
			cursor = message.Seq
		}
		if len(messages) == batchSize {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-updates:
		case <-poll.C:
		}
	}
}

type parsedPollQuery struct {
	isIssue      bool
	isPR         bool
	personalOnly bool
	repos        []string
	orgs         []string
	labels       []string
}

func splitSearchTerms(q string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	for _, r := range q {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
		case r == ' ' || r == '\t' || r == '\n':
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func parsePollQuery(q string) parsedPollQuery {
	var pq parsedPollQuery
	for _, term := range splitSearchTerms(q) {
		if strings.HasPrefix(term, "-") {
			continue
		}
		key, val, ok := strings.Cut(term, ":")
		if !ok || val == "" {
			continue
		}
		key = strings.ToLower(key)
		valLower := strings.ToLower(val)
		switch key {
		case "is", "type":
			switch valLower {
			case "issue":
				pq.isIssue = true
			case "pr":
				pq.isPR = true
			}
		case "repo":
			pq.repos = append(pq.repos, valLower)
		case "org", "user":
			pq.orgs = append(pq.orgs, valLower)
		case "label":
			pq.labels = append(pq.labels, valLower)
		case "assignee", "author", "involves", "mentions", "commenter":
			pq.personalOnly = true
		}
	}
	return pq
}

func (q parsedPollQuery) matchesRepoScope(repo string, allowUnscoped bool) bool {
	if len(q.repos) == 0 && len(q.orgs) == 0 {
		return allowUnscoped
	}
	repoLower := strings.ToLower(repo)
	if slices.Contains(q.repos, repoLower) {
		return true
	}
	owner, _, ok := strings.Cut(repoLower, "/")
	return ok && slices.Contains(q.orgs, owner)
}

func (q parsedPollQuery) coversIssueLabel(repo, label string) bool {
	if q.isPR || q.personalOnly {
		return false
	}
	if !q.matchesRepoScope(repo, false) {
		return false
	}
	if len(q.labels) == 0 {
		return true
	}
	return slices.Contains(q.labels, strings.ToLower(label))
}

func (q parsedPollQuery) coversRepoPRs(repo string) bool {
	if q.isIssue {
		return false
	}
	return q.matchesRepoScope(repo, true)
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

// CheckLocalPollCoverage warns when installed triggers watch GitHub repos/labels
// that are not covered by the configured local poll queries.
func CheckLocalPollCoverage(specs []trigger.Trigger, fileByTrigger map[string]string) []trigger.Problem {
	fileCfg, err := LoadConfig("", false)
	if err != nil {
		return []trigger.Problem{{File: DefaultConfigPath(), Line: 1, Level: "error", Message: err.Error()}}
	}
	queries := fileCfg.GitHub.Queries
	if len(queries) == 0 {
		queries = DefaultLocalQueries
	}
	return checkPollCoverage(specs, fileByTrigger, queries)
}

func checkPollCoverage(specs []trigger.Trigger, fileByTrigger map[string]string, queries []string) []trigger.Problem {
	parsed := make([]parsedPollQuery, len(queries))
	for i, q := range queries {
		parsed[i] = parsePollQuery(q)
	}
	var problems []trigger.Problem
	for _, spec := range specs {
		file := fileByTrigger[spec.Name]
		if file == "" {
			file = DefaultConfigPath()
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
					if !slices.ContainsFunc(parsed, func(q parsedPollQuery) bool {
						return q.coversIssueLabel(repo, label)
					}) {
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
				if !slices.ContainsFunc(parsed, func(q parsedPollQuery) bool {
					return q.coversRepoPRs(repo)
				}) {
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
