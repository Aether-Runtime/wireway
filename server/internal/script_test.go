package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/jackc/pgx/v5"
	"github.com/rogpeppe/go-internal/testscript"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/server/internal/auth"
	"github.com/Aether-Runtime/wireway/server/internal/db"
	"github.com/Aether-Runtime/wireway/server/internal/source/github"
)

func testDB(raw string) (*db.DB, func(), error) {
	ctx := context.Background()
	u, err := url.Parse(raw)
	if err != nil {
		return nil, nil, err
	}
	admin, err := pgx.Connect(ctx, raw)
	if err != nil {
		return nil, nil, err
	}
	name := pgx.Identifier{"test_" + strings.ToLower(db.Secret())}.Sanitize()
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		admin.Close(ctx)
		return nil, nil, err
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	dropSchema := func() {
		admin.Exec(ctx, "DROP SCHEMA "+name+" CASCADE")
		admin.Close(ctx)
	}
	pool, err := db.Open(ctx, u.String())
	if err != nil {
		dropSchema()
		return nil, nil, err
	}
	cleanup := func() {
		pool.Close()
		dropSchema()
	}
	_, err = pool.Exec(ctx, `INSERT INTO accounts(id) VALUES('a'),('b'),('c');
 INSERT INTO links VALUES ('a','github','42','alex'),('b','github','42','bob'),('a','linear','w','alex');`)
	if err == nil {
		_, err = pool.Exec(ctx, "INSERT INTO tokens VALUES($1,'a')", db.Hash("local"))
	}
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return pool, cleanup, nil
}

func TestScript(t *testing.T) {
	raw := os.Getenv("WIREWAY_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set WIREWAY_TEST_DATABASE_URL for PostgreSQL integration tests")
	}
	bin := t.TempDir()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", bin+"/wireway", "./cmd/wireway")
	cmd.Dir = root
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s", b)
	}
	testscript.Run(t, testscript.Params{
		Dir: "testdata/script",
		Setup: func(env *testscript.Env) error {
			return setupServer(env, raw, root, bin)
		},
		Cmds: map[string]func(*testscript.TestScript, bool, []string){
			"send":   sendDelivery,
			"expire": expireLog,
			"count":  checkCounts,
			"stream": checkStream,
		},
	})
}

func setupServer(env *testscript.Env, raw, root, bin string) error {
	d, clean, err := testDB(raw)
	if err != nil {
		return err
	}
	env.Defer(clean)
	env.Values["db"] = d
	api := httptest.NewServer(http.HandlerFunc(reviewComments))
	env.Defer(api.Close)

	ts := httptest.NewUnstartedServer(nil)
	s := Server{
		Service: auth.Service{
			DB:     d,
			Config: auth.Config{URL: "http://" + ts.Listener.Addr().String()},
		},
		GitHubSource: github.API{Base: api.URL, Client: api.Client(), Bot: "app[bot]"},
		GitHubSecret: "secret",
		LinearSecret: "secret",
	}
	ts.Config.Handler = s.Handler()
	ts.Start()
	env.Defer(ts.Close)
	env.Setenv("URL", ts.URL)
	env.Setenv("GORACE", os.Getenv("GORACE"))
	env.Setenv("ROOT", root)
	env.Setenv("HARNESS", root+"/cmd/wireway/testdata/harness.py")
	env.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return nil
}

func reviewComments(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.URL.Path, "/reviews/5/comments") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var comments []event.Data
	for i := range 10 {
		comments = append(comments, event.Data{"path": "main.go", "line": i + 1, "body": "fix"})
	}
	json.NewEncoder(w).Encode(comments)
}

func sendDelivery(ts *testscript.TestScript, neg bool, args []string) {
	typ, id, action := args[0], args[1], args[2]
	b := []byte(fmt.Sprintf(`{
        "action": "%s",
        "sender": {"login": "alex"},
        "installation": {"id": 42},
        "repository": {"id": 1, "full_name": "acme/web"},
        "pull_request": {
            "number": 130,
            "merged": true,
            "head": {"ref": "feat", "repo": {"id": 1}}
        },
        "review": {"id": 5, "state": "approved", "user": {"login": "alex"}}
    }`, action))
	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write(b)
	req, err := http.NewRequest("POST", ts.Getenv("URL")+"/webhooks/github", bytes.NewReader(b))
	ts.Check(err)
	req.Header.Set("X-GitHub-Event", typ)
	req.Header.Set("X-GitHub-Delivery", id)
	expected := http.StatusAccepted
	if !neg {
		req.Header.Set("X-Hub-Signature-256", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
	} else {
		expected = http.StatusUnauthorized
		req.Header.Set("X-Hub-Signature-256", "sha256=ffff")
	}
	resp, err := http.DefaultClient.Do(req)
	ts.Check(err)
	defer resp.Body.Close()
	if resp.StatusCode != expected {
		ts.Fatalf("unexpected status %s", resp.Status)
	}
}

func expireLog(ts *testscript.TestScript, _ bool, _ []string) {
	ctx := context.Background()
	d := ts.Value("db").(*db.DB)
	_, err := d.Exec(ctx, "UPDATE log SET received=now()-interval '31 days'")
	ts.Check(err)
	ts.Check(d.Expire(ctx))
}

func checkCounts(ts *testscript.TestScript, _ bool, args []string) {
	ctx := context.Background()
	d := ts.Value("db").(*db.DB)
	for _, id := range []string{"a", "b", "c"} {
		var n int
		ts.Check(d.QueryRow(ctx, "SELECT count(*) FROM log WHERE account=$1", id).Scan(&n))
		want := args[0]
		if id == "c" {
			want = "0"
		}
		if strconv.Itoa(n) != want {
			ts.Fatalf("account %s got %d want %s", id, n, want)
		}
	}
}

func checkStream(ts *testscript.TestScript, _ bool, args []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(ts.Getenv("URL"), "http") + "/v1/stream?after=" + args[0]
	options := &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local"}}}
	ws, _, err := websocket.Dial(ctx, url, options)
	ts.Check(err)
	defer ws.CloseNow()
	for _, want := range args[1:] {
		var m event.Message
		ts.Check(wsjson.Read(ctx, ws, &m))
		if want == "gap" && m.Gap {
			continue
		}
		var e event.Event
		ts.Check(json.Unmarshal(m.Event, &e))
		if fmt.Sprintf("%d:%s", m.Seq, e.Type) != want {
			ts.Fatalf("got %d %s want %s", m.Seq, e.Type, want)
		}
		if e.Type == "github.pull_request.review" && len(e.Data["review"].(event.Data)["comments"].([]any)) != 10 {
			ts.Fatalf("missing inline comments")
		}
	}
}

func TestDenied(t *testing.T) {
	req := httptest.NewRequest("POST", "/webhooks/github", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	Server{}.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatal(w.Code)
	}
}
