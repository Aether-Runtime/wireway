// Package github normalizes GitHub webhooks and API objects into Wireway events.
package github

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/Aether-Runtime/wireway/event"
)

var WebhookEvents = []string{
	"issues",
	"pull_request",
	"pull_request_review",
	"issue_comment",
	"check_suite",
}

type User struct{ Login string }

type Repo struct {
	ID   int64
	Full string `json:"full_name"`
	Fork bool
}

type Ref struct {
	Ref, SHA string
	Repo     *Repo
}

type Label struct{ Name string }

type Item struct {
	Number        int
	Title, Body   string
	URL           string `json:"html_url"`
	User          User
	Labels        []Label
	Head, Base    Ref
	Draft, Merged bool
	PullRequest   *json.RawMessage `json:"pull_request"`
}

func (i Item) IssueFields() event.Data {
	names := make([]string, len(i.Labels))
	for index, label := range i.Labels {
		names[index] = label.Name
	}
	return event.Data{
		"number": i.Number,
		"title":  i.Title,
		"body":   i.Body,
		"author": i.User.Login,
		"url":    i.URL,
		"labels": names,
	}
}

func (r *Repo) IsForkOf(base Repo) bool {
	if r == nil {
		return true
	}
	if r.ID != 0 && base.ID != 0 && r.ID != base.ID {
		return true
	}
	return r.Full != "" && r.Full != base.Full
}

func (i Item) PRFields(base Repo) event.Data {
	fields := i.IssueFields()
	fields["head"] = event.Data{
		"ref":  i.Head.Ref,
		"sha":  i.Head.SHA,
		"fork": i.Head.Repo.IsForkOf(base),
	}
	fields["branch"] = i.Head.Ref
	fields["pr"] = i.Number
	fields["base"] = i.Base.Ref
	fields["draft"] = i.Draft
	return fields
}

type InlineComment struct {
	Path, Body       string
	Line             int
	Original         int `json:"original_line"`
	Position         int `json:"position"`
	OriginalPosition int `json:"original_position"`
}

type delivery struct {
	Action       string
	Installation struct{ ID int64 }
	Repository   Repo
	Sender       User
	Label        Label
	Issue        Item
	PR           Item `json:"pull_request"`
	Comment      struct {
		Body string
		User User
	}
	Review struct {
		ID          int64
		Body, State string
		User        User
	}
	Suite struct {
		App        struct{ Name string }
		Conclusion string
		Branch     string `json:"head_branch"`
		SHA        string `json:"head_sha"`
		PRs        []Item `json:"pull_requests"`
	} `json:"check_suite"`
}

var validRepo = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)

func ValidRepo(name string) bool { return validRepo.MatchString(name) }

// Fetcher retrieves JSON from a GitHub API path (e.g. "/repos/owner/name/...").
type Fetcher func(ctx context.Context, installationID int64, path string, out any) error

// Options controls GitHub webhook normalization.
type Options struct {
	Bot                 string
	RequireInstallation bool
	Fetch               Fetcher
}

func Normalize(ctx context.Context, kind string, body []byte, opts Options) (string, []event.Event, error) {
	var payload delivery
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", nil, err
	}
	if !ValidRepo(payload.Repository.Full) {
		return "", nil, nil
	}
	if opts.RequireInstallation && payload.Installation.ID < 1 {
		return "", nil, nil
	}
	events, err := translate(ctx, kind, payload, opts)
	if err != nil || len(events) == 0 {
		return "", nil, err
	}
	sender := payload.Sender.Login
	actor := event.Actor{Name: sender, Self: opts.Bot != "" && sender == opts.Bot}
	for i := range events {
		events[i].Data["repo"] = payload.Repository.Full
		events[i].Actor = actor
	}
	scope := payload.Repository.Full
	if payload.Installation.ID > 0 {
		scope = fmt.Sprint(payload.Installation.ID)
	}
	return scope, events, nil
}

func translate(ctx context.Context, kind string, payload delivery, opts Options) ([]event.Event, error) {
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
		e, err = review(ctx, payload, opts.Fetch)
	case "issue_comment":
		e, err = comment(ctx, payload, opts.Fetch)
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
	return d.numberedEvent("pull_request."+action, d.PR.Number, d.PR.PRFields(d.Repository))
}

func (d delivery) issue() event.Event {
	if d.Action != "opened" && d.Action != "labeled" {
		return event.Event{}
	}
	fields := d.Issue.IssueFields()
	if d.Action == "labeled" {
		fields["label"] = d.Label.Name
	}
	return d.numberedEvent("issue."+d.Action, d.Issue.Number, fields)
}

func (d delivery) failedChecks() []event.Event {
	if d.Action != "completed" {
		return nil
	}
	switch d.Suite.Conclusion {
	case "failure", "timed_out", "startup_failure":
	default:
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

func comment(ctx context.Context, d delivery, fetch Fetcher) (event.Event, error) {
	if d.Action != "created" {
		return event.Event{}, nil
	}
	if d.Issue.PullRequest == nil {
		fields := d.Issue.IssueFields()
		fields["comment"] = event.Data{"author": d.Comment.User.Login, "body": d.Comment.Body}
		return d.numberedEvent("issue.comment", d.Issue.Number, fields), nil
	}
	var fields event.Data
	if fetch != nil {
		path := fmt.Sprintf("/repos/%s/pulls/%d", d.Repository.Full, d.Issue.Number)
		var pr Item
		if err := fetch(ctx, d.Installation.ID, path, &pr); err != nil {
			return event.Event{}, err
		}
		fields = pr.PRFields(d.Repository)
	} else {
		fields = d.Issue.IssueFields()
		fields["head"] = event.Data{"ref": "", "sha": "", "fork": false}
		fields["branch"] = ""
		fields["pr"] = d.Issue.Number
		fields["base"] = ""
		fields["draft"] = d.Issue.Draft
	}
	fields["comment"] = event.Data{"author": d.Comment.User.Login, "body": d.Comment.Body}
	return d.numberedEvent("pull_request.comment", d.Issue.Number, fields), nil
}

func review(ctx context.Context, d delivery, fetch Fetcher) (event.Event, error) {
	if d.Action != "submitted" {
		return event.Event{}, nil
	}
	comments := []event.Data{}
	if fetch != nil {
		var err error
		comments, err = ReviewComments(ctx, d.Repository.Full, d.PR.Number, d.Review.ID, func(ctx context.Context, path string, out any) error {
			return fetch(ctx, d.Installation.ID, path, out)
		})
		if err != nil {
			return event.Event{}, err
		}
	}
	fields := d.PR.PRFields(d.Repository)
	fields["review"] = event.Data{
		"author":   d.Review.User.Login,
		"body":     d.Review.Body,
		"state":    d.Review.State,
		"comments": comments,
	}
	return d.numberedEvent("pull_request.review", d.PR.Number, fields), nil
}

// ReviewComments fetches and normalizes inline review comments with pagination capped at 20 pages.
func ReviewComments(ctx context.Context, repo string, prNumber int, reviewID int64, get func(ctx context.Context, path string, out any) error) ([]event.Data, error) {
	path := fmt.Sprintf("/repos/%s/pulls/%d/reviews/%d/comments", repo, prNumber, reviewID)
	comments := []event.Data{}
	const pageSize = 100
	const maxPages = 20
	for page := 1; page <= maxPages; page++ {
		var batch []InlineComment
		endpoint := fmt.Sprintf("%s?per_page=%d&page=%d", path, pageSize, page)
		if err := get(ctx, endpoint, &batch); err != nil {
			return nil, err
		}
		for _, c := range batch {
			line := c.Line
			if line == 0 {
				line = c.Original
			}
			if line == 0 {
				line = c.Position
			}
			if line == 0 {
				line = c.OriginalPosition
			}
			comments = append(comments, event.Data{
				"path": c.Path,
				"body": c.Body,
				"line": line,
			})
		}
		if len(batch) < pageSize {
			return comments, nil
		}
	}
	return comments, nil
}
