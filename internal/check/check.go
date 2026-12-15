// Package check performs preflight validation of host setup and trigger requirements.
package check

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/match"
	"github.com/Aether-Runtime/wireway/internal/render"
	"github.com/Aether-Runtime/wireway/internal/trigger"
)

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

func Host(c config.Config) []string {
	var errs []string
	if !executable(c.Shell) {
		errs = append(errs, "shell must be executable")
	}
	if c.Path == "" {
		errs = append(errs, "path is unset (run wireway daemon install or set path in config.toml)")
	}
	for _, root := range c.Roots {
		if !config.Exists(render.Expand(root)) {
			errs = append(errs, "missing root "+root)
		}
	}
	return errs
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

func connectionErrors(c config.Config, t trigger.Trigger) []string {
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

func Trigger(c config.Config, t trigger.Trigger, secrets map[string]string) []string {
	errs := connectionErrors(c, t)
	path := c.EffectivePath()
	for _, r := range t.Requires {
		if k := r["secret"]; k != "" {
			if _, ok := secrets[k]; !ok {
				errs = append(errs, "missing secret "+k)
			}
		}
		if v := r["cli"]; v != "" && !cliAvailable(path, v) {
			errs = append(errs, "missing or incompatible cli "+v)
		}
	}
	return errs
}
