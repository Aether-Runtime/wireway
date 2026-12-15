package daemon

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/check"
	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/store"
	"github.com/Aether-Runtime/wireway/internal/trigger"
)

func configFingerprint(files []string) string {
	h := sha256.New()
	secretsPath := config.ConfigDir() + "/secrets.toml"
	for _, path := range files {
		info, err := os.Lstat(path)
		if err != nil {
			fmt.Fprintf(h, "%q %v ", path, err)
			continue
		}
		fmt.Fprintf(h, "%q %v ", path, info.Mode())
		if info.Mode()&os.ModeSymlink != 0 && path != secretsPath {
			info, err = os.Stat(path)
		}
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(path)
		fmt.Fprintf(h, "%d %v ", len(data), err)
		h.Write(data)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

type reloadedState struct {
	fingerprint string
	cfg         config.Config
	secrets     map[string]string
	configError string
	token       string
	localHash   string
	triggers    []trigger.Trigger
	red         map[string]string
	invalid     map[string]bool
	problems    []trigger.Problem
}

// reload reads config, triggers, and CLI requirements without holding d.mu so
// slow subprocess checks (e.g. `cli --version`) never block unrelated daemon RPCs.
func (d *Daemon) reload(force bool) []trigger.Problem {
	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()

	d.mu.Lock()
	prevHash := d.configHash
	local := d.local
	d.mu.Unlock()

	base := config.ConfigDir()
	files, _ := filepath.Glob(base + "/triggers/*.toml")
	localHash := ""
	if local != nil {
		localHash = local.Fingerprint()
	}
	fingerprint := configFingerprint(append(files, base+"/config.toml", base+"/secrets.toml", config.State()+"/token")) + ":" + localHash
	if !force && fingerprint == prevHash {
		return nil
	}

	next := loadConfigSnapshot(files, fingerprint, localHash)

	d.mu.Lock()
	d.configHash = next.fingerprint
	d.cfg = next.cfg
	d.secrets = next.secrets
	d.configError = next.configError
	d.triggers = next.triggers
	d.red = next.red
	d.invalid = next.invalid
	d.db.Atomic(d.recordRedTriggers)
	streamLocal := ""
	if d.cfg.Server == "local" {
		streamLocal = next.localHash
	}
	d.configureStream(d.cfg.Server, next.token, streamLocal)
	d.mu.Unlock()
	return next.problems
}

func loadConfigSnapshot(paths []string, fingerprint, localHash string) reloadedState {
	cfg, err := config.Read()
	secrets, secretErr := config.Secrets()
	configError := ""
	if err != nil {
		configError = err.Error()
		if len(cfg.Roots) == 0 {
			cfg.Roots = []string{"~/wireway"}
		}
		cfg.Max = 1
	} else if secretErr != nil {
		configError = secretErr.Error()
	}
	host := check.Host(cfg)
	if configError != "" {
		host = append(host, configError)
	}

	st := reloadedState{
		fingerprint: fingerprint,
		cfg:         cfg,
		secrets:     secrets,
		configError: configError,
		token:       config.Token(),
		localHash:   localHash,
		red:         map[string]string{},
		invalid:     map[string]bool{},
		problems:    []trigger.Problem{},
	}
	seen := map[string]bool{}
	for _, path := range paths {
		specs, issues := trigger.ReadAll(path)
		if len(issues) > 0 {
			var reasons []string
			for _, issue := range issues {
				reasons = append(reasons, issue.String())
			}
			joined := strings.Join(reasons, ", ")
			for _, spec := range specs {
				spec.Schedule = nil
				if spec.Name != "" {
					st.invalid[spec.Name] = true
					st.red[spec.Name] = joined
					seen[spec.Name] = true
				}
				st.triggers = append(st.triggers, spec)
			}
			st.problems = append(st.problems, issues...)
			continue
		}
		for _, spec := range specs {
			if seen[spec.Name] {
				issue := trigger.Problem{File: path, Line: 1, Level: "error", Message: "duplicate trigger name " + spec.Name}
				st.problems = append(st.problems, issue)
				spec.Schedule = nil
				st.invalid[spec.Name] = true
				st.red[spec.Name] = issue.String()
				continue
			}
			seen[spec.Name] = true
			trigProblems := check.Trigger(cfg, spec, secrets)
			if len(host)+len(trigProblems) > 0 {
				st.red[spec.Name] = strings.Join(slices.Concat(host, trigProblems), ", ")
			}
			for _, msg := range trigProblems {
				st.problems = append(st.problems, trigger.Problem{File: path, Line: 1, Level: "error", Message: msg})
			}
			st.triggers = append(st.triggers, spec)
		}
	}
	return st
}

func (d *Daemon) hostProblems() []string {
	host := check.Host(d.cfg)
	if d.configError != "" {
		host = append(host, d.configError)
	}
	return host
}

func (d *Daemon) checkTrigger(spec trigger.Trigger, host []string) []string {
	problems := check.Trigger(d.cfg, spec, d.secrets)
	if len(host)+len(problems) == 0 {
		delete(d.red, spec.Name)
	} else {
		d.red[spec.Name] = strings.Join(slices.Concat(host, problems), ", ")
	}
	return problems
}

func (d *Daemon) ready(spec trigger.Trigger) bool {
	if d.invalid[spec.Name] {
		return false
	}
	previous := d.red[spec.Name]
	d.checkTrigger(spec, d.hostProblems())
	if previous != d.red[spec.Name] {
		d.db.Atomic(d.recordRedTriggers)
	}
	return d.red[spec.Name] == ""
}

func (d *Daemon) recordRedTriggers() {
	previous := store.Decode[map[string]string](d.db.Get("red"))
	d.db.Set("red", string(store.JSON(d.red)))
	for _, spec := range d.triggers {
		name := spec.Name
		reason := d.red[name]
		if reason == "" || previous[name] != "" {
			continue
		}
		notice := event.New("wireway.trigger.red", "wireway:"+name, event.Data{"trigger": name, "reason": reason})
		d.ingest(store.JSON(notice), false)
	}
}
