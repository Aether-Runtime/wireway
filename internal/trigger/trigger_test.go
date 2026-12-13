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
