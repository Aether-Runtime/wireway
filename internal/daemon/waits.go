package daemon

import "github.com/Aether-Runtime/wireway/internal/run"

type waitTarget struct {
	thread string
	lock   string
}

type waitTargets map[string]waitTarget

type waitGraph map[string]waitTargets

func (g waitGraph) add(parent string, child run.Job) {
	if g[parent] == nil {
		g[parent] = make(waitTargets)
	}
	g[parent][child.ID] = waitTarget{thread: child.Thread, lock: child.Lock}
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
		for _, target := range children {
			needed[target.thread] = true
		}
	}
	return needed
}

func (d *Daemon) wouldCreateWaitCycle(parent string, child run.Job) bool {
	seen := map[string]bool{}
	var visit func(id string, target waitTarget) bool
	visit = func(id string, target waitTarget) bool {
		if id == parent {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		if d.active[id] == nil {
			for owner, active := range d.active {
				if active.thread == target.thread || (target.lock != "" && active.lock == target.lock) {
					if visit(owner, waitTarget{thread: active.thread, lock: active.lock}) {
						return true
					}
				}
			}
		}
		for next, nextTarget := range d.waitingFor[id] {
			if visit(next, nextTarget) {
				return true
			}
		}
		return false
	}
	return visit(child.ID, waitTarget{thread: child.Thread, lock: child.Lock})
}
