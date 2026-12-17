package serve

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Aether-Runtime/wireway/event"
)

func signHMAC(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestInfoAuthAndPersistence(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "server.db")

	s1, err := Open(ctx, Options{DBPath: dbPath, PublicURL: "https://hooks.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	tok1, gh1, lin1 := s1.Token(), s1.GitHubSecret(), s1.LinearSecret()
	if tok1 == "" || gh1 == "" || lin1 == "" {
		t.Fatal("expected generated secrets")
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(ctx, Options{DBPath: dbPath, PublicURL: "https://hooks.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.Token() != tok1 || s2.GitHubSecret() != gh1 || s2.LinearSecret() != lin1 {
		t.Fatal("secrets did not persist across reopen")
	}

	ts := httptest.NewServer(s2.Handler())
	defer ts.Close()

	// GET /v1/info is public and never includes secrets.
	resp, err := http.Get(ts.URL + "/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var info map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info["mode"] != "self-hosted" || info["auth"] != "token" || info["public_url"] != "https://hooks.example.com" {
		t.Fatalf("unexpected info: %v", info)
	}
	if _, leaked := info["secret"]; leaked {
		t.Fatal("secret leaked in /v1/info")
	}

	// Authenticated endpoints reject missing/bad tokens.
	for _, path := range []string{"/v1/auth/check", "/v1/webhooks/github"} {
		r, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s without token: got %d want 401", path, r.StatusCode)
		}
	}

	// Valid bearer token unlocks /v1/auth/check and /v1/webhooks/github.
	req, _ := http.NewRequest("GET", ts.URL+"/v1/webhooks/github", nil)
	req.Header.Set("Authorization", "Bearer "+tok1)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("webhooks/github status: %d", r.StatusCode)
	}
	var wh struct {
		URL    string   `json:"url"`
		Secret string   `json:"secret"`
		Events []string `json:"events"`
	}
	if err := json.NewDecoder(r.Body).Decode(&wh); err != nil {
		t.Fatal(err)
	}
	if wh.URL != "https://hooks.example.com/webhooks/github" || wh.Secret != gh1 || len(wh.Events) != 5 {
		t.Fatalf("unexpected webhook info: %+v", wh)
	}
}

func TestNoAuthMode(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DBPath: ":memory:", NoAuth: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var info map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info["auth"] != "none" {
		t.Fatalf("expected auth=none, got %v", info)
	}

	checkResp, err := http.Get(ts.URL + "/v1/auth/check")
	if err != nil {
		t.Fatal(err)
	}
	checkResp.Body.Close()
	if checkResp.StatusCode != http.StatusOK {
		t.Fatalf("auth/check got %d want 200", checkResp.StatusCode)
	}
}

func TestNoAuthRestrictions(t *testing.T) {
	ctx := context.Background()
	rejected := []Options{
		{DBPath: ":memory:", NoAuth: true, PublicURL: "https://hooks.example.com"},
		{DBPath: ":memory:", NoAuth: true, Listen: ":8090"},
		{DBPath: ":memory:", NoAuth: true, Listen: "0.0.0.0:8090"},
		{DBPath: ":memory:", NoAuth: true, Listen: "[::]:8090"},
		{DBPath: ":memory:", NoAuth: true, Listen: "192.168.1.20:8090"},
		{DBPath: ":memory:", NoAuth: true, Listen: "hooks.example.com:8090"},
	}
	for _, opts := range rejected {
		s, err := Open(ctx, opts)
		if err == nil {
			s.Close()
			t.Fatalf("expected --no-auth refusal for %+v", opts)
		}
	}

	allowed := []string{
		"",
		"127.0.0.1:8090",
		"[::1]:8090",
		"localhost:8090",
		"100.64.0.1:8090",
		"100.127.255.254:8090",
		"[fd7a:115c:a1e0::1]:8090",
	}
	for _, listen := range allowed {
		s, err := Open(ctx, Options{DBPath: ":memory:", NoAuth: true, Listen: listen})
		if err != nil {
			t.Fatalf("expected --no-auth allowed for %q, got %v", listen, err)
		}
		s.Close()
	}
}

func TestPublicURLRequiredOffLoopback(t *testing.T) {
	ctx := context.Background()
	for _, listen := range []string{":8090", "0.0.0.0:8090", "[::]:8090", "192.168.1.5:8090", "100.64.0.1:8090"} {
		if s, err := Open(ctx, Options{DBPath: ":memory:", Listen: listen}); err == nil {
			s.Close()
			t.Fatalf("expected --public-url requirement for %q", listen)
		}
		s, err := Open(ctx, Options{DBPath: ":memory:", Listen: listen, PublicURL: "https://hooks.example.com"})
		if err != nil {
			t.Fatalf("expected %q with --public-url to succeed, got %v", listen, err)
		}
		s.Close()
	}
	for _, listen := range []string{"", "127.0.0.1:8090", "[::1]:8090", "localhost:8090"} {
		s, err := Open(ctx, Options{DBPath: ":memory:", Listen: listen})
		if err != nil {
			t.Fatalf("expected loopback %q without --public-url to succeed, got %v", listen, err)
		}
		s.Close()
	}
}

func TestBannerSecretsAndReadCredentials(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "server.db")

	if _, err := ReadCredentials(ctx, Options{DBPath: dbPath}); err == nil {
		t.Fatal("expected error when server.db does not exist")
	}

	s1, err := Open(ctx, Options{DBPath: dbPath, PublicURL: "https://hooks.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !s1.generated {
		t.Fatal("expected generated=true on first open")
	}

	// Non-TTY on first generation must NOT print secrets.
	var nonTTY bytes.Buffer
	s1.writeBanner(&nonTTY, "127.0.0.1:8090", "https://hooks.example.com", "", "", false)
	out := nonTTY.String()
	if strings.Contains(out, s1.Token()) || strings.Contains(out, s1.GitHubSecret()) || strings.Contains(out, s1.LinearSecret()) {
		t.Fatalf("secrets leaked to non-TTY output:\n%s", out)
	}
	if !strings.Contains(out, "wireway serve credentials") {
		t.Fatalf("missing credentials hint:\n%s", out)
	}

	// Interactive TTY on first generation prints secrets.
	var tty bytes.Buffer
	s1.writeBanner(&tty, "127.0.0.1:8090", "https://hooks.example.com", "", "", true)
	out = tty.String()
	if !strings.Contains(out, s1.Token()) || !strings.Contains(out, s1.GitHubSecret()) || !strings.Contains(out, s1.LinearSecret()) {
		t.Fatalf("expected secrets on first interactive start:\n%s", out)
	}
	tok, gh, lin := s1.Token(), s1.GitHubSecret(), s1.LinearSecret()
	s1.Close()

	// Reopening existing DB must NOT print secrets even on an interactive TTY.
	s2, err := Open(ctx, Options{DBPath: dbPath, PublicURL: "https://hooks.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.generated {
		t.Fatal("expected generated=false on reopen")
	}
	var restartTTY bytes.Buffer
	s2.writeBanner(&restartTTY, "127.0.0.1:8090", "https://hooks.example.com", "", "", true)
	out = restartTTY.String()
	if strings.Contains(out, tok) || strings.Contains(out, gh) || strings.Contains(out, lin) {
		t.Fatalf("secrets leaked on restart:\n%s", out)
	}
	if !strings.Contains(out, "wireway serve credentials") {
		t.Fatalf("missing credentials hint on restart:\n%s", out)
	}

	// ReadCredentials returns the stored secrets cleanly.
	creds, err := ReadCredentials(ctx, Options{DBPath: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if creds.Token != tok || creds.GitHubSecret != gh || creds.LinearSecret != lin {
		t.Fatalf("unexpected credentials: %+v", creds)
	}
}

func TestPlainGitHubWebhooksAndForkFix(t *testing.T) {
	ctx := context.Background()

	// 1. Without GITHUB_TOKEN: plain repo webhooks (no installation.id) work and
	//    pull_request_review / issue_comment degrade gracefully.
	s, err := Open(ctx, Options{DBPath: ":memory:", NoAuth: true, GitHubSecret: "ghsec", GitHubBot: "mybot[bot]"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	postGH := func(kind, deliveryID string, payload string, want int) {
		t.Helper()
		body := []byte(payload)
		req, _ := http.NewRequest("POST", ts.URL+"/webhooks/github", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Event", kind)
		req.Header.Set("X-GitHub-Delivery", deliveryID)
		req.Header.Set("X-Hub-Signature-256", "sha256="+signHMAC("ghsec", body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s got %d want %d", kind, resp.StatusCode, want)
		}
	}

	// Internal PR on a forked base repository (fork=true on both base and head, same id & full_name).
	postGH("pull_request", "d1", `{
		"action": "opened",
		"sender": {"login": "alex"},
		"repository": {"id": 99, "full_name": "acme/forked-oss", "fork": true},
		"pull_request": {
			"number": 12,
			"title": "Internal change",
			"head": {"ref": "fix", "sha": "aaa", "repo": {"id": 99, "full_name": "acme/forked-oss", "fork": true}},
			"base": {"ref": "main"}
		}
	}`, http.StatusAccepted)
	// Duplicate delivery ID must be deduplicated.
	postGH("pull_request", "d1", `{"action":"opened","repository":{"id":99,"full_name":"acme/forked-oss"},"pull_request":{"number":12}}`, http.StatusAccepted)

	// Review without GITHUB_TOKEN -> degrades cleanly to empty comments array.
	postGH("pull_request_review", "d2", `{
		"action": "submitted",
		"sender": {"login": "alex"},
		"repository": {"id": 99, "full_name": "acme/forked-oss"},
		"pull_request": {"number": 12, "head": {"ref": "fix", "sha": "aaa", "repo": {"id": 99, "full_name": "acme/forked-oss"}}},
		"review": {"id": 5, "state": "approved", "body": "lgtm", "user": {"login": "alex"}}
	}`, http.StatusAccepted)

	// PR comment without GITHUB_TOKEN -> degrades cleanly using issue payload fields.
	postGH("issue_comment", "d3", `{
		"action": "created",
		"sender": {"login": "mybot[bot]"},
		"repository": {"id": 99, "full_name": "acme/forked-oss"},
		"issue": {"number": 12, "title": "Internal change", "pull_request": {}},
		"comment": {"body": "done", "user": {"login": "mybot[bot]"}}
	}`, http.StatusAccepted)

	// Check suite conclusions startup_failure and timed_out also emit github.check.failed.
	postGH("check_suite", "d4", `{
		"action": "completed",
		"sender": {"login": "alex"},
		"repository": {"id": 99, "full_name": "acme/forked-oss"},
		"check_suite": {"conclusion": "startup_failure", "head_branch": "fix", "head_sha": "aaa", "app": {"name": "GitHub Actions"}, "pull_requests": [{"number": 12}]}
	}`, http.StatusAccepted)
	postGH("check_suite", "d5", `{
		"action": "completed",
		"sender": {"login": "alex"},
		"repository": {"id": 99, "full_name": "acme/forked-oss"},
		"check_suite": {"conclusion": "timed_out", "head_branch": "fix", "head_sha": "aaa", "app": {"name": "GitHub Actions"}, "pull_requests": [{"number": 12}]}
	}`, http.StatusAccepted)

	// Issue comment on a regular (non-PR) issue emits github.issue.comment.
	postGH("issue_comment", "d6", `{
		"action": "created",
		"sender": {"login": "alex"},
		"repository": {"id": 99, "full_name": "acme/forked-oss"},
		"issue": {"number": 42, "title": "Need backoff", "body": "Please add backoff", "user": {"login": "sam"}},
		"comment": {"body": "@claude thoughts?", "user": {"login": "alex"}}
	}`, http.StatusAccepted)

	msgs, err := s.db.Read(ctx, 0)
	if err != nil || len(msgs) != 6 {
		t.Fatalf("got %d messages (err=%v), want 6", len(msgs), err)
	}
	var e1, e2, e3, e4, e5, e6 event.Event
	_ = event.DecodeJSON(msgs[0].Event, &e1)
	_ = event.DecodeJSON(msgs[1].Event, &e2)
	_ = event.DecodeJSON(msgs[2].Event, &e3)
	_ = event.DecodeJSON(msgs[3].Event, &e4)
	_ = event.DecodeJSON(msgs[4].Event, &e5)
	_ = event.DecodeJSON(msgs[5].Event, &e6)
	if e4.Type != "github.check.failed" || e5.Type != "github.check.failed" {
		t.Fatalf("expected startup_failure and timed_out to emit github.check.failed, got %s and %s", e4.Type, e5.Type)
	}
	if e6.Type != "github.issue.comment" || e6.Subject != "github:acme/forked-oss#42" {
		t.Fatalf("expected github.issue.comment, got %+v", e6)
	}
	if commentData, _ := e6.Data["comment"].(event.Data); commentData["body"] != "@claude thoughts?" || commentData["author"] != "alex" {
		t.Fatalf("unexpected issue comment data: %+v", e6.Data)
	}

	if e1.Type != "github.pull_request.opened" || e1.Data["head"].(event.Data)["fork"] != false || e1.Data["branch"] != "fix" {
		t.Fatalf("expected internal PR on forked repo to have head.fork=false and branch=fix, got %+v", e1.Data)
	}
	if e2.Type != "github.pull_request.review" || e2.Data["branch"] != "fix" {
		t.Fatalf("unexpected e2: %+v", e2)
	}
	if comments := e2.Data["review"].(event.Data)["comments"].([]any); len(comments) != 0 {
		t.Fatalf("expected empty comments fallback, got %v", comments)
	}
	if e3.Type != "github.pull_request.comment" || !e3.Actor.Self {
		t.Fatalf("unexpected e3: %+v", e3)
	}

	// 2. With GITHUB_TOKEN: fetches inline review comments via Bearer token.
	fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pat-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/repos/acme/web/pulls/7/reviews/9/comments" {
			if r.Header.Get("Accept") != "application/vnd.github+json" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			json.NewEncoder(w).Encode([]map[string]any{
				{"path": "a.go", "original_line": 42, "body": "nit"},
				{"path": "b.go", "position": 3, "original_position": 6, "body": "fallback"},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer fakeGH.Close()

	sEnrich, err := Open(ctx, Options{
		DBPath:       ":memory:",
		NoAuth:       true,
		GitHubSecret: "ghsec",
		GitHubToken:  "pat-123",
		GitHubBase:   fakeGH.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sEnrich.Close()
	tsEnrich := httptest.NewServer(sEnrich.Handler())
	defer tsEnrich.Close()

	body := []byte(`{"action":"submitted","repository":{"id":1,"full_name":"acme/web"},"pull_request":{"number":7,"head":{"repo":{"id":1}}},"review":{"id":9,"state":"commented"}}`)
	req, _ := http.NewRequest("POST", tsEnrich.URL+"/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "pull_request_review")
	req.Header.Set("X-GitHub-Delivery", "d-enriched")
	req.Header.Set("X-Hub-Signature-256", "sha256="+signHMAC("ghsec", body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("enriched review failed: %v %v", resp, err)
	}
	resp.Body.Close()

	enriched, err := sEnrich.db.Read(ctx, 0)
	if err != nil || len(enriched) != 1 {
		t.Fatalf("expected 1 enriched event, got %d %v", len(enriched), err)
	}
	var ev event.Event
	_ = event.DecodeJSON(enriched[0].Event, &ev)
	comments := ev.Data["review"].(event.Data)["comments"].([]any)
	if len(comments) != 2 || comments[0].(event.Data)["body"] != "nit" || comments[0].(event.Data)["line"] != json.Number("42") || comments[1].(event.Data)["line"] != json.Number("3") {
		t.Fatalf("unexpected enriched comments: %v", comments)
	}
}

func TestStreamInstantDeliveryAndGap(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	s, err := Open(ctx, Options{DBPath: ":memory:", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// Create generic hook.
	req, _ := http.NewRequest("POST", ts.URL+"/v1/hooks", strings.NewReader(`{"name":"deploy"}`))
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("create hook: %v %v", resp, err)
	}
	var hookResp struct{ URL string }
	json.NewDecoder(resp.Body).Decode(&hookResp)
	resp.Body.Close()

	// Connect WebSocket stream.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/stream?after=0"
	ws, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer tok"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()

	// Deliver webhook while stream is open -> must arrive immediately via pub/sub.
	start := time.Now()
	postResp, err := http.Post(hookResp.URL, "application/json", strings.NewReader(`{"ticket":9007199254740993}`))
	if err != nil || postResp.StatusCode != http.StatusAccepted {
		t.Fatalf("post hook: %v %v", postResp, err)
	}
	postResp.Body.Close()

	var msg event.Message
	if err := wsjson.Read(ctx, ws, &msg); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("stream delivery was too slow (%v); pub/sub notify broken", time.Since(start))
	}
	var ev event.Event
	if err := event.DecodeJSON(msg.Event, &ev); err != nil {
		t.Fatal(err)
	}
	if msg.Seq != 1 || ev.Type != "webhook.deploy" || ev.Data["body"].(event.Data)["ticket"] != json.Number("9007199254740993") {
		t.Fatalf("unexpected streamed event: seq=%d ev=%+v", msg.Seq, ev)
	}

	// Expire log entry -> reconnect with after=0 must get gap=true.
	old := time.Now().Add(-31 * 24 * time.Hour).UnixNano()
	if _, err := s.db.sql.ExecContext(ctx, `UPDATE log SET received=?`, old); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Expire(ctx); err != nil {
		t.Fatal(err)
	}
	ws2, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer tok"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws2.CloseNow()
	var gap event.Message
	if err := wsjson.Read(ctx, ws2, &gap); err != nil {
		t.Fatal(err)
	}
	if !gap.Gap {
		t.Fatalf("expected gap frame, got %+v", gap)
	}
}
