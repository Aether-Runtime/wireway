package github

import (
	"context"
	"testing"

	"github.com/Aether-Runtime/wireway/event"
)

func TestForkAndSelf(t *testing.T) {
	a := API{Bot: "app[bot]"}
	_, out, err := a.Normalize(context.Background(), "pull_request", []byte(`{"action":"opened","repository":{"full_name":"acme/web","id":1},"installation":{"id":42},"sender":{"login":"app[bot]"},"pull_request":{"number":5,"head":{"ref":"ww-5","repo":{"id":2,"full_name":"fork/web"}}}}`))
	if err != nil || len(out) != 1 || out[0].Data["head"].(event.Data)["fork"] != true || out[0].Data["branch"] != "ww-5" || !out[0].Actor.Self {
		t.Fatal(out, err)
	}
}

func TestFailedCheckWithoutPR(t *testing.T) {
	body := []byte(`{
        "action":"completed", "installation":{"id":42},
        "repository":{"full_name":"acme/web"},
        "check_suite":{"conclusion":"failure","head_branch":"main","pull_requests":[]}
    }`)
	_, events, err := (API{}).Normalize(t.Context(), "check_suite", body)
	if err != nil || len(events) != 1 {
		t.Fatal(events, err)
	}
	fields := events[0].Data
	if _, present := fields["pr"]; present || fields["branch"] != "main" {
		t.Fatal(fields)
	}
}
