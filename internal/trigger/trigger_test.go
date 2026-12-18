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
		"empty default dir": `
[defaults]
dir = ""

[[trigger]]
name = "one"
on = "github.issue.labeled"
run = "true"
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

func TestMultiTriggerDefaults(t *testing.T) {
	doc := `
[defaults]
match = { repo = "acme/web", draft = false }
dir = "~/wt/web/review-{number}"
thread = "{repo}:review-{number}"
requires = [{ cli = "claude" }]
limits = { time = "30m" }

[[trigger]]
name = "review"
on = ["github.pull_request.opened", "github.pull_request.updated"]
match = { "head.fork" = false }
run = "review-pr {thread}"

[[trigger]]
name = "cleanup"
on = ["github.pull_request.merged", "github.pull_request.closed"]
match = { draft = true }
requires = []
limits = { time = "5m" }
run = "rm -rf {dir}"
`
	specs, issues := ParseAll("review.toml", []byte(doc))
	if len(issues) > 0 {
		t.Fatalf("unexpected problems: %v", issues)
	}
	if len(specs) != 2 {
		t.Fatalf("expected 2 triggers, got %d", len(specs))
	}
	rev, clean := specs[0], specs[1]
	if rev.Dir != "~/wt/web/review-{number}" || rev.Thread != "{repo}:review-{number}" || rev.Limits.Time != "30m" {
		t.Fatalf("defaults not inherited on review: %+v", rev)
	}
	if rev.Match["repo"] != "acme/web" || rev.Match["draft"] != false || rev.Match["head.fork"] != false {
		t.Fatalf("match not merged on review: %+v", rev.Match)
	}
	if len(rev.Requires) != 1 || rev.Requires[0]["cli"] != "claude" {
		t.Fatalf("requires not inherited on review: %+v", rev.Requires)
	}
	if clean.Match["repo"] != "acme/web" || clean.Match["draft"] != true {
		t.Fatalf("match override failed on cleanup: %+v", clean.Match)
	}
	if len(clean.Requires) != 0 {
		t.Fatalf("explicit empty requires should override defaults: %+v", clean.Requires)
	}
	if clean.Limits.Time != "5m" {
		t.Fatalf("explicit limits should override defaults: %+v", clean.Limits)
	}
}

func TestMatchKeyValidationAndMultiErrorReporting(t *testing.T) {
	// Misspelled match key is caught.
	doc := `
extra = 1
on = "github.issue.labeled"
match = { lable = "agent" }
run = "echo {nmber}"
`
	_, issues := ParseAll("bad.toml", []byte(doc))
	if len(issues) < 3 {
		t.Fatalf("expected all 3 errors reported in one pass (unknown key, unknown match field, unknown placeholder), got %d: %v", len(issues), issues)
	}

	// Wildcard event accepts fields present on at least one matched event type.
	wild := `
on = "github.*"
match = { label = "agent", "actor.name" = { is = "me" } }
run = "true"
`
	if _, issues := ParseAll("wild.toml", []byte(wild)); len(issues) > 0 {
		t.Fatalf("unexpected errors for wildcard match: %v", issues)
	}

	// Webhook dynamic body.* and headers.* match keys remain valid.
	hook := `
on = "webhook.deploy"
match = { "body.stage" = "prod", "headers.x-env" = "us" }
run = "true"
`
	if _, issues := ParseAll("hook.toml", []byte(hook)); len(issues) > 0 {
		t.Fatalf("unexpected errors for webhook match: %v", issues)
	}
}

func TestOnBusyDebounceAndCompoundMatchers(t *testing.T) {
	doc := `
[defaults]
match = { repo = "acme/web" }
on_busy = "coalesce"
debounce = "15s"

[[trigger]]
name = "pr-chat"
on = ["github.pull_request.comment", "github.issue.comment"]
match = { "comment.body" = { contains = "@claude", not = { contains = "<!-- wireway -->" } } }
on_busy = "cancel"
thread = "{repo}#{number}"
run = "echo {comment.body}"

[[trigger]]
name = "re-review"
on = "github.pull_request.updated"
thread = "{repo}:review-{number}"
run = "echo {head.sha}"
`
	specs, issues := ParseAll("chat.toml", []byte(doc))
	if len(issues) > 0 {
		t.Fatalf("unexpected issues: %v", issues)
	}
	if len(specs) != 2 {
		t.Fatalf("expected 2 specs, got %d", len(specs))
	}
	if specs[0].OnBusy != "cancel" || specs[0].Debounce != "15s" {
		t.Fatalf("unexpected spec[0]: %+v", specs[0])
	}
	if specs[1].OnBusy != "coalesce" || specs[1].Debounce != "15s" {
		t.Fatalf("defaults not inherited on spec[1]: %+v", specs[1])
	}

	bad := `
on = "github.pull_request.comment"
on_busy = "drop"
debounce = "0s"
limits = { turns = 0 }
match = { bogus = { contains = "x", not = { contains = "y" } } }
run = "true"
`
	_, badIssues := ParseAll("bad_busy.toml", []byte(bad))
	if len(badIssues) < 4 {
		t.Fatalf("expected 4 validation errors (on_busy, debounce, turns, unknown match field), got %v", badIssues)
	}
}

func TestSchemaTypeValidationLockAndExistingThread(t *testing.T) {
	good := `
[defaults]
lock = "{dir}"

[[trigger]]
name = "follow-up"
on = ["github.check.failed", "github.pull_request.review"]
match = { repo = "acme/web", pr = 130 }
thread = "github:{repo}#{pr}"
existing_thread = true
dir = "{thread.dir}"
run = "echo {thread}"
`
	specs, issues := ParseAll("alias.toml", []byte(good))
	if len(issues) > 0 {
		t.Fatalf("unexpected issues: %v", issues)
	}
	if !specs[0].ExistingThread || specs[0].Lock != "{dir}" {
		t.Fatalf("unexpected spec: %+v", specs[0])
	}

	badTypes := `
on = "github.pull_request.opened"
match = { number = "130", draft = "false", pr = { contains = "1" } }
thread = "{thread.dir}"
run = "true"
`
	_, typeIssues := ParseAll("bad_types.toml", []byte(badTypes))
	if len(typeIssues) < 4 {
		t.Fatalf("expected 4 errors (number string, draft string, pr string op, thread.dir in thread), got %v", typeIssues)
	}
}
