package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/Aether-Runtime/wireway/server/internal/db"
)

type Config struct {
	URL, Slug, GitHubAPI, LinearAPI, InstallURL string
	GitHub, Linear                              oauth2.Config
}

type Service struct {
	DB *db.DB
	Config
}

func (s Service) Account(r *http.Request) string {
	v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return s.DB.Account(r.Context(), v)
}

func (s Service) Routes(m *http.ServeMux) {
	m.HandleFunc("POST /v1/device", s.start)
	m.HandleFunc("POST /v1/device/poll", s.poll)
	m.HandleFunc("GET /activate", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'")
		fmt.Fprint(w, `<!doctype html>
<title>Wireway sign-in</title>
<h1>Sign in to Wireway</h1>
<p>Only enter a code from your own terminal.</p>
<form method="post">
    <label>Device code <input name="code" required autofocus></label>
    <button>Continue</button>
</form>`)
	})
	m.HandleFunc("POST /activate", s.activate)
	m.HandleFunc("GET /auth/install", s.installed)
	m.HandleFunc("GET /auth/callback", s.callback)
}

func respond(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(data)
}

func deny(w http.ResponseWriter) {
	http.Error(w, "invalid or expired authorization", http.StatusUnauthorized)
}

func (s Service) start(w http.ResponseWriter, r *http.Request) {
	var in struct{ Action string }
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		deny(w)
		return
	}
	account := ""
	switch in.Action {
	case "login":
	case "github", "linear":
		account = s.Account(r)
		if account == "" {
			deny(w)
			return
		}
	default:
		deny(w)
		return
	}
	conf := s.oauth(in.Action)
	if conf.ClientID == "" || conf.ClientSecret == "" {
		http.Error(w, "provider unavailable", http.StatusServiceUnavailable)
		return
	}
	secret := db.Secret()
	code := strings.ToUpper(db.Secret()[:10])
	err := s.DB.StartDevice(r.Context(), secret, code, in.Action, account)
	if err != nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	respond(w, map[string]string{"device_code": secret, "user_code": code, "verification_uri": s.URL + "/activate"})
}

func (s Service) poll(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"device_code"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.Code == "" {
		deny(w)
		return
	}
	auth, err := s.DB.RedeemDevice(r.Context(), in.Code)
	if err != nil {
		deny(w)
		return
	}
	respond(w, auth)
}

func (s Service) oauth(action string) oauth2.Config {
	conf := s.GitHub
	if action == "linear" {
		conf = s.Linear
	}
	conf.RedirectURL = s.URL + "/auth/callback"
	return conf
}

func (s Service) activate(w http.ResponseWriter, r *http.Request) {
	state := db.Secret() + db.Secret()
	code := strings.ToUpper(strings.TrimSpace(r.FormValue("code")))
	action, err := s.DB.ActivateDevice(r.Context(), code, state)
	if err != nil {
		deny(w)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "wireway-state",
		Value:    state,
		Path:     "/auth",
		HttpOnly: true,
		Secure:   strings.HasPrefix(s.URL, "https:"),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600,
	})
	conf := s.oauth(action)
	dest := conf.AuthCodeURL(state)
	if action == "github" {
		dest = s.InstallURL
		if dest == "" {
			dest = "https://github.com/apps/" + url.PathEscape(s.Slug) + "/installations/new"
		}
		dest += "?state=" + url.QueryEscape(state)
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func checkState(r *http.Request) string {
	cookie, err := r.Cookie("wireway-state")
	state := r.URL.Query().Get("state")
	if err != nil || state == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 {
		return ""
	}
	return state
}

func (s Service) installed(w http.ResponseWriter, r *http.Request) {
	state := checkState(r)
	inst := r.URL.Query().Get("installation_id")
	if state == "" || inst == "" {
		deny(w)
		return
	}
	if !s.DB.SetInstallation(r.Context(), state, inst) {
		deny(w)
		return
	}
	conf := s.oauth("github")
	http.Redirect(w, r, conf.AuthCodeURL(state), http.StatusSeeOther)
}

func read(ctx context.Context, c *http.Client, method, endpoint, body string, v any) bool {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, strings.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == 200 && json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(v) == nil
}

func (s Service) callback(w http.ResponseWriter, r *http.Request) {
	state := checkState(r)
	if state == "" {
		deny(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	device, err := s.DB.PendingDevice(ctx, state)
	if err != nil {
		deny(w)
		return
	}
	conf := s.oauth(device.Action)
	token, err := conf.Exchange(ctx, r.URL.Query().Get("code"))
	if err != nil {
		deny(w)
		return
	}
	if !s.verifyProvider(ctx, conf.Client(ctx, token), &device) {
		deny(w)
		return
	}
	if err := s.DB.ApproveDevice(ctx, state, device); err != nil {
		deny(w)
		return
	}
	fmt.Fprintln(w, "Authorized. Return to your terminal.")
}
