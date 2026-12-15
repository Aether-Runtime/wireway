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
	"github.com/Aether-Runtime/wireway/internal/store"
	"github.com/Aether-Runtime/wireway/internal/trigger"
)

func configFingerprint(files []string) string {
	h := sha256.New()
	for _, path := range files {
		info, err := os.Lstat(path)
		if err != nil {
			fmt.Fprintf(h, "%q %v ", path, err)
			continue
		}
		fmt.Fprintf(h, "%q %v ", path, info.Mode())
		if info.Mode()&os.ModeSymlink != 0 && path != check.ConfigDir()+"/secrets.toml" {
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

func (d *Daemon) reload(force bool) []trigger.Problem {
	base := check.ConfigDir()
	files, _ := filepath.Glob(base + "/triggers/*.toml")
	localHash := ""
	if d.local != nil {
		localHash = d.local.Fingerprint()
	}
	fingerprint := configFingerprint(append(files, base+"/config.toml", base+"/secrets.toml", check.State()+"/token")) + ":" + localHash
	if !force && fingerprint == d.configHash {
		return nil
	}
	d.configHash = fingerprint
	d.loadHost()
	token := check.Token()
	problems := d.loadTriggers(files)
	d.db.Atomic(d.recordRedTriggers)
	streamLocal := ""
	if d.cfg.Server == "local" {
		streamLocal = localHash
	}
	d.configureStream(d.cfg.Server, token, streamLocal)
	return problems
}

func (d *Daemon) loadHost() {
	cfg, err := check.Read()
	secrets, secretErr := check.Secrets()
	d.configError = ""
	if err != nil {
		d.configError = err.Error()
		if len(cfg.Roots) == 0 {
			cfg.Roots = []string{"~/wireway"}
		}
		cfg.Max = 1
	} else if secretErr != nil {
		d.configError = secretErr.Error()
	}
	d.cfg = cfg
	d.secrets = secrets
}

func (d *Daemon) loadTriggers(paths []string) []trigger.Problem {
	d.triggers = nil
	d.red = map[string]string{}
	d.invalid = map[string]bool{}
	host := d.hostProblems()
	problems := []trigger.Problem{}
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
					d.invalid[spec.Name] = true
					d.red[spec.Name] = joined
					seen[spec.Name] = true
				}
				d.triggers = append(d.triggers, spec)
			}
			problems = append(problems, issues...)
			continue
		}
		for _, spec := range specs {
			if seen[spec.Name] {
				issue := trigger.Problem{File: path, Line: 1, Level: "error", Message: "duplicate trigger name " + spec.Name}
				problems = append(problems, issue)
				spec.Schedule = nil
				d.invalid[spec.Name] = true
				d.red[spec.Name] = issue.String()
				continue
			}
			seen[spec.Name] = true
			for _, msg := range d.checkTrigger(spec, host) {
				problems = append(problems, trigger.Problem{File: path, Line: 1, Level: "error", Message: msg})
			}
			d.triggers = append(d.triggers, spec)
		}
	}
	return problems
}

func (d *Daemon) hostProblems() []string {
	host := d.cfg.Host()
	if d.configError != "" {
		host = append(host, d.configError)
	}
	return host
}

func (d *Daemon) checkTrigger(spec trigger.Trigger, host []string) []string {
	problems := d.cfg.Check(spec, d.secrets)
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
