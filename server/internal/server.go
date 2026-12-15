package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/server/internal/auth"
	"github.com/Aether-Runtime/wireway/server/internal/db"
	"github.com/Aether-Runtime/wireway/server/internal/source/github"
	"github.com/Aether-Runtime/wireway/server/internal/source/linear"
	"github.com/Aether-Runtime/wireway/server/internal/source/webhook"
	"github.com/Aether-Runtime/wireway/server/internal/stream"
)

type Server struct {
	auth.Service
	GitHubSource github.API
	GitHubSecret string
	LinearSecret string
	LinearApp    string
}

func (s Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.Routes(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if s.DB.Ping(r.Context()) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("POST /webhooks/github", s.ingest(s.githubDelivery))
	mux.HandleFunc("POST /webhooks/linear", s.ingest(s.linearDelivery))
	mux.HandleFunc("POST /hooks/{hook}/{secret}", s.ingest(s.genericDelivery))
	mux.HandleFunc("POST /v1/hooks", s.create)
	mux.HandleFunc("POST /v1/token/github", s.token)
	mux.HandleFunc("GET /v1/stream", func(w http.ResponseWriter, r *http.Request) {
		id := s.Account(r)
		if id == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		stream.Serve(s.DB, id, w, r)
	})
	return http.MaxBytesHandler(mux, 25<<20)
}

type delivery struct {
	source string
	scope  string
	id     string
	events []event.Event
}

type normalize func(*http.Request, []byte) (delivery, int)

func (s Server) ingest(decode normalize) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		batch, status := decode(r, body)
		if status != http.StatusAccepted {
			w.WriteHeader(status)
			return
		}
		if len(batch.events) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if batch.scope == "" || batch.id == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := s.DB.Append(r.Context(), batch.source, batch.scope, batch.id, batch.events); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}
}

func (s Server) githubDelivery(r *http.Request, body []byte) (delivery, int) {
	signature, ok := strings.CutPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256=")
	if !ok || !webhook.Verify(s.GitHubSecret, signature, body) {
		return delivery{}, http.StatusUnauthorized
	}
	kind := r.Header.Get("X-GitHub-Event")
	scope, events, err := s.GitHubSource.Normalize(r.Context(), kind, body)
	if err != nil {
		return delivery{}, http.StatusBadGateway
	}
	return delivery{source: "github", scope: scope, id: r.Header.Get("X-GitHub-Delivery"), events: events}, http.StatusAccepted
}

func (s Server) linearDelivery(r *http.Request, body []byte) (delivery, int) {
	signature := r.Header.Get("Linear-Signature")
	if !webhook.Verify(s.LinearSecret, signature, body) {
		return delivery{}, http.StatusUnauthorized
	}
	scope, events, err := linear.Normalize(body, s.LinearApp)
	if err != nil {
		return delivery{}, http.StatusBadGateway
	}
	return delivery{source: "linear", scope: scope, id: r.Header.Get("Linear-Delivery"), events: events}, http.StatusAccepted
}

func (s Server) genericDelivery(r *http.Request, body []byte) (delivery, int) {
	scope := r.PathValue("hook")
	name, authorized := s.DB.HookName(r.Context(), scope, r.PathValue("secret"))
	if !authorized {
		return delivery{}, http.StatusUnauthorized
	}
	id := r.Header.Get("Idempotency-Key")
	if id == "" {
		id = db.Secret()
	}
	return delivery{
		source: "webhook", scope: scope, id: id,
		events: []event.Event{webhook.Normalize(name, r.Header, body)},
	}, http.StatusAccepted
}

var hookName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func (s Server) create(w http.ResponseWriter, r *http.Request) {
	id := s.Account(r)
	if id == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var in struct{ Name string }
	if json.NewDecoder(r.Body).Decode(&in) != nil || !hookName.MatchString(in.Name) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	hook, secret, err := s.DB.CreateHook(r.Context(), id, in.Name)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]string{"url": s.URL + "/hooks/" + hook + "/" + secret})
}

func (s Server) token(w http.ResponseWriter, r *http.Request) {
	id := s.Account(r)
	if id == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var in struct{ Repo string }
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.Repo != "" && !github.ValidRepo(in.Repo) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	installations, err := s.DB.Installations(ctx, id)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	for _, scope := range installations {
		token, err := s.GitHubSource.Token(ctx, scope, in.Repo)
		if err != nil {
			continue
		}
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]string{"token": token})
		return
	}
	w.WriteHeader(http.StatusForbidden)
}
