package run

import (
	"github.com/Aether-Runtime/wireway/internal/render"
)

type Command struct {
	Source string
	Env    []string
}

type Requirement struct {
	Kind  string
	Value string
	Check Command
}

type Plan struct {
	Main         Command
	Ensure       Command
	Requirements []Requirement
}

func shellCommand(values render.Context, src string) (Command, error) {
	source, env, err := values.Shell(src)
	return Command{Source: source, Env: env}, err
}

func (j Job) Plan() (Plan, error) {
	var plan Plan
	values := j.Context()
	var err error
	if len(j.Args) > 0 {
		plan.Main.Source, err = values.Args(j.Args)
	} else {
		plan.Main, err = shellCommand(values, j.Spec.Run)
	}
	if err != nil {
		return Plan{}, err
	}
	plan.Ensure, err = shellCommand(values, j.Spec.Ensure)
	if err != nil {
		return Plan{}, err
	}
	for _, item := range j.Spec.Requires {
		for kind, value := range item {
			if kind == "cli" {
				continue
			}
			req := Requirement{Kind: kind, Value: value}
			if kind == "check" {
				req.Check, err = shellCommand(values, value)
				if err != nil {
					return Plan{}, err
				}
			}
			plan.Requirements = append(plan.Requirements, req)
		}
	}
	return plan, nil
}
