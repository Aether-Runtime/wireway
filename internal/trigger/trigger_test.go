package trigger

import (
	"os"
	"testing"
)

func TestInvalid(t *testing.T) {
	for _, bad := range []string{
		"on='schedule'\nschedule={at=2030-01-01T09:00:00}",
		"on='schedule'\nschedule={at='2030-01-01T09:00:00Z'}",
		"on='schedule'\nschedule={cron='0 7 * * *',tz='not/a/location'}",
		"on='schedule'\nschedule={cron='30 * * * *',at=2030-01-01T09:00:00Z}",
		"on='github.*'\nrequires=[{secret='WIREWAY_TOKEN'}]",
		"on='webhook.build'\nmatch={foo={wat='what'}}",
		"on='slack.*'",
		"on='github.*'\nthread='{title}'",
		"on='wireway.run.failed'\ndir='{dir}'",
		"on='github.issue.opened'\nlimits={time='-2s'}",
		"on='github.issue.opened'\nrequires=[{cli='a',file='b'}]",
		"name='extra'\non='github.issue.opened'",
	} {
		p := t.TempDir() + "/invalid.toml"
		if err := os.WriteFile(p, []byte(bad+"\nrun='true'"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, issues := Read(p); len(issues) == 0 {
			t.Errorf("unexpectedly accepted %s", bad)
		}
	}
}

func TestMultiTriggerValid(t *testing.T) {
	doc := `
[[trigger]] # first
name = "implement-github"
on = "github.issue.labeled"
match = { repo = "acme/web", label = "agent", "actor.name" = { is = "me" } }
dir = "~/wt/web/ww-{number}"
thread = "{repo}:ww-{number}"
run = "echo {thread}"

[[trigger]]
name = "follow-up"
on = ["github.check.failed", "github.pull_request.review"]
match = { repo = "acme/web", branch = { glob = "ww-*" } }
dir = "~/wt/web/{branch}"
thread = "{repo}:{branch}"
run = "echo {thread}"

[[trigger]]
name = "cleanup"
on = ["github.pull_request.merged", "github.pull_request.closed"]
match = { repo = "acme/web", branch = { glob = "ww-*" } }
dir = "~/wt/web/{branch}"
thread = "{repo}:{branch}"
run = "echo {dir} {head.sha}"
`
	specs, issues := ParseAll("workflow.toml", []byte(doc))
	if len(issues) != 0 {
		t.Fatalf("unexpected issues: %v", issues)
	}
	if len(specs) != 3 {
		t.Fatalf("got %d triggers, want 3", len(specs))
	}
	if specs[0].Name != "implement-github" || specs[1].Name != "follow-up" || specs[2].Name != "cleanup" {
		t.Fatalf("unexpected trigger names: %q, %q, %q", specs[0].Name, specs[1].Name, specs[2].Name)
	}
}

func TestMultiTriggerInvalid(t *testing.T) {
	cases := map[string]string{
		"empty list": `trigger = []`,
		"missing name": `
[[trigger]]
on = "github.issue.labeled"
run = "true"
`,
		"invalid name": `
[[trigger]]
name = "Bad_Name"
on = "github.issue.labeled"
run = "true"
`,
		"duplicate name": `
[[trigger]]
name = "dup"
on = "github.issue.labeled"
run = "true"

[[trigger]]
name = "dup"
on = "github.check.failed"
run = "true"
`,
		"mixed top-level key": `
on = "github.issue.labeled"
[[trigger]]
name = "one"
on = "github.issue.labeled"
run = "true"
`,
		"unknown field inside block": `
[[trigger]]
name = "one"
on = "github.issue.labeled"
run = "true"
bogus = 1
`,
		"bad placeholder in second block": `
[[trigger]]
name = "one"
on = "github.issue.labeled"
run = "true"

[[trigger]]
name = "two"
on = "github.check.failed"
run = "echo {head.sha}"
`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, issues := ParseAll("multi.toml", []byte(doc)); len(issues) == 0 {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}
