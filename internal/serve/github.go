package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/Aether-Runtime/wireway/event"
)

var defaultGitHubClient = &http.Client{Timeout: 20 * time.Second}

func (a githubAPI) httpClient() *http.Client {
	if a.Client != nil {
		return a.Client
	}
	return defaultGitHubClient
}

type githubAPI struct {
	Token  string
	Bot    string
	Base   string
	Client *http.Client
}

type ghUser struct{ Login string }
type ghRepo struct {
	ID   int64
	Full string `json:"full_name"`
	Fork bool
}

type ghRef struct {
	Ref, SHA string
	Repo     *ghRepo
}

type ghLabel struct{ Name string }
type ghItem struct {
	Number        int
	Title, Body   string
	URL           string `json:"html_url"`
	User          ghUser
	Labels        []ghLabel
	Head, Base    ghRef
	Draft, Merged bool
	PullRequest   *json.RawMessage `json:"pull_request"`
}

func (i ghItem) issueFields() event.Data {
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

func (r *ghRepo) isForkOf(base ghRepo) bool {
	if r == nil {
		return true
	}
	if r.ID != 0 && base.ID != 0 && r.ID != base.ID {
		return true
	}
	return r.Full != "" && r.Full != base.Full
}

func (i ghItem) prFields(base ghRepo) event.Data {
	fields := i.issueFields()
	fields["head"] = event.Data{
		"ref":  i.Head.Ref,
		"sha":  i.Head.SHA,
		"fork": i.Head.Repo.isForkOf(base),
	}
	fields["branch"] = i.Head.Ref
	fields["pr"] = i.Number
	fields["base"] = i.Base.Ref
	fields["draft"] = i.Draft
	return fields
}

type ghDelivery struct {
	Action       string
	Installation struct{ ID int64 }
	Repository   ghRepo
	Sender       ghUser
	Label        ghLabel
	Issue        ghItem
	PR           ghItem `json:"pull_request"`
	Comment      struct {
		Body string
		User ghUser
	}
	Review struct {
		ID          int64
		Body, State string
		User        ghUser
	}
	Suite struct {
		App        struct{ Name string }
		Conclusion string
		Branch     string   `json:"head_branch"`
		SHA        string   `json:"head_sha"`
		PRs        []ghItem `json:"pull_requests"`
	} `json:"check_suite"`
}

var validRepo = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)

func ValidRepo(name string) bool { return validRepo.MatchString(name) }

func (a githubAPI) normalize(ctx context.Context, kind string, body []byte) (string, []event.Event, error) {
	var payload ghDelivery
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", nil, err
	}
	if !ValidRepo(payload.Repository.Full) {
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
	scope := payload.Repository.Full
	if payload.Installation.ID > 0 {
		scope = fmt.Sprint(payload.Installation.ID)
	}
	return scope, events, nil
}

func (a githubAPI) translate(ctx context.Context, kind string, payload ghDelivery) ([]event.Event, error) {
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

func (d ghDelivery) numberedEvent(kind string, number int, fields event.Data) event.Event {
	subject := fmt.Sprintf("github:%s#%d", d.Repository.Full, number)
	return event.New("github."+kind, subject, fields)
}

func (d ghDelivery) pullRequest() event.Event {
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

func (d ghDelivery) issue() event.Event {
	if d.Action != "opened" && d.Action != "labeled" {
		return event.Event{}
	}
	fields := d.Issue.issueFields()
	if d.Action == "labeled" {
		fields["label"] = d.Label.Name
	}
	return d.numberedEvent("issue."+d.Action, d.Issue.Number, fields)
}

func (d ghDelivery) failedChecks() []event.Event {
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

func (d ghDelivery) failedCheck(number int) event.Event {
	suite := d.Suite
	fields := event.Data{"name": suite.App.Name, "branch": suite.Branch, "sha": suite.SHA}
	if number > 0 {
		fields["pr"] = number
	}
	subject := "github:" + d.Repository.Full + "@" + suite.SHA
	return event.New("github.check.failed", subject, fields)
}

func (a githubAPI) canCallAPI() bool {
	return a.Client != nil || a.Token != ""
}

func (a githubAPI) comment(ctx context.Context, d ghDelivery) (event.Event, error) {
	if d.Action != "created" || d.Issue.PullRequest == nil {
		return event.Event{}, nil
	}
	var fields event.Data
	if a.canCallAPI() {
		path := fmt.Sprintf("/repos/%s/pulls/%d", d.Repository.Full, d.Issue.Number)
		var pr ghItem
		if err := a.get(ctx, path, &pr); err != nil {
			return event.Event{}, err
		}
		fields = pr.prFields(d.Repository)
	} else {
		fields = d.Issue.issueFields()
		fields["head"] = event.Data{"ref": "", "sha": "", "fork": false}
		fields["branch"] = ""
		fields["pr"] = d.Issue.Number
		fields["base"] = ""
		fields["draft"] = d.Issue.Draft
	}
	fields["comment"] = event.Data{"author": d.Comment.User.Login, "body": d.Comment.Body}
	return d.numberedEvent("pull_request.comment", d.Issue.Number, fields), nil
}

func (a githubAPI) review(ctx context.Context, d ghDelivery) (event.Event, error) {
	if d.Action != "submitted" {
		return event.Event{}, nil
	}
	comments := []event.Data{}
	if a.canCallAPI() {
		var err error
		comments, err = a.reviewComments(ctx, d)
		if err != nil {
			return event.Event{}, err
		}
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

type ghInlineComment struct {
	Path, Body       string
	Line             int
	Original         int `json:"original_line"`
	Position         int `json:"position"`
	OriginalPosition int `json:"original_position"`
}

func (a githubAPI) reviewComments(ctx context.Context, d ghDelivery) ([]event.Data, error) {
	path := fmt.Sprintf("/repos/%s/pulls/%d/reviews/%d/comments", d.Repository.Full, d.PR.Number, d.Review.ID)
	comments := []event.Data{}
	const pageSize = 100
	const maxPages = 20
	for page := 1; page <= maxPages; page++ {
		var batch []ghInlineComment
		endpoint := fmt.Sprintf("%s?per_page=%d&page=%d", path, pageSize, page)
		if err := a.get(ctx, endpoint, &batch); err != nil {
			return nil, err
		}
		for _, comment := range batch {
			line := comment.Line
			if line == 0 {
				line = comment.Original
			}
			if line == 0 {
				line = comment.Position
			}
			if line == 0 {
				line = comment.OriginalPosition
			}
			comments = append(comments, event.Data{
				"path": comment.Path,
				"body": comment.Body,
				"line": line,
			})
		}
		if len(batch) < pageSize {
			return comments, nil
		}
	}
	return comments, nil
}

func (a githubAPI) get(ctx context.Context, path string, out any) error {
	base := a.Base
	if base == "" {
		base = "https://api.github.com"
	}
	client := a.httpClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
