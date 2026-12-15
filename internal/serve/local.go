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

// ResolveLinearAPIKey reads the Linear API key from LINEAR_API_KEY.
func ResolveLinearAPIKey() (string, string) {
	key, src, _ := ResolveLinearAPIKeyFor("")
	return key, src
}

// ResolveLinearAPIKeyFor reads the Linear API key from LINEAR_API_KEY, falling
// back to keyFile (which must be a regular file with mode 0600).
func ResolveLinearAPIKeyFor(keyFile string) (string, string, error) {
	if key := strings.TrimSpace(os.Getenv("LINEAR_API_KEY")); key != "" {
		return key, "LINEAR_API_KEY", nil
	}
	if keyFile == "" {
		return "", "", nil
	}
	path := expandHome(keyFile)
	info, err := os.Lstat(path)
	if err != nil {
		return "", "", fmt.Errorf("linear api_key_file %s: %w", keyFile, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return "", "", fmt.Errorf("linear api_key_file %s must be a regular file with mode 0600", keyFile)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("linear api_key_file %s: %w", keyFile, err)
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", "", fmt.Errorf("linear api_key_file %s is empty", keyFile)
	}
	return key, keyFile, nil
}

// OpenLocal opens the event server in-process (no TCP listener) using the
// provided serve.toml path (when present), enabling polling for any configured
// or authenticated source (GitHub via GITHUB_TOKEN / `gh auth token`, Linear
// via LINEAR_API_KEY).
func OpenLocal(ctx context.Context, configPath, defaultDBPath, extraPath string) (*Server, error) {
	fileCfg, err := LoadConfig(configPath, false)
	if err != nil {
		return nil, err
	}
	var ghInterval time.Duration
	if fileCfg.GitHub.Interval != "" {
		ghInterval, err = time.ParseDuration(fileCfg.GitHub.Interval)
		if err != nil || ghInterval <= 0 {
			return nil, fmt.Errorf("invalid github.interval in serve.toml")
		}
	}
	var linInterval time.Duration
	if fileCfg.Linear.Interval != "" {
		linInterval, err = time.ParseDuration(fileCfg.Linear.Interval)
		if err != nil || linInterval <= 0 {
			return nil, fmt.Errorf("invalid linear.interval in serve.toml")
		}
	}
	dbPath := fileCfg.DB
	if dbPath == "" {
		dbPath = defaultDBPath
	}
	var ghToken, ghSource string
	if fileCfg.GitHub.Mode != "webhook" {
		ghToken, ghSource = ResolveGitHubTokenFor(fileCfg.GitHub.APIURL, extraPath)
	}
	var linKey, linSource string
	if fileCfg.Linear.Mode != "webhook" {
		linKey, linSource, err = ResolveLinearAPIKeyFor(fileCfg.Linear.APIKeyFile)
		if err != nil {
			return nil, err
		}
	}

	ghPoll := fileCfg.GitHub.Mode == "poll" ||
		(fileCfg.GitHub.Mode == "" && (ghToken != "" || len(fileCfg.GitHub.Queries) > 0))
	linPoll := fileCfg.Linear.Mode == "poll" ||
		(fileCfg.Linear.Mode == "" && (linKey != "" || len(fileCfg.Linear.Filter) > 0))

	if !ghPoll && !linPoll {
		return nil, fmt.Errorf("local poll mode requires GITHUB_TOKEN / `gh auth login`, or LINEAR_API_KEY / linear.api_key_file")
	}

	ghMode := "webhook"
	var ghQueries []string
	if ghPoll {
		ghMode = "poll"
		ghQueries = fileCfg.GitHub.Queries
		if len(ghQueries) == 0 {
			ghQueries = DefaultLocalQueries
		}
	}

	linMode := "webhook"
	if linPoll {
		linMode = "poll"
	}

	bot := os.Getenv("GITHUB_BOT")
	if bot == "" {
		bot = fileCfg.GitHub.Bot
	}
	linApp := os.Getenv("LINEAR_APP_ID")
	if linApp == "" {
		linApp = fileCfg.Linear.AppID
	}
	return Open(ctx, Options{
		NoAuth:             true,
		DBPath:             dbPath,
		GitHubMode:         ghMode,
		GitHubEvents:       fileCfg.GitHub.Events,
		GitHubQueries:      ghQueries,
		GitHubPollInterval: ghInterval,
		GitHubToken:        ghToken,
		GitHubTokenSource:  ghSource,
		GitHubBot:          bot,
		GitHubBase:         fileCfg.GitHub.APIURL,
		LinearMode:         linMode,
		LinearEvents:       fileCfg.Linear.Events,
		LinearFilter:       fileCfg.Linear.Filter,
		LinearPollInterval: linInterval,
		LinearAPIKey:       linKey,
		LinearAPIKeySource: linSource,
		LinearBase:         fileCfg.Linear.APIURL,
		LinearApp:          linApp,
	})
}

// OnPollStatus registers a callback invoked after any poller ticks with nil
// when all active pollers are healthy, or a combined error when any fails.
func (s *Server) OnPollStatus(fn func(error)) {
	s.pollMu.Lock()
	s.pollStatusFn = fn
	s.pollMu.Unlock()
	for _, p := range s.pollers {
		name := p.Name()
		p.SetOnStatus(func(err error) {
			s.pollMu.Lock()
			if err != nil {
				s.pollErrs[name] = err
			} else {
				delete(s.pollErrs, name)
			}
			cb := s.pollStatusFn
			var combined error
			if len(s.pollErrs) > 0 {
				names := make([]string, 0, len(s.pollErrs))
				for k := range s.pollErrs {
					names = append(names, k)
				}
				slices.Sort(names)
				parts := make([]string, 0, len(names))
				for _, k := range names {
					parts = append(parts, s.pollErrs[k].Error())
				}
				combined = fmt.Errorf("%s", strings.Join(parts, "; "))
			}
			s.pollMu.Unlock()
			if cb != nil {
				cb(combined)
			}
		})
	}
}

// StreamLocal runs all active pollers and streams normalized event messages
// in-process using the same sequence/gap protocol as GET /v1/stream?after=<cursor>.
func (s *Server) StreamLocal(ctx context.Context, after int64, emit func(event.Message) error) error {
	go s.db.Maintain(ctx)
	for _, p := range s.pollers {
		go p.Run(ctx)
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
