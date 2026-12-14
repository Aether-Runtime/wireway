package serve

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"wireway/event"
)

var DefaultLocalQueries = []string{
	"is:pr author:@me",
	"is:issue assignee:@me",
}

func ResolveGitHubToken() (string, string) {
	if token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); token != "" {
		return token, "GITHUB_TOKEN"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err != nil {
		return "", ""
	}
	if token := strings.TrimSpace(string(out)); token != "" {
		return token, "gh auth token"
	}
	return "", ""
}

func ResolveGitHubLogin() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "api", "user", "--jq", ".login").Output()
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
	ghToken, ghSource := ResolveGitHubToken()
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
