package github

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Aether-Runtime/wireway/event"
)

func (a API) Normalize(ctx context.Context, kind string, body []byte) (string, []event.Event, error) {
	var payload delivery
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", nil, err
	}
	if !ValidRepo(payload.Repository.Full) || payload.Installation.ID < 1 {
		return "", nil, nil
	}
	events, err := a.translate(ctx, kind, payload)
	if err != nil || len(events) == 0 {
		return "", nil, err
	}
	sender := payload.Sender.Login
	actor := event.Actor{Name: sender, Self: a.Bot != "" && sender == a.Bot}
	for i := range events {
		events[i].Data["repo"] = payload.Repository.Full
		events[i].Actor = actor
	}
	return fmt.Sprint(payload.Installation.ID), events, nil
}

func (a API) translate(ctx context.Context, kind string, payload delivery) ([]event.Event, error) {
	var e event.Event
	var err error
	switch kind {
	case "check_suite":
		return payload.failedChecks(), nil
	case "pull_request":
		e = payload.pullRequest()
	case "issues":
		e = payload.issue()
	case "pull_request_review":
		e, err = a.review(ctx, payload)
	case "issue_comment":
		e, err = a.comment(ctx, payload)
	}
	if err != nil || e.Type == "" {
		return nil, err
	}
	return []event.Event{e}, nil
}

func (d delivery) numberedEvent(kind string, number int, fields event.Data) event.Event {
	subject := fmt.Sprintf("github:%s#%d", d.Repository.Full, number)
	return event.New("github."+kind, subject, fields)
}

func (d delivery) pullRequest() event.Event {
	action := map[string]string{
		"opened":           "opened",
		"ready_for_review": "ready",
		"synchronize":      "updated",
		"closed":           "closed",
	}[d.Action]
	if action == "" {
		return event.Event{}
	}
	if action == "closed" && d.PR.Merged {
		action = "merged"
	}
	return d.numberedEvent("pull_request."+action, d.PR.Number, d.PR.prFields(d.Repository))
}

func (d delivery) issue() event.Event {
	if d.Action != "opened" && d.Action != "labeled" {
		return event.Event{}
	}
	fields := d.Issue.issueFields()
	if d.Action == "labeled" {
		fields["label"] = d.Label.Name
	}
	return d.numberedEvent("issue."+d.Action, d.Issue.Number, fields)
}

func (d delivery) failedChecks() []event.Event {
	if d.Action != "completed" || d.Suite.Conclusion != "failure" {
		return nil
	}
	seen := map[int]bool{}
	var events []event.Event
	for _, pr := range d.Suite.PRs {
		if pr.Number < 1 || seen[pr.Number] {
			continue
		}
		seen[pr.Number] = true
		events = append(events, d.failedCheck(pr.Number))
	}
	if len(events) == 0 {
		return []event.Event{d.failedCheck(0)}
	}
	return events
}

func (d delivery) failedCheck(number int) event.Event {
	suite := d.Suite
	fields := event.Data{"name": suite.App.Name, "branch": suite.Branch, "sha": suite.SHA}
	if number > 0 {
		fields["pr"] = number
	}
	subject := "github:" + d.Repository.Full + "@" + suite.SHA
	return event.New("github.check.failed", subject, fields)
}

func (a API) comment(ctx context.Context, d delivery) (event.Event, error) {
	if d.Action != "created" || d.Issue.PullRequest == nil {
		return event.Event{}, nil
	}
	path := fmt.Sprintf("/repos/%s/pulls/%d", d.Repository.Full, d.Issue.Number)
	var pr item
	if err := a.get(ctx, d.Installation.ID, path, &pr); err != nil {
		return event.Event{}, err
	}
	fields := pr.prFields(d.Repository)
	fields["comment"] = event.Data{"author": d.Comment.User.Login, "body": d.Comment.Body}
	return d.numberedEvent("pull_request.comment", d.Issue.Number, fields), nil
}

func (a API) review(ctx context.Context, d delivery) (event.Event, error) {
	if d.Action != "submitted" {
		return event.Event{}, nil
	}
	comments, err := a.reviewComments(ctx, d)
	if err != nil {
		return event.Event{}, err
	}
	fields := d.PR.prFields(d.Repository)
	fields["review"] = event.Data{
		"author":   d.Review.User.Login,
		"body":     d.Review.Body,
		"state":    d.Review.State,
		"comments": comments,
	}
	return d.numberedEvent("pull_request.review", d.PR.Number, fields), nil
}

type inlineComment struct {
	Path, Body string
	Line       int
	Original   int `json:"original_line"`
}

func (a API) reviewComments(ctx context.Context, d delivery) ([]event.Data, error) {
	path := fmt.Sprintf("/repos/%s/pulls/%d/reviews/%d/comments", d.Repository.Full, d.PR.Number, d.Review.ID)
	comments := []event.Data{}
	const pageSize = 100
	for page := 1; ; page++ {
		var batch []inlineComment
		endpoint := fmt.Sprintf("%s?per_page=%d&page=%d", path, pageSize, page)
		if err := a.get(ctx, d.Installation.ID, endpoint, &batch); err != nil {
			return nil, err
		}
		for _, comment := range batch {
			if comment.Line == 0 {
				comment.Line = comment.Original
			}
			comments = append(comments, event.Data{
				"path": comment.Path,
				"body": comment.Body,
				"line": comment.Line,
			})
		}
		if len(batch) < pageSize {
			return comments, nil
		}
	}
}
