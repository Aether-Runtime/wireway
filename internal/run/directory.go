package run

import (
	"context"
	"os"
	"sync"

	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/render"
)

type creation struct {
	done   chan struct{}
	reason string
}

type Directories struct {
	mu      sync.Mutex
	entries map[string]*creation
}

func (g *Directories) prepare(ctx context.Context, key string, fn func() string) string {
	g.mu.Lock()
	if g.entries == nil {
		g.entries = map[string]*creation{}
	}
	if pending := g.entries[key]; pending != nil {
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return "limited"
		case <-pending.done:
			return pending.reason
		}
	}
	pending := &creation{done: make(chan struct{})}
	g.entries[key] = pending
	g.mu.Unlock()
	pending.reason = fn()
	g.mu.Lock()
	delete(g.entries, key)
	close(pending.done)
	g.mu.Unlock()
	return pending.reason
}

func (e *execution) validDirectory() bool {
	path, root, err := render.Resolve(e.job.Dir, e.config.Roots)
	return err == nil && path == e.job.Dir && root == e.job.Root
}

func (e *execution) ensureDirectory() string {
	job := e.job
	if !e.validDirectory() {
		return "bad_dir"
	}
	if config.Exists(job.Dir) {
		return ""
	}
	if job.Spec.Ensure != "" {
		if e.auxiliary(job.Root, e.plan.Ensure) != 0 || !config.Exists(job.Dir) {
			return "ensure_failed"
		}
		return ""
	}
	if !job.Default || os.MkdirAll(job.Dir, 0700) != nil {
		return "dir_missing"
	}
	return ""
}
