package linear

import (
	"slices"
	"testing"
)

func TestUpdateWithSeveralChanges(t *testing.T) {
	payload := []byte(`{
      "organizationId":"workspace",
      "type":"Issue","action":"update","actor":{"id":"app"},
      "updatedFrom":{"labelIds":["1"],"assigneeId":null,"stateId":"active"},
      "data":{"identifier":"A-1","state":{"type":"completed"},
         "labels":[{"id":"1","name":"old"},{"id":"2","name":"release"},{"id":"3","name":"docs"}]}
    }`)
	scope, events, err := Normalize(payload, "app")
	if err != nil || scope != "workspace" {
		t.Fatalf("routing failed: %s %v", scope, err)
	}
	var kinds []string
	for _, e := range events {
		if e.Subject != "linear:A-1" || !e.Actor.Self {
			t.Fatal(e)
		}
		kinds = append(kinds, e.Type)
	}
	want := []string{"linear.issue.labeled", "linear.issue.labeled", "linear.issue.assigned", "linear.issue.closed"}
	if !slices.Equal(kinds, want) {
		t.Fatal(kinds)
	}
	if events[0].Data["label"] != "release" || events[1].Data["label"] != "docs" {
		t.Fatal("label changes were not isolated")
	}
}

func TestCommentFallbacks(t *testing.T) {
	var d delivery
	d.URL = "https://linear.app/workspace/issue/ABC-7/title#comment"
	d.Data.UserID, d.Data.IssueID = "user-id", "issue-id"
	d.Actor.Name = "Actor"
	check := func(subject, author string) {
		t.Helper()
		e := d.comment()
		got, _ := e.Get("comment.author")
		if e.Subject != subject || got != author {
			t.Fatalf("got %s by %v, want %s by %s", e.Subject, got, subject, author)
		}
	}
	check("linear:ABC-7", "Actor")
	d.Data.Issue.Identifier, d.Data.User.Name = "TEAM-8", "Creator"
	check("linear:TEAM-8", "Creator")
	d.URL, d.Data.Issue.Identifier, d.Data.User.Name, d.Actor.Name = "", "", "", ""
	check("linear:issue-id", "user-id")
}
