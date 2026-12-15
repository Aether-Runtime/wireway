package serve

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	ghsource "github.com/Aether-Runtime/wireway/source/github"
)

type GitHubConfig struct {
	Mode     string   `toml:"mode"`
	APIURL   string   `toml:"api_url"`
	Interval string   `toml:"interval"`
	Bot      string   `toml:"bot"`
	Events   []string `toml:"events"`
	Queries  []string `toml:"queries"`
}

type LinearConfig struct {
	Mode       string         `toml:"mode"`
	APIURL     string         `toml:"api_url"`
	APIKeyFile string         `toml:"api_key_file"`
	Interval   string         `toml:"interval"`
	AppID      string         `toml:"app_id"`
	Events     []string       `toml:"events"`
	Filter     map[string]any `toml:"filter"`
}

type FileConfig struct {
	Listen    string       `toml:"listen"`
	PublicURL string       `toml:"public_url"`
	DB        string       `toml:"db"`
	NoAuth    bool         `toml:"no_auth"`
	GitHub    GitHubConfig `toml:"github"`
	Linear    LinearConfig `toml:"linear"`
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		return os.Getenv("HOME") + p[1:]
	}
	return p
}

func LoadConfig(path string, explicit bool) (FileConfig, error) {
	if path == "" {
		if !explicit {
			return FileConfig{}, nil
		}
		return FileConfig{}, fmt.Errorf("missing config path")
	}
	path = expandHome(path)
	data, err := os.ReadFile(path)
	if err != nil {
		if !explicit && os.IsNotExist(err) {
			return FileConfig{}, nil
		}
		return FileConfig{}, err
	}
	var cfg FileConfig
	dec := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return FileConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	if cfg.DB != "" {
		cfg.DB = expandHome(cfg.DB)
	}
	if cfg.Linear.APIKeyFile != "" {
		cfg.Linear.APIKeyFile = expandHome(cfg.Linear.APIKeyFile)
	}
	return cfg, nil
}

func validateGitHubConfig(mode string, events []string, interval time.Duration, queries []string, hasToken bool) error {
	switch mode {
	case "", "webhook", "poll":
	default:
		return fmt.Errorf("invalid github mode %q (expected \"webhook\" or \"poll\")", mode)
	}
	for _, ev := range events {
		if !slices.Contains(ghsource.WebhookEvents, ev) {
			return fmt.Errorf("unsupported github event %q", ev)
		}
	}
	if mode == "poll" {
		if !hasToken {
			return fmt.Errorf("github poll mode requires GITHUB_TOKEN or `gh auth login`")
		}
		if interval <= 0 {
			return fmt.Errorf("invalid github poll interval")
		}
	}
	return nil
}

func validateLinearConfig(mode string, events []string, interval time.Duration, hasKey bool) error {
	switch mode {
	case "", "webhook", "poll":
	default:
		return fmt.Errorf("invalid linear mode %q (expected \"webhook\" or \"poll\")", mode)
	}
	for _, ev := range events {
		if !slices.Contains(linearEvents, ev) {
			return fmt.Errorf("unsupported linear event %q", ev)
		}
	}
	if mode == "poll" {
		if !hasKey {
			return fmt.Errorf("linear poll mode requires LINEAR_API_KEY or linear.api_key_file")
		}
		if interval <= 0 {
			return fmt.Errorf("invalid linear poll interval")
		}
	}
	return nil
}

func normalizeLinearAPIURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw != "" {
		return strings.TrimRight(raw, "/")
	}
	if env := strings.TrimSpace(os.Getenv("LINEAR_API_URL")); env != "" {
		return strings.TrimRight(env, "/")
	}
	return "https://api.linear.app/graphql"
}

func normalizeGitHubAPIURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw != "" {
		return strings.TrimRight(raw, "/")
	}
	if env := strings.TrimSpace(os.Getenv("GITHUB_API_URL")); env != "" {
		return strings.TrimRight(env, "/")
	}
	if host := strings.TrimSpace(os.Getenv("GH_HOST")); host != "" && !strings.EqualFold(host, "github.com") {
		host = strings.TrimPrefix(host, "https://")
		host = strings.TrimPrefix(host, "http://")
		host = strings.TrimRight(host, "/")
		return "https://" + host + "/api/v3"
	}
	return ""
}
