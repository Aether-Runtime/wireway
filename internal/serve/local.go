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

func lookupGH(extraPath string) string {
	if p, err := exec.LookPath("gh"); err == nil {
		return p
	}
	if extraPath != "" {
		for _, dir := range filepath.SplitList(extraPath) {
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
	return ResolveGitHubTokenFor("", "")
}

func ResolveGitHubTokenFor(apiURL, extraPath string) (string, string) {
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
	out, err := exec.CommandContext(ctx, lookupGH(extraPath), args...).Output()
	if err != nil {
		return "", ""
	}
	if token := strings.TrimSpace(string(out)); token != "" {
		return token, source
	}
	return "", ""
}

func ResolveGitHubLogin() string {
	return ResolveGitHubLoginFor("", "")
}

func ResolveGitHubLoginFor(apiURL, extraPath string) string {
	args := []string{"api"}
	if host := ghHostname(apiURL); host != "" {
		args = append(args, "--hostname", host)
	}
	args = append(args, "user", "--jq", ".login")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, lookupGH(extraPath), args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// OpenLocal opens the event server in-process (no TCP listener) using the
// provided serve.toml path (when present), defaulting to GitHub poll mode
// via GITHUB_TOKEN or `gh auth token`.
func OpenLocal(ctx context.Context, configPath, defaultDBPath, extraPath string) (*Server, error) {
	fileCfg, err := LoadConfig(configPath, false)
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
	dbPath := fileCfg.DB
	if dbPath == "" {
		dbPath = defaultDBPath
	}
	ghToken, ghSource := ResolveGitHubTokenFor(fileCfg.GitHub.APIURL, extraPath)
	bot := os.Getenv("GITHUB_BOT")
	if bot == "" {
		bot = fileCfg.GitHub.Bot
	}
	return Open(ctx, Options{
		NoAuth:             true,
		DBPath:             dbPath,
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

// PollQueriesCoverIssue reports whether any GitHub search query in queries
// covers unassigned issues in repo carrying label.
func PollQueriesCoverIssue(queries []string, repo, label string) bool {
	for _, q := range queries {
		if parsePollQuery(q).coversIssueLabel(repo, label) {
			return true
		}
	}
	return false
}

// PollQueriesCoverPRs reports whether any GitHub search query in queries
// covers pull requests in repo.
func PollQueriesCoverPRs(queries []string, repo string) bool {
	for _, q := range queries {
		if parsePollQuery(q).coversRepoPRs(repo) {
			return true
		}
	}
	return false
}
