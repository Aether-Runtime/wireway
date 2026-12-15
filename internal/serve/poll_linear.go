package serve

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	linsource "github.com/Aether-Runtime/wireway/source/linear"
)

var (
	linearEvents        = []string{"issues", "comments"}
	defaultLinearClient = &http.Client{Timeout: 20 * time.Second}
)

const (
	linearPollQuery = `query WirewayPoll($filter: IssueFilter, $first: Int!, $after: String) {
  organization {
    id
  }
  issues(filter: $filter, first: $first, after: $after, orderBy: updatedAt) {
    nodes {
      id
      identifier
      title
      description
      createdAt
      updatedAt
      team {
        key
        name
      }
      state {
        type
      }
      creator {
        id
        name
        email
      }
      assignee {
        id
        name
        email
      }
      labels {
        nodes {
          id
          name
        }
      }
      comments(first: 50) {
        nodes {
          id
          body
          createdAt
          user {
            id
            name
            email
          }
        }
      }
      history(first: 50) {
        nodes {
          id
          createdAt
          actor {
            id
            name
            email
          }
          addedLabelIds
          toAssigneeId
          toState {
            type
          }
        }
      }
    }
    pageInfo {
      hasNextPage
      endCursor
    }
  }
}`
	linearPageSize = 50
	maxLinearPages = 20
)

func defaultLinearFilter() map[string]any {
	return map[string]any{
		"assignee": map[string]any{
			"isMe": map[string]any{"eq": true},
		},
	}
}

type linearPoller struct {
	db       *store
	apiURL   string
	apiKey   string
	appID    string
	client   *http.Client
	filter   map[string]any
	events   map[string]bool
	interval time.Duration

	mu        sync.Mutex
	rateReset time.Time
	lastErr   string
	onStatus  func(error)
}

func newLinearPoller(db *store, apiURL, apiKey, appID string, client *http.Client, filter map[string]any, events []string, interval time.Duration) *linearPoller {
	ev := make(map[string]bool, len(events))
	for _, name := range events {
		ev[name] = true
	}
	if len(filter) == 0 {
		filter = defaultLinearFilter()
	}
	return &linearPoller{
		db:       db,
		apiURL:   apiURL,
		apiKey:   apiKey,
		appID:    appID,
		client:   client,
		filter:   filter,
		events:   ev,
		interval: interval,
	}
}

func (p *linearPoller) Name() string            { return "linear" }
func (p *linearPoller) Interval() time.Duration { return p.interval }
func (p *linearPoller) Run(ctx context.Context) { p.run(ctx) }
func (p *linearPoller) Tick(ctx context.Context) {
	p.tick(ctx)
}
func (p *linearPoller) PollOnce(ctx context.Context) error { return p.pollOnce(ctx) }
func (p *linearPoller) SetOnStatus(fn func(error)) {
	p.mu.Lock()
	p.onStatus = fn
	p.mu.Unlock()
}

func (p *linearPoller) httpClient() *http.Client {
	if p.client != nil {
		return p.client
	}
	return defaultLinearClient
}

func (p *linearPoller) run(ctx context.Context) {
	p.tick(ctx)
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.tick(ctx)
		}
	}
}

func (p *linearPoller) tick(ctx context.Context) {
	err := p.pollOnce(ctx)
	if ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	prev := p.lastErr
	cb := p.onStatus
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	p.lastErr = msg
	p.mu.Unlock()
	if msg != prev {
		if msg != "" {
			fmt.Fprintf(os.Stderr, "wireway: linear poll error: %s\n", msg)
		} else {
			fmt.Fprintf(os.Stderr, "wireway: linear poll recovered\n")
		}
	}
	if cb != nil {
		cb(err)
	}
}

type linearGQLRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
}

type linearGQLResponse struct {
	Data struct {
		Organization struct {
			ID string `json:"id"`
		} `json:"organization"`
		Issues struct {
			Nodes    []linearPolledIssue `json:"nodes"`
			PageInfo struct {
				HasNextPage bool   `json:"hasNextPage"`
				EndCursor   string `json:"endCursor"`
			} `json:"pageInfo"`
		} `json:"issues"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

type linearPolledIssue struct {
	ID          string `json:"id"`
	Identifier  string `json:"identifier"`
	Title       string `json:"title"`
	Description string `json:"description"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
	Team        struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	} `json:"team"`
	State struct {
		Type string `json:"type"`
	} `json:"state"`
	Creator  *linsource.Person `json:"creator"`
	Assignee *linsource.Person `json:"assignee"`
	Labels   struct {
		Nodes []linsource.Label `json:"nodes"`
	} `json:"labels"`
	Comments struct {
		Nodes []linearPolledComment `json:"nodes"`
	} `json:"comments"`
	History struct {
		Nodes []linearPolledHistory `json:"nodes"`
	} `json:"history"`
}

type linearPolledComment struct {
	ID        string            `json:"id"`
	Body      string            `json:"body"`
	CreatedAt string            `json:"createdAt"`
	User      *linsource.Person `json:"user"`
}

type linearPolledHistory struct {
	ID            string            `json:"id"`
	CreatedAt     string            `json:"createdAt"`
	Actor         *linsource.Person `json:"actor"`
	AddedLabelIDs []string          `json:"addedLabelIds"`
	ToAssigneeID  string            `json:"toAssigneeId"`
	ToState       *struct {
		Type string `json:"type"`
	} `json:"toState"`
}

type linearIssueSnapshot struct {
	UpdatedAt       string            `json:"updated_at"`
	StateType       string            `json:"state_type"`
	AssigneeID      string            `json:"assignee_id"`
	LabelIDs        []string          `json:"label_ids"`
	CommentIDs      []string          `json:"comment_ids"`
	LabelHistoryIDs map[string]string `json:"label_history_ids,omitempty"`
	AssignHistoryID string            `json:"assign_history_id,omitempty"`
	CloseHistoryID  string            `json:"close_history_id,omitempty"`
}

func (p *linearPoller) pollOnce(ctx context.Context) error {
	p.mu.Lock()
	reset := p.rateReset
	p.mu.Unlock()
	if !reset.IsZero() && time.Now().Before(reset) {
		return nil
	}

	bootStr, _, err := p.db.getPollState(ctx, "linear_meta", "bootstrapped")
	if err != nil {
		return err
	}
	bootstrapped := bootStr == "1"
	cursor, _, err := p.db.getPollState(ctx, "linear_meta", "cursor")
	if err != nil {
		return err
	}

	filter := p.filter
	if bootstrapped && cursor != "" {
		since := cursor
		if ts, err := parseLinearTime(cursor); err == nil {
			since = ts.Add(-time.Second).UTC().Format(time.RFC3339)
		}
		filter = map[string]any{
			"and": []any{
				p.filter,
				map[string]any{
					"updatedAt": map[string]any{"gte": since},
				},
			},
		}
	}

	scope, issues, err := p.fetchIssues(ctx, filter)
	if err != nil {
		return err
	}
	if scope == "" {
		scope = "default"
	}

	maxUpdated := cursor
	for _, issue := range issues {
		if afterLinearTime(issue.UpdatedAt, maxUpdated) {
			maxUpdated = issue.UpdatedAt
		}
		if err := p.processIssue(ctx, scope, issue, bootstrapped, cursor); err != nil {
			return err
		}
	}

	if maxUpdated != "" && maxUpdated != cursor {
		if err := p.db.setPollState(ctx, "linear_meta", "cursor", maxUpdated); err != nil {
			return err
		}
	}
	if !bootstrapped {
		if err := p.db.setPollState(ctx, "linear_meta", "bootstrapped", "1"); err != nil {
			return err
		}
	}
	return nil
}

func (p *linearPoller) fetchIssues(ctx context.Context, filter map[string]any) (string, []linearPolledIssue, error) {
	var all []linearPolledIssue
	var scope string
	var after any
	for page := 0; page < maxLinearPages; page++ {
		vars := map[string]any{
			"filter": filter,
			"first":  linearPageSize,
		}
		if after != nil {
			vars["after"] = after
		}
		resp, err := p.doGraphQL(ctx, linearPollQuery, vars)
		if err != nil {
			return "", nil, err
		}
		if scope == "" && resp.Data.Organization.ID != "" {
			scope = resp.Data.Organization.ID
		}
		all = append(all, resp.Data.Issues.Nodes...)
		if !resp.Data.Issues.PageInfo.HasNextPage || resp.Data.Issues.PageInfo.EndCursor == "" {
			break
		}
		after = resp.Data.Issues.PageInfo.EndCursor
	}
	return scope, all, nil
}

func (p *linearPoller) doGraphQL(ctx context.Context, query string, vars map[string]any) (*linearGQLResponse, error) {
	payload, err := json.Marshal(linearGQLRequest{Query: query, Variables: vars})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		req.Header.Set("Authorization", p.apiKey)
	}
	res, err := p.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 10<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusTooManyRequests {
		p.recordRateLimit(res.Header)
		return nil, fmt.Errorf("linear api: HTTP 429 rate limited")
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("linear api: HTTP %d (check LINEAR_API_KEY)", res.StatusCode)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("linear api: HTTP %d", res.StatusCode)
	}
	var parsed linearGQLResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("linear api: decode response: %w", err)
	}
	if len(parsed.Errors) > 0 {
		msgs := make([]string, 0, len(parsed.Errors))
		for _, e := range parsed.Errors {
			if e.Message != "" {
				msgs = append(msgs, e.Message)
			}
		}
		return nil, fmt.Errorf("linear graphql: %s", strings.Join(msgs, "; "))
	}
	return &parsed, nil
}

func (p *linearPoller) recordRateLimit(h http.Header) {
	var until time.Time
	if ra := strings.TrimSpace(h.Get("Retry-After")); ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil && secs > 0 {
			until = time.Now().Add(time.Duration(secs) * time.Second)
		}
	}
	if until.IsZero() {
		if reset := strings.TrimSpace(h.Get("X-RateLimit-Requests-Reset")); reset != "" {
			if n, err := strconv.ParseInt(reset, 10, 64); err == nil && n > 0 {
				if n > 1e12 {
					until = time.UnixMilli(n)
				} else {
					until = time.Unix(n, 0)
				}
			}
		}
	}
	if until.IsZero() {
		until = time.Now().Add(time.Minute)
	}
	p.mu.Lock()
	p.rateReset = until
	p.mu.Unlock()
}

func (p *linearPoller) processIssue(ctx context.Context, scope string, issue linearPolledIssue, bootstrapped bool, cursor string) error {
	nextSnap := buildLinearSnapshot(issue)

	rawPrev, existed, err := p.db.getPollState(ctx, "linear_issue", issue.ID)
	if err != nil {
		return err
	}
	var prev linearIssueSnapshot
	if existed {
		if err := json.Unmarshal([]byte(rawPrev), &prev); err != nil {
			existed = false
		}
	}

	if !bootstrapped {
		return p.saveSnapshot(ctx, issue.ID, nextSnap)
	}

	if !existed {
		enteredLater := cursor != "" && issue.CreatedAt != "" && !afterLinearTime(issue.CreatedAt, cursor)
		if enteredLater {
			if err := p.emitEnteredIssue(ctx, scope, issue, cursor); err != nil {
				return err
			}
		} else {
			if err := p.emitNewIssue(ctx, scope, issue); err != nil {
				return err
			}
		}
		return p.saveSnapshot(ctx, issue.ID, nextSnap)
	}

	if p.events["issues"] {
		for _, label := range issue.Labels.Nodes {
			hist, hasHist := latestLabelHistory(issue.History.Nodes, label.ID)
			wasPresent := slices.Contains(prev.LabelIDs, label.ID)
			readded := hasHist && hist.ID != "" && prev.LabelHistoryIDs[label.ID] != hist.ID
			if !wasPresent || readded {
				ev := issue.toIssueEvent("labeled")
				ev.Data["label"] = label.Name
				ev.Actor = p.actorFor(hist.Actor)
				deliveryID := "poll:linear:issue:labeled:" + issue.ID + ":" + label.ID
				if hasHist && hist.ID != "" {
					deliveryID = "poll:linear:issue:labeled:" + issue.ID + ":" + hist.ID + ":" + label.ID
				}
				if err := p.emit(ctx, scope, deliveryID, ev); err != nil {
					return err
				}
			}
		}

		if issue.Assignee != nil && issue.Assignee.ID != "" {
			hist, hasHist := latestAssignHistory(issue.History.Nodes, issue.Assignee.ID)
			changed := issue.Assignee.ID != prev.AssigneeID
			reassigned := hasHist && hist.ID != "" && prev.AssignHistoryID != hist.ID
			if changed || reassigned {
				ev := issue.toIssueEvent("assigned")
				ev.Actor = p.actorFor(hist.Actor)
				deliveryID := "poll:linear:issue:assigned:" + issue.ID + ":" + issue.Assignee.ID
				if hasHist && hist.ID != "" {
					deliveryID = "poll:linear:issue:assigned:" + issue.ID + ":" + hist.ID
				}
				if err := p.emit(ctx, scope, deliveryID, ev); err != nil {
					return err
				}
			}
		}

		if isLinearClosed(issue.State.Type) && !isLinearClosed(prev.StateType) {
			hist, hasHist := latestCloseHistory(issue.History.Nodes, issue.State.Type)
			ev := issue.toIssueEvent("closed")
			ev.Actor = p.actorFor(hist.Actor)
			deliveryID := "poll:linear:issue:closed:" + issue.ID + ":" + issue.State.Type
			if hasHist && hist.ID != "" {
				deliveryID = "poll:linear:issue:closed:" + issue.ID + ":" + hist.ID
			}
			if err := p.emit(ctx, scope, deliveryID, ev); err != nil {
				return err
			}
		}
	}

	if p.events["comments"] {
		comments := sortedLinearComments(issue.Comments.Nodes)
		for _, c := range comments {
			if slices.Contains(prev.CommentIDs, c.ID) {
				continue
			}
			ev := p.commentEvent(issue, c)
			if err := p.emit(ctx, scope, "poll:linear:comment:"+c.ID, ev); err != nil {
				return err
			}
		}
	}

	return p.saveSnapshot(ctx, issue.ID, nextSnap)
}

func (p *linearPoller) emitNewIssue(ctx context.Context, scope string, issue linearPolledIssue) error {
	if p.events["issues"] {
		created := issue.toIssueEvent("created")
		created.Actor = p.actorFor(issue.Creator)
		if err := p.emit(ctx, scope, "poll:linear:issue:created:"+issue.ID, created); err != nil {
			return err
		}
		for _, label := range issue.Labels.Nodes {
			hist, hasHist := latestLabelHistory(issue.History.Nodes, label.ID)
			ev := issue.toIssueEvent("labeled")
			ev.Data["label"] = label.Name
			actor := hist.Actor
			if actor == nil {
				actor = issue.Creator
			}
			ev.Actor = p.actorFor(actor)
			deliveryID := "poll:linear:issue:labeled:" + issue.ID + ":" + label.ID
			if hasHist && hist.ID != "" {
				deliveryID = "poll:linear:issue:labeled:" + issue.ID + ":" + hist.ID + ":" + label.ID
			}
			if err := p.emit(ctx, scope, deliveryID, ev); err != nil {
				return err
			}
		}
		if issue.Assignee != nil && issue.Assignee.ID != "" {
			hist, hasHist := latestAssignHistory(issue.History.Nodes, issue.Assignee.ID)
			ev := issue.toIssueEvent("assigned")
			actor := hist.Actor
			if actor == nil {
				actor = issue.Creator
			}
			ev.Actor = p.actorFor(actor)
			deliveryID := "poll:linear:issue:assigned:" + issue.ID + ":" + issue.Assignee.ID
			if hasHist && hist.ID != "" {
				deliveryID = "poll:linear:issue:assigned:" + issue.ID + ":" + hist.ID
			}
			if err := p.emit(ctx, scope, deliveryID, ev); err != nil {
				return err
			}
		}
		if isLinearClosed(issue.State.Type) {
			hist, hasHist := latestCloseHistory(issue.History.Nodes, issue.State.Type)
			ev := issue.toIssueEvent("closed")
			actor := hist.Actor
			if actor == nil {
				actor = issue.Creator
			}
			ev.Actor = p.actorFor(actor)
			deliveryID := "poll:linear:issue:closed:" + issue.ID + ":" + issue.State.Type
			if hasHist && hist.ID != "" {
				deliveryID = "poll:linear:issue:closed:" + issue.ID + ":" + hist.ID
			}
			if err := p.emit(ctx, scope, deliveryID, ev); err != nil {
				return err
			}
		}
	}
	if p.events["comments"] {
		for _, c := range sortedLinearComments(issue.Comments.Nodes) {
			ev := p.commentEvent(issue, c)
			if err := p.emit(ctx, scope, "poll:linear:comment:"+c.ID, ev); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *linearPoller) emitEnteredIssue(ctx context.Context, scope string, issue linearPolledIssue, cursor string) error {
	noHistory := len(issue.History.Nodes) == 0 && afterLinearTime(issue.UpdatedAt, cursor)
	if p.events["issues"] {
		for _, label := range issue.Labels.Nodes {
			hist, hasHist := latestLabelHistory(issue.History.Nodes, label.ID)
			if (hasHist && afterLinearTime(hist.CreatedAt, cursor)) || noHistory {
				ev := issue.toIssueEvent("labeled")
				ev.Data["label"] = label.Name
				ev.Actor = p.actorFor(hist.Actor)
				deliveryID := "poll:linear:issue:labeled:" + issue.ID + ":" + label.ID
				if hasHist && hist.ID != "" {
					deliveryID = "poll:linear:issue:labeled:" + issue.ID + ":" + hist.ID + ":" + label.ID
				}
				if err := p.emit(ctx, scope, deliveryID, ev); err != nil {
					return err
				}
			}
		}
		if issue.Assignee != nil && issue.Assignee.ID != "" {
			hist, hasHist := latestAssignHistory(issue.History.Nodes, issue.Assignee.ID)
			if (hasHist && afterLinearTime(hist.CreatedAt, cursor)) || noHistory {
				ev := issue.toIssueEvent("assigned")
				ev.Actor = p.actorFor(hist.Actor)
				deliveryID := "poll:linear:issue:assigned:" + issue.ID + ":" + issue.Assignee.ID
				if hasHist && hist.ID != "" {
					deliveryID = "poll:linear:issue:assigned:" + issue.ID + ":" + hist.ID
				}
				if err := p.emit(ctx, scope, deliveryID, ev); err != nil {
					return err
				}
			}
		}
		if isLinearClosed(issue.State.Type) {
			hist, hasHist := latestCloseHistory(issue.History.Nodes, issue.State.Type)
			if (hasHist && afterLinearTime(hist.CreatedAt, cursor)) || noHistory {
				ev := issue.toIssueEvent("closed")
				ev.Actor = p.actorFor(hist.Actor)
				deliveryID := "poll:linear:issue:closed:" + issue.ID + ":" + issue.State.Type
				if hasHist && hist.ID != "" {
					deliveryID = "poll:linear:issue:closed:" + issue.ID + ":" + hist.ID
				}
				if err := p.emit(ctx, scope, deliveryID, ev); err != nil {
					return err
				}
			}
		}
	}
	if p.events["comments"] {
		for _, c := range sortedLinearComments(issue.Comments.Nodes) {
			if !afterLinearTime(c.CreatedAt, cursor) {
				continue
			}
			ev := p.commentEvent(issue, c)
			if err := p.emit(ctx, scope, "poll:linear:comment:"+c.ID, ev); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *linearPoller) emit(ctx context.Context, scope, deliveryID string, ev event.Event) error {
	return p.db.Append(ctx, "linear", scope, deliveryID, []event.Event{ev})
}

func (p *linearPoller) saveSnapshot(ctx context.Context, issueID string, snap linearIssueSnapshot) error {
	b, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return p.db.setPollState(ctx, "linear_issue", issueID, string(b))
}

func (p *linearPoller) actorFor(person *linsource.Person) event.Actor {
	if person == nil {
		return event.Actor{}
	}
	return event.Actor{
		Name: person.Identity(),
		Self: p.appID != "" && person.ID == p.appID,
	}
}

func (p *linearPoller) commentEvent(issue linearPolledIssue, c linearPolledComment) event.Event {
	author := ""
	if c.User != nil {
		author = c.User.Identity()
	}
	ev := event.New("linear.comment.created", "linear:"+issue.Identifier, event.Data{
		"identifier": issue.Identifier,
		"issue":      event.Data{"identifier": issue.Identifier, "title": issue.Title},
		"comment":    event.Data{"body": c.Body, "author": author},
	})
	ev.Actor = p.actorFor(c.User)
	return ev
}

func (i linearPolledIssue) toIssueEvent(action string) event.Event {
	labels := make([]string, len(i.Labels.Nodes))
	for idx, l := range i.Labels.Nodes {
		labels[idx] = l.Name
	}
	team := cmp.Or(i.Team.Key, i.Team.Name)
	assignee := ""
	if i.Assignee != nil {
		assignee = i.Assignee.Identity()
	}
	return event.New("linear.issue."+action, "linear:"+i.Identifier, event.Data{
		"identifier":  i.Identifier,
		"title":       i.Title,
		"description": i.Description,
		"team":        team,
		"labels":      labels,
		"assignee":    assignee,
	})
}

func buildLinearSnapshot(issue linearPolledIssue) linearIssueSnapshot {
	snap := linearIssueSnapshot{
		UpdatedAt:       issue.UpdatedAt,
		StateType:       issue.State.Type,
		LabelIDs:        make([]string, 0, len(issue.Labels.Nodes)),
		CommentIDs:      make([]string, 0, len(issue.Comments.Nodes)),
		LabelHistoryIDs: map[string]string{},
	}
	if issue.Assignee != nil {
		snap.AssigneeID = issue.Assignee.ID
		if hist, ok := latestAssignHistory(issue.History.Nodes, issue.Assignee.ID); ok && hist.ID != "" {
			snap.AssignHistoryID = hist.ID
		}
	}
	for _, l := range issue.Labels.Nodes {
		snap.LabelIDs = append(snap.LabelIDs, l.ID)
		if hist, ok := latestLabelHistory(issue.History.Nodes, l.ID); ok && hist.ID != "" {
			snap.LabelHistoryIDs[l.ID] = hist.ID
		}
	}
	for _, c := range issue.Comments.Nodes {
		snap.CommentIDs = append(snap.CommentIDs, c.ID)
	}
	if isLinearClosed(issue.State.Type) {
		if hist, ok := latestCloseHistory(issue.History.Nodes, issue.State.Type); ok && hist.ID != "" {
			snap.CloseHistoryID = hist.ID
		}
	}
	return snap
}

func isLinearClosed(stateType string) bool {
	return stateType == "completed" || stateType == "canceled"
}

func parseLinearTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, fmt.Errorf("empty timestamp")
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

func afterLinearTime(a, b string) bool {
	if a == "" {
		return false
	}
	if b == "" {
		return true
	}
	ta, errA := parseLinearTime(a)
	tb, errB := parseLinearTime(b)
	if errA == nil && errB == nil {
		return ta.After(tb)
	}
	return a > b
}

func latestLabelHistory(nodes []linearPolledHistory, labelID string) (linearPolledHistory, bool) {
	var best linearPolledHistory
	found := false
	for _, h := range nodes {
		if !slices.Contains(h.AddedLabelIDs, labelID) {
			continue
		}
		if !found || afterLinearTime(h.CreatedAt, best.CreatedAt) {
			best = h
			found = true
		}
	}
	return best, found
}

func latestAssignHistory(nodes []linearPolledHistory, assigneeID string) (linearPolledHistory, bool) {
	var best linearPolledHistory
	found := false
	for _, h := range nodes {
		if h.ToAssigneeID == "" || h.ToAssigneeID != assigneeID {
			continue
		}
		if !found || afterLinearTime(h.CreatedAt, best.CreatedAt) {
			best = h
			found = true
		}
	}
	return best, found
}

func latestCloseHistory(nodes []linearPolledHistory, stateType string) (linearPolledHistory, bool) {
	var best linearPolledHistory
	found := false
	for _, h := range nodes {
		if h.ToState == nil || h.ToState.Type != stateType {
			continue
		}
		if !found || afterLinearTime(h.CreatedAt, best.CreatedAt) {
			best = h
			found = true
		}
	}
	return best, found
}

func sortedLinearComments(nodes []linearPolledComment) []linearPolledComment {
	out := slices.Clone(nodes)
	slices.SortStableFunc(out, func(a, b linearPolledComment) int {
		if afterLinearTime(a.CreatedAt, b.CreatedAt) {
			return 1
		}
		if afterLinearTime(b.CreatedAt, a.CreatedAt) {
			return -1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}
