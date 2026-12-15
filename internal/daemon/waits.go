package daemon

import "github.com/Aether-Runtime/wireway/internal/run"

type waitTargets map[string]string

type waitGraph map[string]waitTargets

func (g waitGraph) add(parent string, child run.Job) {
	if g[parent] == nil {
		g[parent] = make(waitTargets)
	}
	g[parent][child.ID] = child.Thread
}

func (g waitGraph) removeRun(id string) {
	delete(g, id)
	for parent, children := range g {
		delete(children, id)
		if len(children) == 0 {
			delete(g, parent)
		}
	}
}

func (g waitGraph) threads() map[string]bool {
	needed := map[string]bool{}
	for _, children := range g {
		for _, thread := range children {
			needed[thread] = true
		}
	}
	return needed
}

func (d *Daemon) wouldCreateWaitCycle(parent string, child run.Job) bool {
	seen := map[string]bool{}
	var visit func(id, thread string) bool
	visit = func(id, thread string) bool {
		if id == parent {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		if d.active[id] == nil {
			for owner, active := range d.active {
				if active.thread == thread && visit(owner, thread) {
					return true
				}
			}
		}
		for next, target := range d.waitingFor[id] {
			if visit(next, target) {
				return true
			}
		}
		return false
	}
	return visit(child.ID, child.Thread)
}
