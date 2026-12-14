package check

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/pelletier/go-toml/v2"

	"wireway/event"
	"wireway/internal/match"
	"wireway/internal/render"
	"wireway/internal/trigger"
)

type IgnoreRule struct {
	On    any            `toml:"on"`
	Match map[string]any `toml:"match,omitempty"`
}

func (r IgnoreRule) Patterns() []string {
	switch raw := r.On.(type) {
	case string:
		if raw == "" {
			return nil
		}
		return []string{raw}
	case []string:
		return raw
	case []any:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

type Config struct {
	Shell      string            `toml:"shell"`
	Path       string            `toml:"path"`
	Roots      []string          `toml:"roots"`
	Max        int               `toml:"max_runs"`
	Server     string            `toml:"server"`
	Identities map[string]string `toml:"identities"`
	Ignore     []IgnoreRule      `toml:"ignore,omitempty"`
}

func xdg(key, def string) string {
	v := os.Getenv("XDG_" + key + "_HOME")
	if v == "" {
		v = filepath.Join(os.Getenv("HOME"), def)
	}
	return filepath.Join(v, "wireway")
}

func ConfigDir() string { return xdg("CONFIG", ".config") }

func State() string { return xdg("STATE", ".local/state") }

func Socket() string {
	if s := os.Getenv("WIREWAY_SOCKET"); s != "" {
		return s
	}
	return State() + "/wireway.sock"
}

func Read() (Config, error) {
	c := Config{
		Shell:      "/bin/sh",
		Roots:      []string{"~/wireway"},
		Max:        8,
		Identities: map[string]string{},
	}
	b, err := os.ReadFile(ConfigDir() + "/config.toml")
	if err == nil {
		err = toml.Unmarshal(b, &c)
	} else if os.IsNotExist(err) {
		err = nil
	}
	if err == nil && (c.Max < 1 || len(c.Roots) == 0) {
		err = fmt.Errorf("require max_runs > 0 and at least one root")
	}
	if s := os.Getenv("WIREWAY_SHELL"); s != "" {
		c.Shell = s
	}
	c.Server = strings.TrimRight(c.Server, "/")
	return c, err
}

func Write(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".wireway-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	cerr := f.Close()
	if err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	return os.Rename(f.Name(), path)
}

func (c Config) Save() error {
	b, err := toml.Marshal(c)
	if err != nil {
		return err
	}
	return Write(ConfigDir()+"/config.toml", b)
}

func Token() string {
	if env := strings.TrimSpace(os.Getenv("WIREWAY_TOKEN")); env != "" {
		return env
	}
	b, _ := os.ReadFile(State() + "/token")
	return strings.TrimSpace(string(b))
}

func Secrets() (map[string]string, error) {
	v := map[string]string{}
	p := ConfigDir() + "/secrets.toml"
	stat, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return v, nil
	}
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() || stat.Mode().Perm() != 0600 {
		return nil, fmt.Errorf("secrets.toml must be a regular file with mode 0600")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if err = toml.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("invalid secrets.toml")
	}
	for k := range v {
		if !trigger.Secret(k) {
			return nil, fmt.Errorf("invalid secret name %s", k)
		}
	}
	return v, nil
}

func Exists(p string) bool {
	s, e := os.Stat(p)
	return e == nil && s.IsDir()
}

func executable(p string) bool {
	s, e := os.Stat(p)
	return e == nil && s.Mode().IsRegular() && s.Mode()&0111 != 0
}

var versionRE = regexp.MustCompile(`\d+\.\d+\.\d+(?:-[0-9a-zA-Z.-]+)?`)

func findCLI(path, name string) string {
	for _, dir := range filepath.SplitList(path) {
		candidate := filepath.Join(dir, name)
		if executable(candidate) {
			return candidate
		}
	}
	return ""
}

func cliAvailable(path, requirement string) bool {
	name, constraint, versioned := strings.Cut(requirement, "@")
	binary := findCLI(path, name)
	if binary == "" {
		return false
	}
	if !versioned {
		return true
	}
	versions, err := semver.NewConstraint(constraint)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--version")
	cmd.Env = []string{"PATH=" + path, "HOME=" + os.Getenv("HOME")}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return false
	}
	version, err := semver.NewVersion(versionRE.FindString(string(output)))
	return err == nil && versions.Check(version)
}

func (c Config) Host() []string {
	var errs []string
	if !executable(c.Shell) {
		errs = append(errs, "shell must be executable")
	}
	if c.Path == "" {
		errs = append(errs, "path is unset")
	}
	for _, root := range c.Roots {
		if !Exists(render.Expand(root)) {
			errs = append(errs, "missing root "+root)
		}
	}
	for i, rule := range c.Ignore {
		patterns := rule.Patterns()
		if len(patterns) == 0 {
			errs = append(errs, fmt.Sprintf("ignore[%d]: on is required", i))
		}
		for _, pattern := range patterns {
			if pattern == "schedule" || len(match.Types(pattern)) == 0 {
				errs = append(errs, fmt.Sprintf("ignore[%d]: unknown event type %s", i, pattern))
			}
		}
		for key, cond := range rule.Match {
			if err := match.Validate(cond); err != nil {
				errs = append(errs, fmt.Sprintf("ignore[%d]: %s: %s", i, key, err.Error()))
			}
		}
	}
	return errs
}

func (c Config) Ignored(e event.Event) bool {
	for _, rule := range c.Ignore {
		if match.Trigger(e, "", rule.Patterns(), rule.Match, c.Identities[e.Source]) {
			return true
		}
	}
	return false
}

func usesMe(condition any) bool {
	switch value := condition.(type) {
	case []any:
		return slices.ContainsFunc(value, usesMe)
	case map[string]any:
		if value["is"] == "me" {
			return true
		}
		if inner, ok := value["not"]; ok {
			return usesMe(inner)
		}
	}
	return false
}

func matchUsesMe(conditions map[string]any) bool {
	for _, condition := range conditions {
		if usesMe(condition) {
			return true
		}
	}
	return false
}

func (c Config) connectionErrors(t trigger.Trigger) []string {
	var errs []string
	seen := map[string]bool{}
	needServer := false
	needsIdentity := matchUsesMe(t.Match)
	for _, pattern := range t.On {
		for _, kind := range match.Types(pattern) {
			source, _, _ := strings.Cut(kind, ".")
			if source == "wireway" || source == "schedule" || seen[source] {
				continue
			}
			seen[source] = true
			needServer = true
			if needsIdentity && source != "webhook" && c.Identities[source] == "" {
				errs = append(errs, "set identities."+source+" in config.toml")
			}
		}
	}
	if needServer && c.Server == "" {
		errs = append(errs, "set server in config.toml")
	}
	slices.Sort(errs)
	return errs
}

func (c Config) Check(t trigger.Trigger, secrets map[string]string) []string {
	errs := c.connectionErrors(t)
	for _, r := range t.Requires {
		if k := r["secret"]; k != "" {
			if _, ok := secrets[k]; !ok {
				errs = append(errs, "missing secret "+k)
			}
		}
		if v := r["cli"]; v != "" && !cliAvailable(c.Path, v) {
			errs = append(errs, "missing or incompatible cli "+v)
		}
	}
	return errs
}

func (c Config) SetIdentity(source, name string) error {
	c.Identities[source] = name
	return c.Save()
}
