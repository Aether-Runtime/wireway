package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/Aether-Runtime/wireway/server/internal/auth"
	"github.com/Aether-Runtime/wireway/server/internal/source/github"
)

func TestDeviceFlow(t *testing.T) {
	raw := os.Getenv("WIREWAY_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set WIREWAY_TEST_DATABASE_URL for PostgreSQL integration tests")
	}
	d, cleanup, err := testDB(raw)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	srv := httptest.NewUnstartedServer(nil)
	base := "http://" + srv.Listener.Addr().String()
	provider := oauthProvider(base)
	defer provider.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	private := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	oauth := oauth2.Config{
		ClientID:     "client",
		ClientSecret: "secret",
		Endpoint: oauth2.Endpoint{
			AuthURL:   provider.URL + "/authorize",
			TokenURL:  provider.URL + "/exchange",
			AuthStyle: oauth2.AuthStyleInParams,
		},
	}
	config := auth.Config{
		URL: base, GitHub: oauth, Linear: oauth,
		GitHubAPI:  provider.URL,
		InstallURL: provider.URL + "/install",
		LinearAPI:  provider.URL + "/graphql",
	}
	s := Server{
		Service:      auth.Service{DB: d, Config: config},
		GitHubSource: github.API{Base: provider.URL, AppID: 10, Key: private},
	}
	srv.Config.Handler = s.Handler()
	srv.Start()
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}
	token := ""
	post := func(path string, data map[string]string, want int) map[string]string {
		t.Helper()
		b, _ := json.Marshal(data)
		req, _ := http.NewRequest("POST", base+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s got %d want %d", path, resp.StatusCode, want)
		}
		result := map[string]string{}
		if want == http.StatusOK {
			if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	post("/v1/device", map[string]string{"action": "github"}, http.StatusUnauthorized)
	for _, action := range []string{"login", "github", "linear"} {
		challenge := post("/v1/device", map[string]string{"action": action}, http.StatusOK)
		poll := map[string]string{"device_code": challenge["device_code"]}
		if post("/v1/device/poll", poll, http.StatusOK)["status"] != "pending" {
			t.Fatal("premature authorization")
		}
		resp, err := browser.PostForm(base+"/activate", url.Values{"code": {challenge["user_code"]}})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !strings.Contains(string(body), "Authorized") {
			t.Fatalf("%s: %s %s", action, resp.Status, body)
		}
		res := post("/v1/device/poll", poll, http.StatusOK)
		post("/v1/device/poll", poll, http.StatusUnauthorized)
		if action == "login" {
			token = res["token"]
			if d.Account(context.Background(), token) != "github:32" {
				t.Fatal("login")
			}
		}
		if res["identity"] == "" {
			t.Fatal("missing identity")
		}
	}
	if post("/v1/token/github", map[string]string{"repo": "acme/web"}, http.StatusOK)["token"] != "installation-token" {
		t.Fatal("wrong token")
	}
	post("/v1/token/github", map[string]string{"repo": "other/web"}, http.StatusForbidden)
}

func oauthProvider(base string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/install":
			http.Redirect(w, r, base+"/auth/install?installation_id=42&state="+r.URL.Query().Get("state"), http.StatusFound)
		case "/authorize":
			http.Redirect(w, r, base+"/auth/callback?code=local&state="+r.URL.Query().Get("state"), http.StatusFound)
		case "/exchange":
			if r.FormValue("code") != "local" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"access_token":"provider-token","token_type":"Bearer"}`)
		case "/user":
			if r.Header.Get("Authorization") != "Bearer provider-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"id":32,"login":"alex"}`)
		case "/user/installations":
			fmt.Fprint(w, `{"installations":[{"id":42,"account":{"id":32,"type":"User"}}]}`)
		case "/graphql":
			fmt.Fprint(w, `{"data":{"viewer":{"email":"alex@example.org","admin":true,"organization":{"id":"w"}}}}`)
		case "/repos/acme/web/installation":
			fmt.Fprint(w, `{"id":42}`)
		case "/app/installations/42/access_tokens":
			var input struct{ Repositories []string }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !slices.Equal(input.Repositories, []string{"web"}) || r.Header.Get("Authorization") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"token":"installation-token","expires_at":"2030-01-01T00:00:00Z"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}
