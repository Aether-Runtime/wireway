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
)

func TestLinearPollLifecycleAndRestartDedup(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	phase := 1
	var seenFilters []map[string]any
	var seenAuth string

	fakeLinear := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req linearGQLRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		p := phase
		seenAuth = r.Header.Get("Authorization")
		if f, ok := req.Variables["filter"].(map[string]any); ok {
			seenFilters = append(seenFilters, f)
		}
		mu.Unlock()

		var issues []map[string]any
		switch p {
		case 1:
			// Baseline: pre-existing issue already has label, assignee, and comment. Must NOT fire.
			issues = []map[string]any{
				{
					"id":          "iss-1",
					"identifier":  "ENG-1",
					"title":       "Existing issue",
					"description": "Already here",
					"createdAt":   "2026-12-10T08:00:00Z",
					"updatedAt":   "2026-12-10T09:00:00Z",
					"team":        map[string]any{"key": "ENG", "name": "Engineering"},
					"state":       map[string]any{"type": "started"},
					"creator":     map[string]any{"id": "u-1", "name": "Alex", "email": "alex@example.org"},
					"assignee":    map[string]any{"id": "u-1", "name": "Alex", "email": "alex@example.org"},
					"labels":      map[string]any{"nodes": []map[string]any{{"id": "lbl-bug", "name": "bug"}}},
					"comments": map[string]any{"nodes": []map[string]any{
						{"id": "cmt-0", "body": "old comment", "createdAt": "2026-12-10T08:30:00Z", "user": map[string]any{"id": "u-1", "name": "Alex", "email": "alex@example.org"}},
					}},
					"history": map[string]any{"nodes": []map[string]any{}},
				},
			}
		case 2:
			// Phase 2:
			// - iss-1 gets label "agent", reassigned to u-2, closed, and gets a new comment.
			// - iss-2 is a brand-new issue created after baseline.
			// - iss-3 is an OLD pre-baseline issue that just entered the filter because "agent" was added.
			issues = []map[string]any{
				{
					"id":          "iss-1",
					"identifier":  "ENG-1",
					"title":       "Existing issue",
					"description": "Already here",
					"createdAt":   "2026-12-10T08:00:00Z",
					"updatedAt":   "2026-12-10T09:05:00Z",
					"team":        map[string]any{"key": "ENG", "name": "Engineering"},
					"state":       map[string]any{"type": "completed"},
					"creator":     map[string]any{"id": "u-1", "name": "Alex", "email": "alex@example.org"},
					"assignee":    map[string]any{"id": "u-2", "name": "Sam", "email": "sam@example.org"},
					"labels": map[string]any{"nodes": []map[string]any{
						{"id": "lbl-bug", "name": "bug"},
						{"id": "lbl-agent", "name": "agent"},
					}},
					"comments": map[string]any{"nodes": []map[string]any{
						{"id": "cmt-0", "body": "old comment", "createdAt": "2026-12-10T08:30:00Z", "user": map[string]any{"id": "u-1", "name": "Alex", "email": "alex@example.org"}},
						{"id": "cmt-2", "body": "second", "createdAt": "2026-12-10T09:04:00Z", "user": map[string]any{"id": "u-2", "name": "Sam", "email": "sam@example.org"}},
						{"id": "cmt-1", "body": "first", "createdAt": "2026-12-10T09:03:00Z", "user": map[string]any{"id": "u-bot", "name": "Bot", "email": "bot@example.org"}},
					}},
					"history": map[string]any{"nodes": []map[string]any{
						{"id": "h-lbl", "createdAt": "2026-12-10T09:01:00Z", "actor": map[string]any{"id": "u-1", "name": "Alex", "email": "alex@example.org"}, "addedLabelIds": []string{"lbl-agent"}},
						{"id": "h-asgn", "createdAt": "2026-12-10T09:02:00Z", "actor": map[string]any{"id": "u-1", "name": "Alex", "email": "alex@example.org"}, "toAssigneeId": "u-2"},
						{"id": "h-close", "createdAt": "2026-12-10T09:05:00Z", "actor": map[string]any{"id": "u-2", "name": "Sam", "email": "sam@example.org"}, "toState": map[string]any{"type": "completed"}},
					}},
				},
				{
					"id":          "iss-2",
					"identifier":  "ENG-2",
					"title":       "Brand new",
					"description": "Created after baseline",
					"createdAt":   "2026-12-10T09:06:00Z",
					"updatedAt":   "2026-12-10T09:06:00Z",
					"team":        map[string]any{"key": "ENG", "name": "Engineering"},
					"state":       map[string]any{"type": "backlog"},
					"creator":     map[string]any{"id": "u-1", "name": "Alex", "email": "alex@example.org"},
					"labels":      map[string]any{"nodes": []map[string]any{}},
					"comments":    map[string]any{"nodes": []map[string]any{}},
					"history":     map[string]any{"nodes": []map[string]any{}},
				},
				{
					"id":          "iss-3",
					"identifier":  "ENG-3",
					"title":       "Old issue newly labeled",
					"description": "Created last week",
					"createdAt":   "2026-12-01T08:00:00Z",
					"updatedAt":   "2026-12-10T09:07:00Z",
					"team":        map[string]any{"key": "ENG", "name": "Engineering"},
					"state":       map[string]any{"type": "unstarted"},
					"creator":     map[string]any{"id": "u-2", "name": "Sam", "email": "sam@example.org"},
					"labels":      map[string]any{"nodes": []map[string]any{{"id": "lbl-agent", "name": "agent"}}},
					"comments":    map[string]any{"nodes": []map[string]any{}},
					"history": map[string]any{"nodes": []map[string]any{
						{"id": "h-old-lbl", "createdAt": "2026-12-10T09:07:00Z", "actor": map[string]any{"id": "u-1", "name": "Alex", "email": "alex@example.org"}, "addedLabelIds": []string{"lbl-agent"}},
					}},
				},
			}
		case 3:
			// Phase 3: iss-3 had "agent" removed and re-added with a new history entry.
			issues = []map[string]any{
				{
					"id":          "iss-3",
					"identifier":  "ENG-3",
					"title":       "Old issue newly labeled",
					"description": "Created last week",
					"createdAt":   "2026-12-01T08:00:00Z",
					"updatedAt":   "2026-12-10T09:10:00Z",
					"team":        map[string]any{"key": "ENG", "name": "Engineering"},
					"state":       map[string]any{"type": "unstarted"},
					"creator":     map[string]any{"id": "u-2", "name": "Sam", "email": "sam@example.org"},
					"labels":      map[string]any{"nodes": []map[string]any{{"id": "lbl-agent", "name": "agent"}}},
					"comments":    map[string]any{"nodes": []map[string]any{}},
					"history": map[string]any{"nodes": []map[string]any{
						{"id": "h-old-lbl", "createdAt": "2026-12-10T09:07:00Z", "actor": map[string]any{"id": "u-1", "name": "Alex", "email": "alex@example.org"}, "addedLabelIds": []string{"lbl-agent"}},
						{"id": "h-relbl", "createdAt": "2026-12-10T09:10:00Z", "actor": map[string]any{"id": "u-1", "name": "Alex", "email": "alex@example.org"}, "addedLabelIds": []string{"lbl-agent"}},
					}},
				},
			}
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"organization": map[string]any{"id": "org-1"},
				"issues": map[string]any{
					"nodes":    issues,
					"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
				},
			},
		})
	}))
	defer fakeLinear.Close()

	dbPath := filepath.Join(t.TempDir(), "server.db")
	openOpts := Options{
		NoAuth:             true,
		DBPath:             dbPath,
		LinearMode:         "poll",
		LinearAPIKey:       "lin_api_secret",
		LinearBase:         fakeLinear.URL,
		LinearApp:          "u-bot",
		LinearPollInterval: time.Second,
	}
	srv, err := Open(ctx, openOpts)
	if err != nil {
		t.Fatal(err)
	}

	// Phase 1: baseline must emit 0 events.
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if msgs, err := srv.db.Read(ctx, 0); err != nil || len(msgs) != 0 {
		t.Fatalf("baseline emitted %d events (want 0), err=%v", len(msgs), err)
	}
	mu.Lock()
	if seenAuth != "lin_api_secret" {
		t.Fatalf("expected raw Linear API key in Authorization header, got %q", seenAuth)
	}
	mu.Unlock()

	// Phase 2: incremental poll.
	mu.Lock()
	phase = 2
	mu.Unlock()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	msgs, err := srv.db.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var events []event.Event
	for _, m := range msgs {
		var e event.Event
		if err := event.DecodeJSON(m.Event, &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	// Expect:
	// 1. ENG-1 labeled (agent, actor alex)
	// 2. ENG-1 assigned (sam, actor alex)
	// 3. ENG-1 closed (actor sam)
	// 4. ENG-1 comment cmt-1 ("first", actor bot, self=true)
	// 5. ENG-1 comment cmt-2 ("second", actor sam, self=false)
	// 6. ENG-2 created (actor alex)
	// 7. ENG-3 labeled (agent, actor alex) -- NO created event for ENG-3!
	if len(events) != 7 {
		t.Fatalf("got %d events, want 7: %+v", len(events), events)
	}
	wantTypes := []string{
		"linear.issue.labeled",
		"linear.issue.assigned",
		"linear.issue.closed",
		"linear.comment.created",
		"linear.comment.created",
		"linear.issue.created",
		"linear.issue.labeled",
	}
	for i, want := range wantTypes {
		if events[i].Type != want {
			t.Fatalf("event[%d].Type = %q, want %q", i, events[i].Type, want)
		}
	}
	if events[0].Data["label"] != "agent" || events[0].Actor.Name != "alex@example.org" {
		t.Fatalf("unexpected labeled event: %+v", events[0])
	}
	if events[3].Data["identifier"] != "ENG-1" || !events[3].Actor.Self {
		t.Fatalf("expected bot comment first with self=true and top-level identifier, got %+v", events[3])
	}
	commentBody, _ := events[3].Get("comment.body")
	if commentBody != "first" {
		t.Fatalf("expected comments sorted chronologically, first body=%v", commentBody)
	}
	if events[6].Data["identifier"] != "ENG-3" || events[6].Data["label"] != "agent" {
		t.Fatalf("unexpected entered-issue labeled event: %+v", events[6])
	}

	// Verify incremental filter wrapped base filter with updatedAt.gte.
	mu.Lock()
	if len(seenFilters) < 2 {
		t.Fatalf("expected >= 2 filters recorded, got %d", len(seenFilters))
	}
	if _, ok := seenFilters[1]["and"]; !ok {
		t.Fatalf("expected incremental filter to wrap in 'and' with updatedAt, got %+v", seenFilters[1])
	}
	mu.Unlock()

	// Restart server on the same DB: re-polling Phase 2 must emit ZERO duplicates.
	srv.Close()
	srv2, err := Open(ctx, openOpts)
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()
	if err := srv2.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	msgsAfterRestart, err := srv2.db.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgsAfterRestart) != 7 {
		t.Fatalf("restart emitted duplicates: got %d total, want 7", len(msgsAfterRestart))
	}

	// Phase 3: re-labeling ENG-3 with a new history entry ID fires again.
	mu.Lock()
	phase = 3
	mu.Unlock()
	if err := srv2.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	msgsPhase3, err := srv2.db.Read(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgsPhase3) != 8 {
		t.Fatalf("re-labeling should emit 1 new event (total 8), got %d", len(msgsPhase3))
	}
}

func TestLinearPollPaginationAndErrors(t *testing.T) {
	ctx := context.Background()
	var mode string
	calls := 0
	fakeLinear := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch mode {
		case "gql-error":
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"errors": []map[string]any{{"message": "Invalid filter field"}},
			})
			return
		case "429":
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		case "401":
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req linearGQLRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		after, _ := req.Variables["after"].(string)
		if after == "" {
			json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"organization": map[string]any{"id": "org-1"},
					"issues": map[string]any{
						"nodes": []map[string]any{
							{"id": "p1", "identifier": "ENG-10", "title": "Page 1", "createdAt": "2026-12-10T09:00:00Z", "updatedAt": "2026-12-10T09:00:00Z"},
						},
						"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "cur-1"},
					},
				},
			})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"organization": map[string]any{"id": "org-1"},
				"issues": map[string]any{
					"nodes": []map[string]any{
						{"id": "p2", "identifier": "ENG-11", "title": "Page 2", "createdAt": "2026-12-10T09:01:00Z", "updatedAt": "2026-12-10T09:01:00Z"},
					},
					"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
				},
			},
		})
	}))
	defer fakeLinear.Close()

	srv, err := Open(ctx, Options{
		NoAuth:             true,
		DBPath:             ":memory:",
		LinearMode:         "poll",
		LinearAPIKey:       "lin_api_test",
		LinearBase:         fakeLinear.URL,
		LinearPollInterval: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Paginated baseline fetches 2 pages and saves both snapshots.
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 paginated calls, got %d", calls)
	}
	if _, ok, err := srv.db.getPollState(ctx, "linear_issue", "p2"); err != nil || !ok {
		t.Fatalf("expected second page issue snapshot to be stored, ok=%v err=%v", ok, err)
	}

	// GraphQL error surfaced cleanly.
	mode = "gql-error"
	if err := srv.PollOnce(ctx); err == nil || !strings.Contains(err.Error(), "Invalid filter field") {
		t.Fatalf("expected GraphQL error, got %v", err)
	}

	// 401 error surfaced cleanly.
	mode = "401"
	if err := srv.PollOnce(ctx); err == nil || !strings.Contains(err.Error(), "LINEAR_API_KEY") {
		t.Fatalf("expected 401 LINEAR_API_KEY hint, got %v", err)
	}

	// 429 records rate limit and skips next call.
	mode = "429"
	before429 := calls
	if err := srv.PollOnce(ctx); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("expected 429 error, got %v", err)
	}
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatalf("expected skipped poll during rate-limit window, got %v", err)
	}
	if calls != before429+1 {
		t.Fatalf("expected no HTTP request during rate-limit window, calls=%d", calls-before429)
	}
}

func TestOpenLocalLinearOnlyAndMultiPollerStatus(t *testing.T) {
	ctx := context.Background()
	var linFail bool
	fakeLinear := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if linFail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"organization": map[string]any{"id": "org-1"},
				"issues":       map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false}},
			},
		})
	}))
	defer fakeLinear.Close()

	fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/search/issues") {
			w.Write([]byte(`{"items":[]}`))
			return
		}
		w.Write([]byte(`[]`))
	}))
	defer fakeGH.Close()

	// 1. Linear-only OpenLocal (no GitHub token, explicit [github] mode = "webhook").
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "serve.toml")
	err := os.WriteFile(cfgPath, []byte(`
[github]
mode = "webhook"

[linear]
mode = "poll"
api_url = "`+fakeLinear.URL+`"
interval = "1s"
[linear.filter]
team = { key = { eq = "ENG" } }
`), 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("LINEAR_API_KEY", "lin_api_local")

	srv, err := OpenLocal(ctx, cfgPath, filepath.Join(dir, "server.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(srv.pollers) != 1 || srv.pollers[0].Name() != "linear" {
		t.Fatalf("expected only linear poller, got %d", len(srv.pollers))
	}
	srv.Close()

	// 2. Multi-poller status aggregation (GitHub ok + Linear fails -> error, then Linear recovers -> nil).
	srv2, err := Open(ctx, Options{
		NoAuth:             true,
		DBPath:             ":memory:",
		GitHubMode:         "poll",
		GitHubQueries:      []string{"repo:acme/web is:issue"},
		GitHubToken:        "gh_tok",
		GitHubBase:         fakeGH.URL,
		GitHubPollInterval: time.Second,
		LinearMode:         "poll",
		LinearAPIKey:       "lin_tok",
		LinearBase:         fakeLinear.URL,
		LinearPollInterval: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()

	var statuses []string
	srv2.OnPollStatus(func(err error) {
		if err != nil {
			statuses = append(statuses, err.Error())
		} else {
			statuses = append(statuses, "ok")
		}
	})
	linFail = true
	srv2.pollerNamed("github").Tick(ctx)
	srv2.pollerNamed("linear").Tick(ctx)
	linFail = false
	srv2.pollerNamed("linear").Tick(ctx)

	if len(statuses) != 3 || statuses[0] != "ok" || !strings.Contains(statuses[1], "500") || statuses[2] != "ok" {
		t.Fatalf("unexpected multi-poller statuses: %v", statuses)
	}
}

func TestLinearAPIKeyFile(t *testing.T) {
	ctx := context.Background()
	var gotAuth string
	fakeLinear := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"organization": map[string]any{"id": "org-1"},
				"issues":       map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false}},
			},
		})
	}))
	defer fakeLinear.Close()

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "linear-key")
	cfgPath := filepath.Join(dir, "serve.toml")
	if err := os.WriteFile(cfgPath, []byte(`
[github]
mode = "webhook"

[linear]
api_url = "`+fakeLinear.URL+`"
api_key_file = "`+keyPath+`"
interval = "1s"
`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("LINEAR_API_KEY", "")

	// Insecure permissions (0644) must be rejected.
	if err := os.WriteFile(keyPath, []byte("lin_api_from_file\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLocal(ctx, cfgPath, filepath.Join(dir, "server.db"), ""); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("expected 0600 permission error, got %v", err)
	}

	// Mode 0600 works without LINEAR_API_KEY env var (survives launchd/systemd).
	if err := os.Chmod(keyPath, 0600); err != nil {
		t.Fatal(err)
	}
	srv, err := OpenLocal(ctx, cfgPath, filepath.Join(dir, "server.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	if err := srv.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "lin_api_from_file" {
		t.Fatalf("expected key from file, got Authorization=%q", gotAuth)
	}
}
