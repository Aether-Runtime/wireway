package serve

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	ghsource "github.com/Aether-Runtime/wireway/source/github"
)

func TestGitHubPollerLifecycleAndETag(t *testing.T) {
	ctx := context.Background()

	var mu sync.Mutex
	phase := 1
	notModifiedCount := 0

	writeJSON := func(w http.ResponseWriter, r *http.Request, etag string, v any) {
		if r.Header.Get("If-None-Match") == etag {
			mu.Lock()
			notModifiedCount++
			mu.Unlock()
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}

	fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		p := phase
		mu.Unlock()

		switch r.URL.Path {
		case "/search/issues":
			items := []map[string]any{}
			if p <= 2 {
				items = append(items,
					map[string]any{
						"number": 1, "title": "Old issue", "html_url": "https://github.com/acme/web/issues/1",
						"repository_url": "https://api.github.com/repos/acme/web", "state": "open",
						"user": map[string]any{"login": "alex"}, "labels": []map[string]any{{"name": "agent"}},
					},
					map[string]any{
						"number": 10, "title": "Existing PR", "html_url": "https://github.com/acme/web/pull/10",
						"repository_url": "https://api.github.com/repos/acme/web", "state": "open",
						"user": map[string]any{"login": "alex"}, "pull_request": map[string]any{},
					},
				)
				writeJSON(w, r, `"search-v1"`, map[string]any{"items": items})
				return
			}
			if p == 3 {
				items = append(items,
					map[string]any{
						"number": 1, "title": "Old issue", "html_url": "https://github.com/acme/web/issues/1",
						"repository_url": "https://api.github.com/repos/acme/web", "state": "open",
						"user": map[string]any{"login": "alex"}, "labels": []map[string]any{{"name": "agent"}},
					},
					map[string]any{
						"number": 2, "title": "New issue", "html_url": "https://github.com/acme/web/issues/2",
						"repository_url": "https://api.github.com/repos/acme/web", "state": "open",
						"user": map[string]any{"login": "alex"}, "labels": []map[string]any{{"name": "agent"}},
					},
					map[string]any{
						"number": 10, "title": "Existing PR", "html_url": "https://github.com/acme/web/pull/10",
						"repository_url": "https://api.github.com/repos/acme/web", "state": "open",
						"user": map[string]any{"login": "alex"}, "pull_request": map[string]any{},
					},
				)
				writeJSON(w, r, `"search-v3"`, map[string]any{"items": items})
				return
			}
			// Phase 4: PR #10 merged, no longer returned by open search.
			writeJSON(w, r, `"search-v4"`, map[string]any{"items": []map[string]any{}})

		case "/repos/acme/web/issues/2/events":
			writeJSON(w, r, `"ie-2"`, []map[string]any{
				{"event": "labeled", "actor": map[string]any{"login": "bob"}, "label": map[string]any{"name": "agent"}},
			})

		case "/repos/acme/web/pulls/10":
			if p < 4 {
				writeJSON(w, r, `"pr10-open"`, map[string]any{
					"number": 10, "title": "Existing PR", "state": "open", "draft": false, "merged": false,
					"html_url": "https://github.com/acme/web/pull/10",
					"user":     map[string]any{"login": "alex"},
					"head":     map[string]any{"ref": "feat", "sha": "sha1", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
					"base":     map[string]any{"ref": "main", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
				})
				return
			}
			writeJSON(w, r, `"pr10-merged"`, map[string]any{
				"number": 10, "title": "Existing PR", "state": "closed", "draft": false, "merged": true,
				"html_url":  "https://github.com/acme/web/pull/10",
				"user":      map[string]any{"login": "alex"},
				"merged_by": map[string]any{"login": "alice"},
				"head":      map[string]any{"ref": "feat", "sha": "finalsha", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
				"base":      map[string]any{"ref": "main", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
			})

		case "/repos/acme/web/pulls/10/reviews":
			reviews := []map[string]any{{"id": 100, "state": "COMMENTED", "body": "old", "user": map[string]any{"login": "alex"}}}
			etag := `"rev-v1"`
			if p >= 3 {
				reviews = append(reviews, map[string]any{"id": 101, "state": "CHANGES_REQUESTED", "body": "fix it", "user": map[string]any{"login": "carol"}})
				etag = `"rev-v3"`
			}
			writeJSON(w, r, etag, reviews)

		case "/repos/acme/web/pulls/10/reviews/101/comments":
			writeJSON(w, r, `"rc-101"`, []map[string]any{
				{"path": "main.go", "original_line": 12, "body": "handle nil"},
			})

		case "/repos/acme/web/issues/10/comments":
			comments := []map[string]any{{"id": 200, "body": "old", "user": map[string]any{"login": "alex"}}}
			etag := `"cmt-v1"`
			if p >= 3 {
				comments = append(comments, map[string]any{"id": 201, "body": "ping", "user": map[string]any{"login": "dave"}})
				etag = `"cmt-v3"`
			}
			writeJSON(w, r, etag, comments)

		case "/repos/acme/web/commits/sha1/check-runs":
			runs := []map[string]any{{"id": 300, "name": "old-fail", "status": "completed", "conclusion": "failure"}}
			etag := `"cr-v1"`
			if p >= 3 {
				runs = append(runs, map[string]any{
					"id": 301, "name": "unit-tests", "status": "completed", "conclusion": "timed_out",
					"app": map[string]any{"slug": "github-actions"},
				})
				etag = `"cr-v3"`
			}
			writeJSON(w, r, etag, map[string]any{"check_runs": runs})

		case "/repos/acme/web/commits/sha1/status":
			statuses := []map[string]any{}
			etag := `"st-v1"`
			if p >= 3 {
				statuses = append(statuses, map[string]any{
					"id": 401, "context": "buildkite/tests", "state": "failure",
					"creator": map[string]any{"login": "buildkite[bot]"},
				})
				etag = `"st-v3"`
			}
			writeJSON(w, r, etag, map[string]any{"statuses": statuses})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeGH.Close()

	srv, err := Open(ctx, Options{
		DBPath:             ":memory:",
		NoAuth:             true,
		GitHubMode:         "poll",
		GitHubQueries:      []string{"repo:acme/web"},
		GitHubPollInterval: time.Second,
		GitHubToken:        "test-token",
		GitHubBase:         fakeGH.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Phase 1: Baseline poll must emit zero events.
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := srv.db.Read(ctx, 0); len(msgs) != 0 {
		t.Fatalf("baseline poll emitted %d events, want 0", len(msgs))
	}

	// Phase 2: Unchanged state -> ETag 304 responses, still 0 events.
	mu.Lock()
	phase = 2
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got304 := notModifiedCount
	mu.Unlock()
	if got304 == 0 {
		t.Fatal("expected conditional ETag 304 Not Modified responses")
	}
	if msgs, _ := srv.db.Read(ctx, 0); len(msgs) != 0 {
		t.Fatalf("unchanged poll emitted %d events, want 0", len(msgs))
	}

	// Phase 3: New issue + label, review + inline comment, PR comment, failed check-run + commit status.
	mu.Lock()
	phase = 3
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// Repeat phase 3 poll -> zero duplicates.
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}

	msgs, err := srv.db.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	byType := map[string][]event.Event{}
	for _, m := range msgs {
		var ev event.Event
		if err := event.DecodeJSON(m.Event, &ev); err != nil {
			t.Fatal(err)
		}
		byType[ev.Type] = append(byType[ev.Type], ev)
	}
	if len(byType["github.issue.opened"]) != 1 || len(byType["github.issue.labeled"]) != 1 {
		t.Fatalf("unexpected issue events: %+v", byType)
	}
	if byType["github.issue.labeled"][0].Actor.Name != "bob" {
		t.Fatalf("expected label actor bob, got %+v", byType["github.issue.labeled"][0].Actor)
	}
	if len(byType["github.pull_request.review"]) != 1 {
		t.Fatalf("expected 1 review event, got %d", len(byType["github.pull_request.review"]))
	}
	rev := byType["github.pull_request.review"][0].Data["review"].(event.Data)
	comments := rev["comments"].([]any)
	if rev["state"] != "changes_requested" || len(comments) != 1 || comments[0].(event.Data)["line"] != json.Number("12") {
		t.Fatalf("unexpected review payload: %+v", rev)
	}
	if len(byType["github.pull_request.comment"]) != 1 {
		t.Fatalf("expected 1 PR comment event, got %d", len(byType["github.pull_request.comment"]))
	}
	if len(byType["github.check.failed"]) != 2 {
		t.Fatalf("expected 2 failed check events (check-run + commit status), got %d", len(byType["github.check.failed"]))
	}

	// Phase 4: PR #10 squash-merged -> emits github.pull_request.merged with final head.sha.
	mu.Lock()
	phase = 4
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	all, err := srv.db.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var merged event.Event
	if err := event.DecodeJSON(all[len(all)-1].Event, &merged); err != nil {
		t.Fatal(err)
	}
	if merged.Type != "github.pull_request.merged" || merged.Actor.Name != "alice" || merged.Data["head"].(event.Data)["sha"] != "finalsha" {
		t.Fatalf("unexpected merged event: %+v", merged)
	}
}

func TestLoadConfigAndPollValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "serve.toml")
	src := `
listen = "127.0.0.1:8090"
no_auth = true

[github]
mode = "poll"
interval = "15s"
events = ["issues", "pull_request"]
queries = ["repo:acme/web is:pr author:@me"]
`
	if err := os.WriteFile(path, []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.NoAuth || cfg.GitHub.Mode != "poll" || len(cfg.GitHub.Queries) != 1 {
		t.Fatalf("unexpected loaded config: %+v", cfg)
	}

	// Poll mode without token must fail clearly.
	if _, err := Open(context.Background(), Options{
		DBPath:        ":memory:",
		NoAuth:        true,
		GitHubMode:    "poll",
		GitHubQueries: []string{"repo:acme/web"},
	}); err == nil {
		t.Fatal("expected poll mode without token to fail")
	}

	// Unknown field in serve.toml must fail.
	bad := filepath.Join(dir, "bad.toml")
	_ = os.WriteFile(bad, []byte("unknown_key = true\n"), 0600)
	if _, err := LoadConfig(bad, true); err == nil {
		t.Fatal("expected unknown field error")
	}
}

func TestGitHubNotificationsAndRateBudget(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	phase := 1
	notifCalls := 0
	searchCalls := 0
	lastModSeen := false

	fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		p := phase
		mu.Unlock()

		switch r.URL.Path {
		case "/notifications":
			mu.Lock()
			notifCalls++
			if r.Header.Get("If-Modified-Since") == "Sun, 13 Dec 2026 00:00:00 GMT" {
				lastModSeen = true
			}
			mu.Unlock()
			w.Header().Set("Last-Modified", "Sun, 13 Dec 2026 00:00:00 GMT")
			if p == 1 {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode([]map[string]any{})
				return
			}
			// Respect X-Poll-Interval on phase 2 so phase 3 skips /notifications.
			w.Header().Set("X-Poll-Interval", "60")
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":         "n1",
					"updated_at": "2026-12-13T00:01:00Z",
					"repository": map[string]any{"full_name": "acme/web"},
					"subject": map[string]any{
						"type": "Issue",
						"url":  "https://api.github.com/repos/acme/web/issues/55",
					},
				},
			})

		case "/repos/acme/web/issues/55":
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"number":   55,
				"title":    "From notification",
				"html_url": "https://github.com/acme/web/issues/55",
				"state":    "open",
				"user":     map[string]any{"login": "alex"},
				"labels":   []map[string]any{{"name": "agent"}},
			})

		case "/repos/acme/web/issues/55/events":
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode([]map[string]any{
				{"event": "labeled", "actor": map[string]any{"login": "alex"}, "label": map[string]any{"name": "agent"}},
			})

		case "/search/issues":
			mu.Lock()
			searchCalls++
			mu.Unlock()
			// Exhaust search bucket on first call; subsequent calls must be skipped until reset.
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "4102444800")
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeGH.Close()

	srv, err := Open(ctx, Options{
		DBPath:             ":memory:",
		NoAuth:             true,
		GitHubMode:         "poll",
		GitHubQueries:      []string{"repo:acme/web is:issue"},
		GitHubPollInterval: time.Second,
		GitHubToken:        "tok",
		GitHubBase:         fakeGH.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Phase 1: baseline + exhausts search budget.
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// Phase 2: /notifications delivers issue #55 (and sets X-Poll-Interval: 60), search skipped due to rate budget.
	mu.Lock()
	phase = 2
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// Phase 3: both /notifications (X-Poll-Interval) and /search/issues (rate reset) are skipped.
	mu.Lock()
	phase = 3
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	nc, sc, lm := notifCalls, searchCalls, lastModSeen
	mu.Unlock()
	if nc != 2 {
		t.Fatalf("expected X-Poll-Interval to limit /notifications to 2 calls, got %d", nc)
	}
	if sc != 1 {
		t.Fatalf("expected search rate budget to limit /search/issues to 1 call, got %d", sc)
	}
	if !lm {
		t.Fatal("expected If-Modified-Since header on second /notifications call")
	}
	msgs, _ := srv.db.Read(ctx, 0)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 events (opened + labeled) from notification, got %d", len(msgs))
	}
}

func TestGHHostnameAndTokenResolution(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GITHUB_API_URL", "")
	t.Setenv("GH_HOST", "")

	cases := map[string]string{
		"":                                    "",
		"https://api.github.com":              "",
		"https://github.com/api/v3":           "",
		"http://127.0.0.1:9999":               "",
		"https://github.corp.com/api/v3":      "github.corp.com",
		"https://ghe.example.org:8443/api/v3": "ghe.example.org",
	}
	for input, want := range cases {
		if got := ghHostname(input); got != want {
			t.Errorf("ghHostname(%q) = %q, want %q", input, got, want)
		}
	}

	dir := t.TempDir()
	stub := filepath.Join(dir, "gh")
	script := `#!/bin/sh
if [ "$1 $2 $3 $4" = "auth token --hostname github.corp.com" ]; then
  echo ghe_token_123
  exit 0
fi
if [ "$1 $2" = "auth token" ] && [ "$#" -eq 2 ]; then
  echo dotcom_token_456
  exit 0
fi
if [ "$1 $2 $3 $4" = "api --hostname github.corp.com user" ]; then
  echo corp-alice
  exit 0
fi
exit 1
`
	if err := os.WriteFile(stub, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	tok, src := ResolveGitHubTokenFor("https://github.corp.com/api/v3", "")
	if tok != "ghe_token_123" || src != "gh auth token --hostname github.corp.com" {
		t.Fatalf("got (%q, %q), want GHE token", tok, src)
	}
	tok, src = ResolveGitHubTokenFor("", "")
	if tok != "dotcom_token_456" || src != "gh auth token" {
		t.Fatalf("got (%q, %q), want dotcom token", tok, src)
	}
}

func TestCheckPollCoverage(t *testing.T) {
	// Default queries miss unassigned issue label trigger, but cover PRs via `is:pr author:@me`.
	if ghsource.PollQueriesCoverIssue(DefaultLocalQueries, "acme/web", "agent") {
		t.Fatal("default queries should not cover unassigned issue label")
	}
	if !ghsource.PollQueriesCoverPRs(DefaultLocalQueries, "acme/web") {
		t.Fatal("default queries should cover PRs")
	}

	// Only an issue query covers implement-github, but not PRs.
	issueOnly := []string{"repo:acme/web is:issue label:agent"}
	if !ghsource.PollQueriesCoverIssue(issueOnly, "acme/web", "agent") {
		t.Fatal("issue query should cover acme/web label:agent")
	}
	if ghsource.PollQueriesCoverPRs(issueOnly, "acme/web") {
		t.Fatal("issue-only query should not cover PRs")
	}

	// Both queries cover both.
	both := []string{"repo:acme/web is:pr author:@me", "repo:acme/web is:issue label:agent"}
	if !ghsource.PollQueriesCoverIssue(both, "acme/web", "agent") || !ghsource.PollQueriesCoverPRs(both, "acme/web") {
		t.Fatal("combined queries should cover both issues and PRs")
	}

	// Quoted label and org scope both work.
	if !ghsource.PollQueriesCoverIssue([]string{`org:acme is:issue label:"needs agent"`}, "acme/web", "needs agent") {
		t.Fatal("quoted org query should cover label with space")
	}
}

func TestNotificationsRespectQueryRepoScopeAndCheckSuites(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	phase := 1
	otherRepoHit := false

	fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		p := phase
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/notifications":
			if p == 1 {
				json.NewEncoder(w).Encode([]any{})
				return
			}
			json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":         "n-other",
					"repository": map[string]any{"full_name": "other/monorepo"},
					"subject":    map[string]any{"type": "PullRequest", "url": "https://api.github.com/repos/other/monorepo/pulls/999"},
				},
				{
					"id":         "n-mine",
					"repository": map[string]any{"full_name": "acme/web"},
					"subject":    map[string]any{"type": "PullRequest", "url": "https://api.github.com/repos/acme/web/pulls/12"},
				},
			})
		case "/repos/other/monorepo/pulls/999":
			mu.Lock()
			otherRepoHit = true
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
		case "/search/issues":
			json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		case "/repos/acme/web/pulls/12":
			json.NewEncoder(w).Encode(map[string]any{
				"number":   12,
				"title":    "PR 12",
				"state":    "open",
				"user":     map[string]any{"login": "alex"},
				"head":     map[string]any{"ref": "ww-12", "sha": "deadbeef", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
				"base":     map[string]any{"ref": "main", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
				"html_url": "https://github.com/acme/web/pull/12",
			})
		case "/repos/acme/web/pulls/12/reviews", "/repos/acme/web/issues/12/comments":
			json.NewEncoder(w).Encode([]any{})
		case "/repos/acme/web/commits/deadbeef/check-runs":
			json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{}})
		case "/repos/acme/web/commits/deadbeef/status":
			json.NewEncoder(w).Encode(map[string]any{"statuses": []any{}})
		case "/repos/acme/web/commits/deadbeef/check-suites":
			// Two check suites for the same commit & app (e.g. push + pull_request) must coalesce to 1 event.
			json.NewEncoder(w).Encode(map[string]any{
				"check_suites": []map[string]any{
					{
						"id":                      777,
						"status":                  "completed",
						"conclusion":              "startup_failure",
						"latest_check_runs_count": 0,
						"app":                     map[string]any{"name": "GitHub Actions", "slug": "github-actions"},
					},
					{
						"id":                      778,
						"status":                  "completed",
						"conclusion":              "startup_failure",
						"latest_check_runs_count": 0,
						"app":                     map[string]any{"name": "GitHub Actions", "slug": "github-actions"},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeGH.Close()

	srv, err := Open(ctx, Options{
		DBPath:             ":memory:",
		NoAuth:             true,
		GitHubMode:         "poll",
		GitHubQueries:      []string{"repo:acme/web is:pr author:@me"},
		GitHubPollInterval: time.Second,
		GitHubToken:        "tok",
		GitHubBase:         fakeGH.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	phase = 2
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if otherRepoHit {
		t.Fatal("poller fetched notification PR from out-of-scope repo other/monorepo")
	}
	msgs, _ := srv.db.Read(ctx, 0)
	checkFailedCount := 0
	for _, m := range msgs {
		var ev event.Event
		_ = event.DecodeJSON(m.Event, &ev)
		if ev.Type == "github.check.failed" && ev.Data["branch"] == "ww-12" && ev.Data["name"] == "GitHub Actions" {
			checkFailedCount++
		}
	}
	if checkFailedCount != 1 {
		t.Fatalf("expected exactly 1 coalesced github.check.failed from duplicate check-suites, got %d (total msgs=%d)", checkFailedCount, len(msgs))
	}
}

func TestPollerReportsStatusErrorAndRecovery(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	fail := true
	fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		shouldFail := fail
		mu.Unlock()
		if shouldFail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/notifications" {
			json.NewEncoder(w).Encode([]any{})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
	}))
	defer fakeGH.Close()

	srv, err := Open(ctx, Options{
		DBPath:             ":memory:",
		NoAuth:             true,
		GitHubMode:         "poll",
		GitHubQueries:      []string{"repo:acme/web is:issue"},
		GitHubPollInterval: time.Second,
		GitHubToken:        "tok",
		GitHubBase:         fakeGH.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	var statuses []string
	srv.OnPollStatus(func(err error) {
		if err != nil {
			statuses = append(statuses, err.Error())
		} else {
			statuses = append(statuses, "ok")
		}
	})

	srv.pollerNamed("github").Tick(ctx)
	mu.Lock()
	fail = false
	mu.Unlock()
	srv.pollerNamed("github").Tick(ctx)

	if len(statuses) != 2 || !strings.Contains(statuses[0], "500") || statuses[1] != "ok" {
		t.Fatalf("unexpected poll statuses: %v", statuses)
	}
}

func TestPollerSurfacesSAML403AndAllowsRelabeling(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	phase := 1
	fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		p := phase
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/notifications" {
			json.NewEncoder(w).Encode([]any{})
			return
		}
		if p == 1 {
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(map[string]string{"message": "Resource protected by organization SAML enforcement"})
			return
		}
		switch r.URL.Path {
		case "/search/issues":
			if p == 2 {
				json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
				return
			}
			labels := []map[string]any{}
			if p == 3 || p == 5 {
				labels = []map[string]any{{"name": "agent"}}
			}
			json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{
					"number":         7,
					"title":          "Retryable issue",
					"html_url":       "https://github.com/acme/web/issues/7",
					"repository_url": "https://api.github.com/repos/acme/web",
					"state":          "open",
					"user":           map[string]any{"login": "alex"},
					"labels":         labels,
				}},
			})
		case "/repos/acme/web/issues/7/events":
			evs := []map[string]any{
				{"id": 1001, "event": "labeled", "actor": map[string]any{"login": "alex"}, "label": map[string]any{"name": "agent"}},
			}
			if p >= 5 {
				evs = append(evs, map[string]any{
					"id": 1002, "event": "labeled", "actor": map[string]any{"login": "alex"}, "label": map[string]any{"name": "agent"},
				})
			}
			json.NewEncoder(w).Encode(evs)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeGH.Close()

	srv, err := Open(ctx, Options{
		DBPath:             ":memory:",
		NoAuth:             true,
		GitHubMode:         "poll",
		GitHubQueries:      []string{"repo:acme/web is:issue"},
		GitHubPollInterval: time.Second,
		GitHubToken:        "tok",
		GitHubBase:         fakeGH.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Phase 1: SAML 403 must surface an error rather than being silently ignored.
	err = srv.PollOnce(ctx)
	if err == nil || !strings.Contains(err.Error(), "SAML enforcement") {
		t.Fatalf("expected SAML 403 error, got %v", err)
	}

	// Phase 2: clean empty baseline after SAML error resolves.
	mu.Lock()
	phase = 2
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}

	// Phase 3: issue #7 labeled (event id 1001) -> emits opened + labeled.
	mu.Lock()
	phase = 3
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}

	// Phase 4: label removed.
	mu.Lock()
	phase = 4
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}

	// Phase 5: label re-added (event id 1002) -> emits a second github.issue.labeled event!
	mu.Lock()
	phase = 5
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}

	msgs, _ := srv.db.Read(ctx, 0)
	labeledCount := 0
	for _, m := range msgs {
		var ev event.Event
		_ = event.DecodeJSON(m.Event, &ev)
		if ev.Type == "github.issue.labeled" {
			labeledCount++
		}
	}
	if labeledCount != 2 {
		t.Fatalf("expected 2 github.issue.labeled events after re-label, got %d", labeledCount)
	}
}

func TestBaselineIgnoresAlreadyMergedPRFromNotifications(t *testing.T) {
	ctx := context.Background()
	fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/notifications":
			json.NewEncoder(w).Encode([]map[string]any{{
				"id":         "n-old-merged",
				"repository": map[string]any{"full_name": "acme/web"},
				"subject":    map[string]any{"type": "PullRequest", "url": "https://api.github.com/repos/acme/web/pulls/88"},
			}})
		case "/search/issues":
			json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		case "/repos/acme/web/pulls/88":
			json.NewEncoder(w).Encode(map[string]any{
				"number":    88,
				"title":     "Already merged last week",
				"state":     "closed",
				"merged":    true,
				"merged_by": map[string]any{"login": "alex"},
				"user":      map[string]any{"login": "alex"},
				"head":      map[string]any{"ref": "ww-88", "sha": "oldsha", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
				"base":      map[string]any{"ref": "main", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
				"html_url":  "https://github.com/acme/web/pull/88",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeGH.Close()

	srv, err := Open(ctx, Options{
		DBPath:             ":memory:",
		NoAuth:             true,
		GitHubMode:         "poll",
		GitHubQueries:      []string{"repo:acme/web is:pr author:@me"},
		GitHubPollInterval: time.Second,
		GitHubToken:        "tok",
		GitHubBase:         fakeGH.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	msgs, _ := srv.db.Read(ctx, 0)
	if len(msgs) != 0 {
		t.Fatalf("expected 0 events on baseline for already-merged PR, got %d", len(msgs))
	}
	tracked, _ := srv.db.listPollState(ctx, "pr")
	if len(tracked) != 0 {
		t.Fatalf("expected already-merged PR not to be tracked, got %v", tracked)
	}
}

func TestLabelScopedRelabelAndDeletedPRPruning(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	phase := 1

	fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		p := phase
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/notifications":
			json.NewEncoder(w).Encode([]any{})
		case "/search/issues":
			q := r.URL.Query().Get("q")
			if strings.Contains(q, "is:pr") {
				if p == 1 {
					json.NewEncoder(w).Encode(map[string]any{
						"items": []map[string]any{{
							"number":         50,
							"title":          "Vanishing PR",
							"html_url":       "https://github.com/acme/web/pull/50",
							"repository_url": "https://api.github.com/repos/acme/web",
							"state":          "open",
							"user":           map[string]any{"login": "alex"},
							"pull_request":   map[string]any{},
						}},
					})
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
				return
			}
			// Label-scoped query (`repo:acme/web is:issue label:agent`):
			// Phase 1: baseline with issue #7 already labeled (event 1001).
			// Phase 2: comment added (updated_at changes, same event 1001) -> must NOT fire.
			// Phase 3: unlabeled (disappears from label:agent search results!).
			// Phase 4: re-labeled (reappears with new updated_at and event 1002) -> MUST fire once!
			if p == 3 {
				json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
				return
			}
			updated := map[int]string{
				1: "2026-12-14T00:00:00Z",
				2: "2026-12-14T00:05:00Z",
				4: "2026-12-14T00:10:00Z",
			}[p]
			json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{
					"number":         7,
					"title":          "Label scoped issue",
					"html_url":       "https://github.com/acme/web/issues/7",
					"repository_url": "https://api.github.com/repos/acme/web",
					"state":          "open",
					"updated_at":     updated,
					"user":           map[string]any{"login": "alex"},
					"labels":         []map[string]any{{"name": "agent"}},
				}},
			})
		case "/repos/acme/web/issues/7/events":
			evs := []map[string]any{
				{"id": 1001, "event": "labeled", "actor": map[string]any{"login": "alex"}, "label": map[string]any{"name": "agent"}},
			}
			if p >= 4 {
				evs = append(evs, map[string]any{
					"id": 1002, "event": "labeled", "actor": map[string]any{"login": "alex"}, "label": map[string]any{"name": "agent"},
				})
			}
			json.NewEncoder(w).Encode(evs)
		case "/repos/acme/web/pulls/50":
			if p >= 2 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"number":   50,
				"title":    "Vanishing PR",
				"state":    "open",
				"user":     map[string]any{"login": "alex"},
				"head":     map[string]any{"ref": "ww-50", "sha": "abc", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
				"base":     map[string]any{"ref": "main", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
				"html_url": "https://github.com/acme/web/pull/50",
			})
		case "/repos/acme/web/pulls/50/reviews", "/repos/acme/web/issues/50/comments":
			json.NewEncoder(w).Encode([]any{})
		case "/repos/acme/web/commits/abc/check-runs":
			json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{}})
		case "/repos/acme/web/commits/abc/status":
			json.NewEncoder(w).Encode(map[string]any{"statuses": []any{}})
		case "/repos/acme/web/commits/abc/check-suites":
			json.NewEncoder(w).Encode(map[string]any{"check_suites": []any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeGH.Close()

	srv, err := Open(ctx, Options{
		DBPath:     ":memory:",
		NoAuth:     true,
		GitHubMode: "poll",
		GitHubQueries: []string{
			"repo:acme/web is:pr author:@me",
			"repo:acme/web is:issue label:agent",
		},
		GitHubPollInterval: time.Second,
		GitHubToken:        "tok",
		GitHubBase:         fakeGH.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	for nextPhase := 1; nextPhase <= 4; nextPhase++ {
		mu.Lock()
		phase = nextPhase
		mu.Unlock()
		if err := srv.PollOnce(ctx); err != nil {
			t.Fatalf("phase %d unexpected error: %v", nextPhase, err)
		}
	}

	// PR #50 returned 404 in phase 2 and must have been pruned cleanly.
	tracked, _ := srv.db.listPollState(ctx, "pr")
	if len(tracked) != 0 {
		t.Fatalf("expected 404 PR to be pruned, got %v", tracked)
	}

	// Issue #7 must have emitted exactly 1 github.issue.labeled (for event 1002 in phase 4, NOT baseline or comment).
	msgs, _ := srv.db.Read(ctx, 0)
	if len(msgs) != 1 {
		t.Fatalf("expected exactly 1 relabel event, got %d", len(msgs))
	}
	var ev event.Event
	_ = event.DecodeJSON(msgs[0].Event, &ev)
	if ev.Type != "github.issue.labeled" || ev.Data["label"] != "agent" {
		t.Fatalf("unexpected event: %+v", ev)
	}
}

func TestIssueCommentPollBaselineAndDedup(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	phase := 1

	fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		p := phase
		mu.Unlock()
		switch r.URL.Path {
		case "/notifications":
			w.WriteHeader(http.StatusForbidden)
			return
		case "/search/issues":
			updated := "2026-12-10T09:00:00Z"
			count := 1
			if p >= 2 {
				updated = "2026-12-10T09:05:00Z"
				count = 2
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{
					"number":         9,
					"title":          "Backoff",
					"body":           "Add backoff",
					"html_url":       "https://github.com/acme/web/issues/9",
					"repository_url": "https://api.github.com/repos/acme/web",
					"state":          "open",
					"updated_at":     updated,
					"comments":       count,
					"user":           map[string]any{"login": "sam"},
					"labels":         []map[string]any{},
				}},
			})
			return
		case "/repos/acme/web/issues/9/comments":
			comments := []map[string]any{
				{"id": 100, "body": "old baseline comment", "user": map[string]any{"login": "sam"}},
			}
			if p >= 2 {
				comments = append(comments, map[string]any{
					"id": 101, "body": "@claude please investigate", "user": map[string]any{"login": "alex"},
				})
			}
			_ = json.NewEncoder(w).Encode(comments)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer fakeGH.Close()

	srv, err := Open(ctx, Options{
		DBPath:             ":memory:",
		NoAuth:             true,
		GitHubMode:         "poll",
		GitHubQueries:      []string{"repo:acme/web is:issue"},
		GitHubPollInterval: time.Second,
		GitHubToken:        "tok",
		GitHubBase:         fakeGH.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Phase 1 (baseline): existing comment #100 must NOT emit.
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := srv.db.Read(ctx, 0); len(msgs) != 0 {
		t.Fatalf("baseline should not emit events, got %d", len(msgs))
	}

	// Phase 2: new comment #101 emits github.issue.comment.
	mu.Lock()
	phase = 2
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// Phase 3 (repeat): stays deduplicated.
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}

	msgs, _ := srv.db.Read(ctx, 0)
	if len(msgs) != 1 {
		t.Fatalf("expected exactly 1 github.issue.comment event, got %d", len(msgs))
	}
	var ev event.Event
	_ = event.DecodeJSON(msgs[0].Event, &ev)
	if ev.Type != "github.issue.comment" || ev.Actor.Name != "alex" || ev.Subject != "github:acme/web#9" {
		t.Fatalf("unexpected event: %+v", ev)
	}
	commentData, _ := ev.Data["comment"].(event.Data)
	if commentData["body"] != "@claude please investigate" {
		t.Fatalf("unexpected comment body: %+v", commentData)
	}
}

func TestPRCommentsPaginationPast100(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	phase := 1
	page1HitsPhase2 := 0

	fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		p := phase
		mu.Unlock()
		switch r.URL.Path {
		case "/notifications":
			w.WriteHeader(http.StatusForbidden)
			return
		case "/search/issues":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{
					"number":         40,
					"title":          "Long PR",
					"html_url":       "https://github.com/acme/web/pull/40",
					"repository_url": "https://api.github.com/repos/acme/web",
					"state":          "open",
					"user":           map[string]any{"login": "alex"},
					"pull_request":   map[string]any{"url": "https://api.github.com/repos/acme/web/pulls/40"},
				}},
			})
			return
		case "/repos/acme/web/pulls/40":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   40,
				"title":    "Long PR",
				"body":     "body",
				"html_url": "https://github.com/acme/web/pull/40",
				"state":    "open",
				"user":     map[string]any{"login": "alex"},
				"head":     map[string]any{"ref": "feat/long", "sha": "sha40", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
				"base":     map[string]any{"ref": "main", "repo": map[string]any{"id": 1, "full_name": "acme/web"}},
			})
			return
		case "/repos/acme/web/pulls/40/reviews":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
			return
		case "/repos/acme/web/commits/sha40/check-runs":
			_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{}})
			return
		case "/repos/acme/web/commits/sha40/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"statuses": []any{}})
			return
		case "/repos/acme/web/commits/sha40/check-suites":
			_ = json.NewEncoder(w).Encode(map[string]any{"check_suites": []any{}})
			return
		case "/repos/acme/web/issues/40/comments":
			page := r.URL.Query().Get("page")
			if page == "" || page == "1" {
				if p >= 2 {
					mu.Lock()
					page1HitsPhase2++
					mu.Unlock()
				}
				batch := make([]map[string]any, 100)
				for i := range batch {
					batch[i] = map[string]any{"id": i + 1, "body": "old", "user": map[string]any{"login": "sam"}}
				}
				_ = json.NewEncoder(w).Encode(batch)
				return
			}
			if page == "2" {
				batch := []map[string]any{
					{"id": 101, "body": "baseline p2", "user": map[string]any{"login": "sam"}},
				}
				if p >= 2 {
					batch = append(batch, map[string]any{
						"id": 102, "body": "@claude comment 102", "user": map[string]any{"login": "alex"},
					})
				}
				_ = json.NewEncoder(w).Encode(batch)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer fakeGH.Close()

	srv, err := Open(ctx, Options{
		DBPath:             ":memory:",
		NoAuth:             true,
		GitHubMode:         "poll",
		GitHubQueries:      []string{"repo:acme/web is:pr author:@me"},
		GitHubPollInterval: time.Second,
		GitHubToken:        "tok",
		GitHubBase:         fakeGH.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Phase 1 (baseline): pages 1 and 2 seeded with 0 events emitted.
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := srv.db.Read(ctx, 0); len(msgs) != 0 {
		t.Fatalf("baseline should not emit, got %d", len(msgs))
	}

	// Phase 2: comment #102 arrives on page 2; poller starts directly on page 2 (no page 1 refetch).
	mu.Lock()
	phase = 2
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if page1HitsPhase2 != 0 {
		t.Fatalf("expected poller to resume at page 2 without refetching page 1, got %d page-1 hits", page1HitsPhase2)
	}
	msgs, _ := srv.db.Read(ctx, 0)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 comment event from page 2, got %d", len(msgs))
	}
	var ev event.Event
	_ = event.DecodeJSON(msgs[0].Event, &ev)
	commentData, _ := ev.Data["comment"].(event.Data)
	if ev.Type != "github.pull_request.comment" || commentData["body"] != "@claude comment 102" {
		t.Fatalf("unexpected event: %+v", ev)
	}
}
