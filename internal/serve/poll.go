package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	ghsource "github.com/Aether-Runtime/wireway/source/github"
)

var defaultGitHubClient = &http.Client{Timeout: 20 * time.Second}

type githubAPI struct {
	Token  string
	Bot    string
	Base   string
	Client *http.Client
}

func (a githubAPI) httpClient() *http.Client {
	if a.Client != nil {
		return a.Client
	}
	return defaultGitHubClient
}

func (a githubAPI) canCallAPI() bool {
	return a.Client != nil || a.Token != ""
}

func (a githubAPI) get(ctx context.Context, path string, out any) error {
	base := a.Base
	if base == "" {
		base = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	resp, err := a.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type sourcePoller interface {
	Name() string
	PollOnce(ctx context.Context) error
}

type pollRunner struct {
	poller   sourcePoller
	interval time.Duration

	mu       sync.Mutex
	lastErr  string
	onStatus func(error)
}

func newPollRunner(p sourcePoller, interval time.Duration) *pollRunner {
	return &pollRunner{poller: p, interval: interval}
}

func (r *pollRunner) Name() string                       { return r.poller.Name() }
func (r *pollRunner) PollOnce(ctx context.Context) error { return r.poller.PollOnce(ctx) }

func (r *pollRunner) SetOnStatus(fn func(error)) {
	r.mu.Lock()
	r.onStatus = fn
	r.mu.Unlock()
}

func (r *pollRunner) Run(ctx context.Context) {
	r.Tick(ctx)
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.Tick(ctx)
		}
	}
}

func (r *pollRunner) Tick(ctx context.Context) {
	err := r.poller.PollOnce(ctx)
	if ctx.Err() != nil {
		return
	}
	r.mu.Lock()
	prev := r.lastErr
	cb := r.onStatus
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	r.lastErr = msg
	r.mu.Unlock()
	if msg != prev {
		if msg != "" {
			fmt.Fprintf(os.Stderr, "wireway: %s poll error: %s\n", r.poller.Name(), msg)
		} else {
			fmt.Fprintf(os.Stderr, "wireway: %s poll recovered\n", r.poller.Name())
		}
	}
	if cb != nil {
		cb(err)
	}
}

type githubPoller struct {
	db      *store
	api     githubAPI
	queries []string
	events  map[string]bool

	mu              sync.Mutex
	etags           map[string]string
	lastModified    map[string]string
	rateReset       map[string]time.Time
	nextNotifPoll   time.Time
	notifNotAllowed bool
}

func (p *githubPoller) Name() string                       { return "github" }
func (p *githubPoller) PollOnce(ctx context.Context) error { return p.pollOnce(ctx) }

func newGitHubPoller(db *store, api githubAPI, queries, events []string) *githubPoller {
	ev := make(map[string]bool, len(events))
	for _, name := range events {
		ev[name] = true
	}
	return &githubPoller{
		db:           db,
		api:          api,
		queries:      queries,
		events:       ev,
		etags:        map[string]string{},
		lastModified: map[string]string{},
		rateReset:    map[string]time.Time{},
	}
}

type ghSearchResponse struct {
	Items []ghSearchItem `json:"items"`
}

type ghSearchItem struct {
	Number        int              `json:"number"`
	Title         string           `json:"title"`
	Body          string           `json:"body"`
	URL           string           `json:"html_url"`
	RepositoryURL string           `json:"repository_url"`
	State         string           `json:"state"`
	UpdatedAt     string           `json:"updated_at"`
	Comments      int              `json:"comments"`
	Draft         bool             `json:"draft"`
	User          ghsource.User    `json:"user"`
	Labels        []ghsource.Label `json:"labels"`
	PullRequest   *json.RawMessage `json:"pull_request"`
}

type ghPRDetail struct {
	ghsource.Item
	State    string        `json:"state"`
	MergedBy ghsource.User `json:"merged_by"`
	Base     struct {
		Ref  string        `json:"ref"`
		Repo ghsource.Repo `json:"repo"`
	} `json:"base"`
}

type ghIssueEvent struct {
	ID    int64          `json:"id"`
	Event string         `json:"event"`
	Actor ghsource.User  `json:"actor"`
	Label ghsource.Label `json:"label"`
}

type labelEventInfo struct {
	actor   string
	eventID int64
}

type ghReviewItem struct {
	ID    int64         `json:"id"`
	Body  string        `json:"body"`
	State string        `json:"state"`
	User  ghsource.User `json:"user"`
}

type ghCommentItem struct {
	ID   int64         `json:"id"`
	Body string        `json:"body"`
	User ghsource.User `json:"user"`
}

type ghCheckRunsResponse struct {
	CheckRuns []struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		App        struct {
			Slug string `json:"slug"`
		} `json:"app"`
	} `json:"check_runs"`
}

type ghCheckSuitesResponse struct {
	CheckSuites []struct {
		ID                   int64  `json:"id"`
		Status               string `json:"status"`
		Conclusion           string `json:"conclusion"`
		LatestCheckRunsCount int    `json:"latest_check_runs_count"`
		App                  struct {
			Name string `json:"name"`
			Slug string `json:"slug"`
		} `json:"app"`
	} `json:"check_suites"`
}

type ghNotification struct {
	ID         string `json:"id"`
	UpdatedAt  string `json:"updated_at"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Subject struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	} `json:"subject"`
}

type ghStatusResponse struct {
	Statuses []struct {
		ID      int64         `json:"id"`
		Context string        `json:"context"`
		State   string        `json:"state"`
		Creator ghsource.User `json:"creator"`
	} `json:"statuses"`
}

type issueSnapshot struct {
	Labels        []string         `json:"labels"`
	UpdatedAt     string           `json:"updated_at,omitempty"`
	LabelEventIDs map[string]int64 `json:"label_event_ids,omitempty"`
	LastCommentID int64            `json:"last_comment_id,omitempty"`
	CommentPage   int              `json:"comment_page,omitempty"`
}

type apiStatusError struct {
	Path    string
	Status  int
	Message string
}

func (e *apiStatusError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("github api %s: status %d: %s", e.Path, e.Status, e.Message)
	}
	return fmt.Sprintf("github api %s: status %d", e.Path, e.Status)
}

type prSnapshot struct {
	Repo          string          `json:"repo"`
	Number        int             `json:"number"`
	HeadSHA       string          `json:"head_sha"`
	HeadRef       string          `json:"head_ref"`
	Draft         bool            `json:"draft"`
	LastReviewID  int64           `json:"last_review_id"`
	ReviewPage    int             `json:"review_page,omitempty"`
	LastCommentID int64           `json:"last_comment_id"`
	CommentPage   int             `json:"comment_page,omitempty"`
	SeenChecks    map[string]bool `json:"seen_checks,omitempty"`
}

func rateBucket(path string) string {
	if strings.HasPrefix(path, "/search/") {
		return "search"
	}
	return "core"
}

func (p *githubPoller) getConditional(ctx context.Context, path string, out any) (modified bool, err error) {
	bucket := rateBucket(path)
	p.mu.Lock()
	resetAt := p.rateReset[bucket]
	etag := p.etags[path]
	lastMod := p.lastModified[path]
	p.mu.Unlock()
	if !resetAt.IsZero() && time.Now().Before(resetAt) {
		return false, nil
	}
	base := p.api.Base
	if base == "" {
		base = "https://api.github.com"
	}
	client := p.api.httpClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if p.api.Token != "" {
		req.Header.Set("Authorization", "Bearer "+p.api.Token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastMod != "" {
		req.Header.Set("If-Modified-Since", lastMod)
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	p.recordRateHeaders(bucket, path, resp.Header)

	if resp.StatusCode == http.StatusNotModified {
		return false, nil
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return false, nil
	}
	if resp.StatusCode == http.StatusForbidden {
		if path == "/notifications" {
			p.mu.Lock()
			p.notifNotAllowed = true
			p.mu.Unlock()
			return false, nil
		}
		if resp.Header.Get("X-RateLimit-Remaining") == "0" {
			return false, nil
		}
		var ghErr struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&ghErr)
		return false, &apiStatusError{Path: path, Status: resp.StatusCode, Message: ghErr.Message}
	}
	if resp.StatusCode == http.StatusNotFound && path == "/notifications" {
		p.mu.Lock()
		p.notifNotAllowed = true
		p.mu.Unlock()
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, &apiStatusError{Path: path, Status: resp.StatusCode}
	}
	if next := resp.Header.Get("ETag"); next != "" {
		p.mu.Lock()
		p.etags[path] = next
		p.mu.Unlock()
	}
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		p.mu.Lock()
		p.lastModified[path] = lm
		p.mu.Unlock()
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return false, err
	}
	return true, nil
}

func (p *githubPoller) recordRateHeaders(bucket, path string, h http.Header) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h.Get("X-RateLimit-Remaining") == "0" {
		if sec, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && sec > 0 {
			p.rateReset[bucket] = time.Unix(sec, 0)
		} else {
			p.rateReset[bucket] = time.Now().Add(time.Minute)
		}
	}
	if path == "/notifications" {
		if sec, err := strconv.Atoi(h.Get("X-Poll-Interval")); err == nil && sec > 0 {
			p.nextNotifPoll = time.Now().Add(time.Duration(sec) * time.Second)
		}
	}
}

func subjectNumber(subjectURL string) int {
	i := strings.LastIndex(subjectURL, "/")
	if i < 0 {
		return 0
	}
	n, err := strconv.Atoi(subjectURL[i+1:])
	if err != nil || n < 1 {
		return 0
	}
	return n
}

func (p *githubPoller) allowsNotificationRepo(repo string) bool {
	if len(p.queries) == 0 {
		return true
	}
	parsed := make([]ghsource.PollQuery, len(p.queries))
	for i, q := range p.queries {
		pq := ghsource.ParsePollQuery(q)
		if len(pq.Repos) == 0 && len(pq.Orgs) == 0 {
			return true
		}
		parsed[i] = pq
	}
	for _, pq := range parsed {
		if pq.MatchesRepoScope(repo, false) {
			return true
		}
	}
	return false
}

func (p *githubPoller) pollNotifications(ctx context.Context) error {
	p.mu.Lock()
	disabled := p.notifNotAllowed
	nextAt := p.nextNotifPoll
	p.mu.Unlock()
	if disabled || (!nextAt.IsZero() && time.Now().Before(nextAt)) {
		return nil
	}
	seeded, err := p.isSeeded(ctx, "__notifications__")
	if err != nil {
		return err
	}
	var threads []ghNotification
	modified, err := p.getConditional(ctx, "/notifications", &threads)
	if err != nil {
		return err
	}
	var firstErr error
	recordErr := func(e error) {
		if e != nil && firstErr == nil {
			firstErr = e
		}
	}
	if modified {
		for _, n := range threads {
			repo := n.Repository.FullName
			num := subjectNumber(n.Subject.URL)
			if !ghsource.ValidRepo(repo) || num < 1 || !p.allowsNotificationRepo(repo) {
				continue
			}
			switch n.Subject.Type {
			case "PullRequest":
				recordErr(p.handleDiscoveredPR(ctx, repo, num, !seeded))
			case "Issue":
				if p.events["issues"] || p.events["issue_comment"] {
					var raw ghSearchItem
					if err := p.api.get(ctx, fmt.Sprintf("/repos/%s/issues/%d", repo, num), &raw); err == nil {
						raw.RepositoryURL = "https://api.github.com/repos/" + repo
						recordErr(p.handleIssue(ctx, repo, raw, !seeded))
					}
				}
			}
		}
	}
	if !seeded {
		recordErr(p.db.setPollState(ctx, "baseline", "__notifications__", "1"))
	}
	return firstErr
}

func repoFromURL(raw string) string {
	_, rest, ok := strings.Cut(raw, "/repos/")
	if !ok {
		return ""
	}
	rest = strings.TrimRight(rest, "/")
	if !ghsource.ValidRepo(rest) {
		return ""
	}
	return rest
}

func normalizeSearchQuery(q string) string {
	q = strings.TrimSpace(q)
	lower := strings.ToLower(q)
	if !strings.Contains(lower, "is:open") && !strings.Contains(lower, "is:closed") && !strings.Contains(lower, "state:") {
		q += " is:open"
	}
	return q
}

func (p *githubPoller) pollOnce(ctx context.Context) error {
	var firstErr error
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	recordErr(p.pollNotifications(ctx))

	for _, rawQuery := range p.queries {
		seeded, err := p.isSeeded(ctx, rawQuery)
		if err != nil {
			recordErr(err)
			continue
		}
		q := normalizeSearchQuery(rawQuery)
		endpoint := "/search/issues?q=" + url.QueryEscape(q) + "&sort=updated&order=desc&per_page=50"
		var result ghSearchResponse
		modified, err := p.getConditional(ctx, endpoint, &result)
		if err != nil {
			recordErr(err)
			continue
		}
		if modified {
			for _, item := range result.Items {
				repo := repoFromURL(item.RepositoryURL)
				if repo == "" || item.Number < 1 {
					continue
				}
				if item.PullRequest != nil {
					recordErr(p.handleDiscoveredPR(ctx, repo, item.Number, !seeded))
				} else if p.events["issues"] || p.events["issue_comment"] {
					recordErr(p.handleIssue(ctx, repo, item, !seeded))
				}
			}
		}
		if !seeded {
			recordErr(p.db.setPollState(ctx, "baseline", rawQuery, "1"))
		}
	}

	tracked, err := p.db.listPollState(ctx, "pr")
	if err != nil {
		return err
	}
	for key, raw := range tracked {
		var snap prSnapshot
		if json.Unmarshal([]byte(raw), &snap) != nil || snap.Repo == "" || snap.Number < 1 {
			continue
		}
		recordErr(p.pollTrackedPR(ctx, key, snap))
	}
	return firstErr
}

func (p *githubPoller) isSeeded(ctx context.Context, query string) (bool, error) {
	val, ok, err := p.db.getPollState(ctx, "baseline", query)
	return ok && val == "1", err
}

func (p *githubPoller) emit(ctx context.Context, repo, deliveryID string, ev event.Event, actorName string) error {
	ev.Data["repo"] = repo
	ev.Actor = event.Actor{Name: actorName, Self: p.api.Bot != "" && actorName == p.api.Bot}
	return p.db.Append(ctx, "github", repo, deliveryID, []event.Event{ev})
}

func (p *githubPoller) handleIssue(ctx context.Context, repo string, item ghSearchItem, baseline bool) error {
	key := fmt.Sprintf("%s#%d", repo, item.Number)
	labels := make([]string, len(item.Labels))
	for i, l := range item.Labels {
		labels[i] = l.Name
	}
	raw, exists, err := p.db.getPollState(ctx, "issue", key)
	if err != nil {
		return err
	}
	var prev issueSnapshot
	if exists {
		_ = json.Unmarshal([]byte(raw), &prev)
	}
	if prev.LabelEventIDs == nil {
		prev.LabelEventIDs = map[string]int64{}
	}

	save := func() error {
		b, err := json.Marshal(issueSnapshot{
			Labels:        labels,
			UpdatedAt:     item.UpdatedAt,
			LabelEventIDs: prev.LabelEventIDs,
			LastCommentID: prev.LastCommentID,
			CommentPage:   prev.CommentPage,
		})
		if err != nil {
			return err
		}
		return p.db.setPollState(ctx, "issue", key, string(b))
	}
	if baseline {
		if len(labels) > 0 && p.events["issues"] {
			eventsByLabel := p.labelEvents(ctx, repo, item.Number)
			for _, label := range labels {
				if id := eventsByLabel[label].eventID; id > prev.LabelEventIDs[label] {
					prev.LabelEventIDs[label] = id
				}
			}
		}
		if p.events["issue_comment"] && item.Comments > 0 {
			p.seedComments(ctx, repo, item.Number, &prev.LastCommentID, &prev.CommentPage)
		}
		return save()
	}

	ghIt := ghsource.Item{
		Number: item.Number,
		Title:  item.Title,
		Body:   item.Body,
		URL:    item.URL,
		User:   item.User,
		Labels: item.Labels,
	}
	subject := fmt.Sprintf("github:%s#%d", repo, item.Number)
	updatedChanged := item.UpdatedAt != "" && item.UpdatedAt != prev.UpdatedAt

	if p.events["issues"] {
		if !exists {
			ev := event.New("github.issue.opened", subject, ghIt.IssueFields())
			if err := p.emit(ctx, repo, "poll:issue:opened:"+key, ev, item.User.Login); err != nil {
				return err
			}
		}

		hasNewLabel := false
		for _, label := range labels {
			if !slices.Contains(prev.Labels, label) {
				hasNewLabel = true
				break
			}
		}
		if len(labels) > 0 && (hasNewLabel || updatedChanged) {
			eventsByLabel := p.labelEvents(ctx, repo, item.Number)
			for _, label := range labels {
				info := eventsByLabel[label]
				newlyAdded := !slices.Contains(prev.Labels, label)
				relabeled := info.eventID > 0 && info.eventID > prev.LabelEventIDs[label]
				if !newlyAdded && !relabeled {
					continue
				}
				fields := ghIt.IssueFields()
				fields["label"] = label
				actor := info.actor
				if actor == "" {
					actor = item.User.Login
				}
				deliveryID := "poll:issue:labeled:" + key + ":" + label
				if info.eventID > 0 {
					deliveryID = fmt.Sprintf("%s:%d", deliveryID, info.eventID)
					prev.LabelEventIDs[label] = info.eventID
				}
				ev := event.New("github.issue.labeled", subject, fields)
				if err := p.emit(ctx, repo, deliveryID, ev, actor); err != nil {
					return err
				}
			}
		}
	}

	if p.events["issue_comment"] && (item.Comments > 0 || prev.LastCommentID > 0) && (!exists || updatedChanged || item.UpdatedAt == "") {
		if err := p.pollIssueComments(ctx, repo, ghIt, &prev); err != nil {
			return err
		}
	}
	return save()
}

const (
	pollPageSize = 100
	pollMaxPages = 20
)

func pagedPath(base string, page int) string {
	if page <= 1 {
		return fmt.Sprintf("%s?per_page=%d", base, pollPageSize)
	}
	return fmt.Sprintf("%s?per_page=%d&page=%d", base, pollPageSize, page)
}

func (p *githubPoller) seedComments(ctx context.Context, repo string, number int, lastID *int64, lastPage *int) {
	base := fmt.Sprintf("/repos/%s/issues/%d/comments", repo, number)
	page := max(1, *lastPage)
	for ; page <= pollMaxPages; page++ {
		var comments []ghCommentItem
		if err := p.api.get(ctx, pagedPath(base, page), &comments); err != nil {
			return
		}
		for _, c := range comments {
			if c.ID > *lastID {
				*lastID = c.ID
			}
		}
		*lastPage = page
		if len(comments) < pollPageSize {
			return
		}
	}
}

func (p *githubPoller) pollIssueComments(ctx context.Context, repo string, item ghsource.Item, snap *issueSnapshot) error {
	base := fmt.Sprintf("/repos/%s/issues/%d/comments", repo, item.Number)
	subject := fmt.Sprintf("github:%s#%d", repo, item.Number)
	page := max(1, snap.CommentPage)
	for ; page <= pollMaxPages; page++ {
		var comments []ghCommentItem
		modified, err := p.getConditional(ctx, pagedPath(base, page), &comments)
		if err != nil {
			return err
		}
		if !modified {
			return nil
		}
		for _, c := range comments {
			if c.ID <= snap.LastCommentID {
				continue
			}
			fields := item.IssueFields()
			fields["comment"] = event.Data{"author": c.User.Login, "body": c.Body}
			ev := event.New("github.issue.comment", subject, fields)
			id := fmt.Sprintf("poll:issue:comment:%s#%d:%d", repo, item.Number, c.ID)
			if err := p.emit(ctx, repo, id, ev, c.User.Login); err != nil {
				return err
			}
			if c.ID > snap.LastCommentID {
				snap.LastCommentID = c.ID
			}
		}
		snap.CommentPage = page
		if len(comments) < pollPageSize {
			return nil
		}
	}
	return nil
}

func (p *githubPoller) labelEvents(ctx context.Context, repo string, number int) map[string]labelEventInfo {
	var events []ghIssueEvent
	path := fmt.Sprintf("/repos/%s/issues/%d/events?per_page=100", repo, number)
	if _, err := p.getConditional(ctx, path, &events); err != nil {
		return nil
	}
	byLabel := map[string]labelEventInfo{}
	for _, ev := range events {
		if ev.Event == "labeled" && ev.Label.Name != "" {
			byLabel[ev.Label.Name] = labelEventInfo{actor: ev.Actor.Login, eventID: ev.ID}
		}
	}
	return byLabel
}

func (p *githubPoller) handleDiscoveredPR(ctx context.Context, repo string, number int, baseline bool) error {
	key := fmt.Sprintf("%s#%d", repo, number)
	_, exists, err := p.db.getPollState(ctx, "pr", key)
	if err != nil || exists {
		return err
	}
	var pr ghPRDetail
	if err := p.api.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &pr); err != nil {
		return err
	}
	if pr.State != "open" {
		if baseline {
			return nil
		}
		if p.events["pull_request"] {
			baseRepo := pr.Base.Repo
			if baseRepo.Full == "" {
				baseRepo.Full = repo
			}
			fields := pr.PRFields(baseRepo)
			fields["base"] = pr.Base.Ref
			subject := fmt.Sprintf("github:%s#%d", repo, number)
			kind, deliveryKind, actor := "github.pull_request.closed", "closed", pr.User.Login
			if pr.Merged {
				kind, deliveryKind = "github.pull_request.merged", "merged"
				if pr.MergedBy.Login != "" {
					actor = pr.MergedBy.Login
				}
			}
			ev := event.New(kind, subject, fields)
			return p.emit(ctx, repo, fmt.Sprintf("poll:pr:%s:%s:%s", deliveryKind, key, pr.Head.SHA), ev, actor)
		}
		return nil
	}
	snap := prSnapshot{
		Repo:       repo,
		Number:     number,
		HeadSHA:    pr.Head.SHA,
		HeadRef:    pr.Head.Ref,
		Draft:      pr.Draft,
		SeenChecks: map[string]bool{},
	}
	if baseline {
		p.seedPRSubresources(ctx, &snap)
	} else if p.events["pull_request"] {
		baseRepo := pr.Base.Repo
		if baseRepo.Full == "" {
			baseRepo.Full = repo
		}
		fields := pr.PRFields(baseRepo)
		fields["base"] = pr.Base.Ref
		subject := fmt.Sprintf("github:%s#%d", repo, number)
		ev := event.New("github.pull_request.opened", subject, fields)
		if err := p.emit(ctx, repo, "poll:pr:opened:"+key, ev, pr.User.Login); err != nil {
			return err
		}
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return p.db.setPollState(ctx, "pr", key, string(b))
}

func (p *githubPoller) seedPRSubresources(ctx context.Context, snap *prSnapshot) {
	if p.events["pull_request_review"] {
		base := fmt.Sprintf("/repos/%s/pulls/%d/reviews", snap.Repo, snap.Number)
		for page := max(1, snap.ReviewPage); page <= pollMaxPages; page++ {
			var reviews []ghReviewItem
			if err := p.api.get(ctx, pagedPath(base, page), &reviews); err != nil {
				break
			}
			for _, r := range reviews {
				if r.ID > snap.LastReviewID {
					snap.LastReviewID = r.ID
				}
			}
			snap.ReviewPage = page
			if len(reviews) < pollPageSize {
				break
			}
		}
	}
	if p.events["issue_comment"] {
		p.seedComments(ctx, snap.Repo, snap.Number, &snap.LastCommentID, &snap.CommentPage)
	}
	if p.events["check_suite"] && snap.HeadSHA != "" {
		var runs ghCheckRunsResponse
		if err := p.api.get(ctx, fmt.Sprintf("/repos/%s/commits/%s/check-runs?per_page=100", snap.Repo, snap.HeadSHA), &runs); err == nil {
			for _, r := range runs.CheckRuns {
				if isFailedCheckConclusion(r.Conclusion) {
					snap.SeenChecks[checkFailureKey(snap.HeadSHA, r.Name, "run", r.ID)] = true
				}
			}
		}
		var st ghStatusResponse
		if err := p.api.get(ctx, fmt.Sprintf("/repos/%s/commits/%s/status", snap.Repo, snap.HeadSHA), &st); err == nil {
			for _, s := range st.Statuses {
				if s.State == "failure" || s.State == "error" {
					snap.SeenChecks[checkFailureKey(snap.HeadSHA, s.Context, "status", s.ID)] = true
				}
			}
		}
		var suites ghCheckSuitesResponse
		if err := p.api.get(ctx, fmt.Sprintf("/repos/%s/commits/%s/check-suites?per_page=100", snap.Repo, snap.HeadSHA), &suites); err == nil {
			for _, s := range suites.CheckSuites {
				if s.LatestCheckRunsCount == 0 && isFailedCheckConclusion(s.Conclusion) {
					name := s.App.Name
					if name == "" {
						name = s.App.Slug
					}
					snap.SeenChecks[checkFailureKey(snap.HeadSHA, name, "suite", s.ID)] = true
				}
			}
		}
	}
}

func isFailedCheckConclusion(conclusion string) bool {
	switch conclusion {
	case "failure", "timed_out", "startup_failure":
		return true
	}
	return false
}

func (p *githubPoller) pollTrackedPR(ctx context.Context, key string, snap prSnapshot) error {
	if snap.SeenChecks == nil {
		snap.SeenChecks = map[string]bool{}
	}
	prPath := fmt.Sprintf("/repos/%s/pulls/%d", snap.Repo, snap.Number)
	var pr ghPRDetail
	modified, err := p.getConditional(ctx, prPath, &pr)
	if err != nil {
		var statusErr *apiStatusError
		if errors.As(err, &statusErr) && (statusErr.Status == http.StatusNotFound || statusErr.Status == http.StatusGone) {
			return p.db.deletePollState(ctx, "pr", key)
		}
		return err
	}
	var baseRepo ghsource.Repo
	var prFields event.Data
	if modified {
		baseRepo = pr.Base.Repo
		if baseRepo.Full == "" {
			baseRepo.Full = snap.Repo
		}
		prFields = pr.PRFields(baseRepo)
		prFields["base"] = pr.Base.Ref
		subject := fmt.Sprintf("github:%s#%d", snap.Repo, snap.Number)

		if pr.State == "closed" {
			if p.events["pull_request"] {
				kind := "github.pull_request.closed"
				deliveryKind := "closed"
				actor := pr.User.Login
				if pr.Merged {
					kind = "github.pull_request.merged"
					deliveryKind = "merged"
					if pr.MergedBy.Login != "" {
						actor = pr.MergedBy.Login
					}
				}
				ev := event.New(kind, subject, prFields)
				if err := p.emit(ctx, snap.Repo, fmt.Sprintf("poll:pr:%s:%s:%s", deliveryKind, key, pr.Head.SHA), ev, actor); err != nil {
					return err
				}
			}
			return p.db.deletePollState(ctx, "pr", key)
		}

		if p.events["pull_request"] {
			if snap.Draft && !pr.Draft {
				ev := event.New("github.pull_request.ready", subject, prFields)
				if err := p.emit(ctx, snap.Repo, fmt.Sprintf("poll:pr:ready:%s:%s", key, pr.Head.SHA), ev, pr.User.Login); err != nil {
					return err
				}
			}
			if snap.HeadSHA != "" && pr.Head.SHA != "" && pr.Head.SHA != snap.HeadSHA {
				ev := event.New("github.pull_request.updated", subject, prFields)
				if err := p.emit(ctx, snap.Repo, fmt.Sprintf("poll:pr:updated:%s:%s", key, pr.Head.SHA), ev, pr.User.Login); err != nil {
					return err
				}
			}
		}
		snap.HeadSHA = pr.Head.SHA
		snap.HeadRef = pr.Head.Ref
		snap.Draft = pr.Draft
	}

	ensurePRFields := func() (event.Data, error) {
		if prFields != nil {
			return prFields, nil
		}
		var full ghPRDetail
		if err := p.api.get(ctx, prPath, &full); err != nil {
			return nil, err
		}
		b := full.Base.Repo
		if b.Full == "" {
			b.Full = snap.Repo
		}
		prFields = full.PRFields(b)
		prFields["base"] = full.Base.Ref
		return prFields, nil
	}

	if p.events["pull_request_review"] {
		if err := p.pollPRReviews(ctx, &snap, ensurePRFields); err != nil {
			return err
		}
	}
	if p.events["issue_comment"] {
		if err := p.pollPRComments(ctx, &snap, ensurePRFields); err != nil {
			return err
		}
	}
	if p.events["check_suite"] && snap.HeadSHA != "" {
		if err := p.pollPRChecks(ctx, &snap); err != nil {
			return err
		}
	}

	b, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return p.db.setPollState(ctx, "pr", key, string(b))
}

func copyData(src event.Data) event.Data {
	dst := make(event.Data, len(src)+1)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (p *githubPoller) pollPRReviews(ctx context.Context, snap *prSnapshot, getPR func() (event.Data, error)) error {
	base := fmt.Sprintf("/repos/%s/pulls/%d/reviews", snap.Repo, snap.Number)
	subject := fmt.Sprintf("github:%s#%d", snap.Repo, snap.Number)
	for page := max(1, snap.ReviewPage); page <= pollMaxPages; page++ {
		var reviews []ghReviewItem
		modified, err := p.getConditional(ctx, pagedPath(base, page), &reviews)
		if err != nil {
			return err
		}
		if !modified {
			return nil
		}
		for _, r := range reviews {
			if r.ID <= snap.LastReviewID || strings.EqualFold(r.State, "PENDING") {
				continue
			}
			prData, err := getPR()
			if err != nil {
				return err
			}
			comments, err := ghsource.ReviewComments(ctx, snap.Repo, snap.Number, r.ID, p.api.get)
			if err != nil {
				return err
			}
			fields := copyData(prData)
			fields["review"] = event.Data{
				"author":   r.User.Login,
				"body":     r.Body,
				"state":    strings.ToLower(r.State),
				"comments": comments,
			}
			ev := event.New("github.pull_request.review", subject, fields)
			id := fmt.Sprintf("poll:review:%s#%d:%d", snap.Repo, snap.Number, r.ID)
			if err := p.emit(ctx, snap.Repo, id, ev, r.User.Login); err != nil {
				return err
			}
			if r.ID > snap.LastReviewID {
				snap.LastReviewID = r.ID
			}
		}
		snap.ReviewPage = page
		if len(reviews) < pollPageSize {
			return nil
		}
	}
	return nil
}

func (p *githubPoller) pollPRComments(ctx context.Context, snap *prSnapshot, getPR func() (event.Data, error)) error {
	base := fmt.Sprintf("/repos/%s/issues/%d/comments", snap.Repo, snap.Number)
	subject := fmt.Sprintf("github:%s#%d", snap.Repo, snap.Number)
	for page := max(1, snap.CommentPage); page <= pollMaxPages; page++ {
		var comments []ghCommentItem
		modified, err := p.getConditional(ctx, pagedPath(base, page), &comments)
		if err != nil {
			return err
		}
		if !modified {
			return nil
		}
		for _, c := range comments {
			if c.ID <= snap.LastCommentID {
				continue
			}
			prData, err := getPR()
			if err != nil {
				return err
			}
			fields := copyData(prData)
			fields["comment"] = event.Data{"author": c.User.Login, "body": c.Body}
			ev := event.New("github.pull_request.comment", subject, fields)
			id := fmt.Sprintf("poll:comment:%s#%d:%d", snap.Repo, snap.Number, c.ID)
			if err := p.emit(ctx, snap.Repo, id, ev, c.User.Login); err != nil {
				return err
			}
			if c.ID > snap.LastCommentID {
				snap.LastCommentID = c.ID
			}
		}
		snap.CommentPage = page
		if len(comments) < pollPageSize {
			return nil
		}
	}
	return nil
}

func checkFailureKey(sha, name, fallbackKind string, fallbackID int64) string {
	if name != "" {
		return "check:" + sha + ":" + name
	}
	return fallbackKind + ":" + strconv.FormatInt(fallbackID, 10)
}

func (p *githubPoller) pollPRChecks(ctx context.Context, snap *prSnapshot) error {
	subject := "github:" + snap.Repo + "@" + snap.HeadSHA

	var runs ghCheckRunsResponse
	runsPath := fmt.Sprintf("/repos/%s/commits/%s/check-runs?per_page=100", snap.Repo, snap.HeadSHA)
	if modified, err := p.getConditional(ctx, runsPath, &runs); err != nil {
		return err
	} else if modified {
		for _, r := range runs.CheckRuns {
			if r.Status != "completed" || !isFailedCheckConclusion(r.Conclusion) {
				continue
			}
			checkKey := checkFailureKey(snap.HeadSHA, r.Name, "run", r.ID)
			if snap.SeenChecks[checkKey] {
				continue
			}
			fields := event.Data{
				"name":   r.Name,
				"branch": snap.HeadRef,
				"sha":    snap.HeadSHA,
				"pr":     snap.Number,
			}
			actor := r.App.Slug
			if actor != "" && !strings.HasSuffix(actor, "[bot]") {
				actor += "[bot]"
			}
			ev := event.New("github.check.failed", subject, fields)
			id := fmt.Sprintf("poll:check:%s#%d:%s", snap.Repo, snap.Number, checkKey)
			if err := p.emit(ctx, snap.Repo, id, ev, actor); err != nil {
				return err
			}
			snap.SeenChecks[checkKey] = true
		}
	}

	var st ghStatusResponse
	statusPath := fmt.Sprintf("/repos/%s/commits/%s/status", snap.Repo, snap.HeadSHA)
	if modified, err := p.getConditional(ctx, statusPath, &st); err != nil {
		return err
	} else if modified {
		for _, s := range st.Statuses {
			if s.State != "failure" && s.State != "error" {
				continue
			}
			checkKey := checkFailureKey(snap.HeadSHA, s.Context, "status", s.ID)
			if snap.SeenChecks[checkKey] {
				continue
			}
			fields := event.Data{
				"name":   s.Context,
				"branch": snap.HeadRef,
				"sha":    snap.HeadSHA,
				"pr":     snap.Number,
			}
			ev := event.New("github.check.failed", subject, fields)
			id := fmt.Sprintf("poll:check:%s#%d:%s", snap.Repo, snap.Number, checkKey)
			if err := p.emit(ctx, snap.Repo, id, ev, s.Creator.Login); err != nil {
				return err
			}
			snap.SeenChecks[checkKey] = true
		}
	}

	var suites ghCheckSuitesResponse
	suitesPath := fmt.Sprintf("/repos/%s/commits/%s/check-suites?per_page=100", snap.Repo, snap.HeadSHA)
	if modified, err := p.getConditional(ctx, suitesPath, &suites); err == nil && modified {
		for _, s := range suites.CheckSuites {
			if s.Status != "completed" || s.LatestCheckRunsCount > 0 || !isFailedCheckConclusion(s.Conclusion) {
				continue
			}
			name := s.App.Name
			if name == "" {
				name = s.App.Slug
			}
			checkKey := checkFailureKey(snap.HeadSHA, name, "suite", s.ID)
			if snap.SeenChecks[checkKey] {
				continue
			}
			fields := event.Data{
				"name":   name,
				"branch": snap.HeadRef,
				"sha":    snap.HeadSHA,
				"pr":     snap.Number,
			}
			actor := s.App.Slug
			if actor != "" && !strings.HasSuffix(actor, "[bot]") {
				actor += "[bot]"
			}
			ev := event.New("github.check.failed", subject, fields)
			id := fmt.Sprintf("poll:check:%s#%d:%s", snap.Repo, snap.Number, checkKey)
			if err := p.emit(ctx, snap.Repo, id, ev, actor); err != nil {
				return err
			}
			snap.SeenChecks[checkKey] = true
		}
	}
	return nil
}
