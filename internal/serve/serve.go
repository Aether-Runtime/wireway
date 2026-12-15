// Package serve implements the single-tenant self-hosted Wireway event server.
package serve

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Aether-Runtime/wireway/event"
	ghsource "github.com/Aether-Runtime/wireway/source/github"
	linsource "github.com/Aether-Runtime/wireway/source/linear"
	whsource "github.com/Aether-Runtime/wireway/source/webhook"
)

type Options struct {
	Listen             string
	PublicURL          string
	DBPath             string
	Token              string
	NoAuth             bool
	GitHubMode         string
	GitHubEvents       []string
	GitHubQueries      []string
	GitHubPollInterval time.Duration
	GitHubSecret       string
	GitHubToken        string
	GitHubTokenSource  string
	GitHubBot          string
	GitHubBase         string
	GitHubClient       *http.Client
	LinearMode         string
	LinearEvents       []string
	LinearFilter       map[string]any
	LinearPollInterval time.Duration
	LinearAPIKey       string
	LinearAPIKeySource string
	LinearBase         string
	LinearClient       *http.Client
	LinearSecret       string
	LinearApp          string
	Out                io.Writer
}

var (
	tailscaleIPv4 = netip.MustParsePrefix("100.64.0.0/10")
	tailscaleIPv6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

func isTailscaleAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	return tailscaleIPv4.Contains(addr) || tailscaleIPv6.Contains(addr)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func listenHost(listen string) (string, error) {
	if listen == "" {
		listen = "127.0.0.1:8090"
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("invalid listen address %q: %w", listen, err)
	}
	return host, nil
}

func validateListen(opts Options) error {
	host, err := listenHost(opts.Listen)
	if err != nil {
		return err
	}
	if opts.NoAuth {
		if strings.TrimSpace(opts.PublicURL) != "" {
			return errors.New("--no-auth cannot be used with --public-url")
		}
		if host == "" {
			return fmt.Errorf("--no-auth requires a loopback or Tailscale listen address (got %q)", opts.Listen)
		}
		if isLoopbackHost(host) {
			return nil
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || !isTailscaleAddr(addr) {
			return fmt.Errorf("--no-auth requires a loopback or Tailscale listen address (got %q)", opts.Listen)
		}
		return nil
	}
	if !isLoopbackHost(host) && strings.TrimSpace(opts.PublicURL) == "" {
		return fmt.Errorf("--public-url is required when listening on a non-loopback address (got %q)", opts.Listen)
	}
	return nil
}

type Credentials struct {
	Token        string `json:"token,omitempty"`
	GitHubSecret string `json:"github_webhook_secret,omitempty"`
	LinearSecret string `json:"linear_webhook_secret,omitempty"`
}

func ReadCredentials(ctx context.Context, opts Options) (Credentials, error) {
	dbPath := opts.DBPath
	if dbPath == "" {
		dbPath = "server.db"
	}
	if dbPath != ":memory:" {
		if _, err := os.Stat(dbPath); err != nil {
			if os.IsNotExist(err) {
				return Credentials{}, fmt.Errorf("server database not found at %s; start wireway serve first", dbPath)
			}
			return Credentials{}, err
		}
	}
	st, err := openStore(ctx, dbPath)
	if err != nil {
		return Credentials{}, err
	}
	defer st.Close()

	read := func(key, override string) (string, error) {
		if override != "" {
			return override, nil
		}
		return st.getMeta(ctx, key)
	}
	var creds Credentials
	if !opts.NoAuth {
		if creds.Token, err = read("token", opts.Token); err != nil {
			return Credentials{}, err
		}
	}
	if creds.GitHubSecret, err = read("github_secret", opts.GitHubSecret); err != nil {
		return Credentials{}, err
	}
	if creds.LinearSecret, err = read("linear_secret", opts.LinearSecret); err != nil {
		return Credentials{}, err
	}
	return creds, nil
}

type Server struct {
	db           *store
	publicURL    string
	token        string
	noAuth       bool
	generated    bool
	githubMode   string
	githubEvents []string
	github       githubAPI
	githubSecret string
	linearMode   string
	linearSecret string
	linearApp    string
	pollers      []*pollRunner

	pollMu       sync.Mutex
	pollErrs     map[string]error
	pollStatusFn func(error)
}

func Open(ctx context.Context, opts Options) (*Server, error) {
	if err := validateListen(opts); err != nil {
		return nil, err
	}
	mode := opts.GitHubMode
	if mode == "" {
		if len(opts.GitHubQueries) > 0 {
			mode = "poll"
		} else {
			mode = "webhook"
		}
	}
	events := opts.GitHubEvents
	if len(events) == 0 {
		events = ghsource.WebhookEvents
	}
	interval := opts.GitHubPollInterval
	if interval == 0 {
		interval = 30 * time.Second
	}
	ghBase := normalizeGitHubAPIURL(opts.GitHubBase)
	if err := validateGitHubConfig(mode, events, interval, opts.GitHubQueries, opts.GitHubToken != "" || opts.GitHubClient != nil); err != nil {
		return nil, err
	}

	linMode := opts.LinearMode
	if linMode == "" {
		if len(opts.LinearFilter) > 0 {
			linMode = "poll"
		} else {
			linMode = "webhook"
		}
	}
	linEvents := opts.LinearEvents
	if len(linEvents) == 0 {
		linEvents = linearEvents
	}
	linInterval := opts.LinearPollInterval
	if linInterval == 0 {
		linInterval = 30 * time.Second
	}
	linBase := normalizeLinearAPIURL(opts.LinearBase)
	if err := validateLinearConfig(linMode, linEvents, linInterval, opts.LinearAPIKey != "" || opts.LinearClient != nil); err != nil {
		return nil, err
	}

	dbPath := opts.DBPath
	if dbPath == "" {
		dbPath = "server.db"
	}
	st, err := openStore(ctx, dbPath)
	if err != nil {
		return nil, err
	}
	if err := st.Expire(ctx); err != nil {
		st.Close()
		return nil, err
	}
	var token string
	var tokNew, ghNew, linNew bool
	if !opts.NoAuth {
		token, tokNew, err = st.ensureSecret(ctx, "token", opts.Token)
		if err != nil {
			st.Close()
			return nil, err
		}
	}
	ghSecret, ghNew, err := st.ensureSecret(ctx, "github_secret", opts.GitHubSecret)
	if err != nil {
		st.Close()
		return nil, err
	}
	linSecret, linNew, err := st.ensureSecret(ctx, "linear_secret", opts.LinearSecret)
	if err != nil {
		st.Close()
		return nil, err
	}
	ghAPI := githubAPI{Token: opts.GitHubToken, Bot: opts.GitHubBot, Base: ghBase, Client: opts.GitHubClient}
	var pollers []*pollRunner
	if mode == "poll" {
		pollers = append(pollers, newPollRunner(newGitHubPoller(st, ghAPI, opts.GitHubQueries, events), interval))
	}
	if linMode == "poll" {
		pollers = append(pollers, newPollRunner(newLinearPoller(st, linBase, opts.LinearAPIKey, opts.LinearApp, opts.LinearClient, opts.LinearFilter, linEvents), linInterval))
	}
	return &Server{
		db:           st,
		publicURL:    strings.TrimRight(opts.PublicURL, "/"),
		token:        token,
		noAuth:       opts.NoAuth,
		generated:    tokNew || ghNew || linNew,
		githubMode:   mode,
		githubEvents: events,
		github:       ghAPI,
		githubSecret: ghSecret,
		linearMode:   linMode,
		linearSecret: linSecret,
		linearApp:    opts.LinearApp,
		pollers:      pollers,
		pollErrs:     map[string]error{},
	}, nil
}

func (s *Server) PollOnce(ctx context.Context) error {
	var errs []error
	for _, p := range s.pollers {
		if err := p.PollOnce(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Server) pollerNamed(name string) *pollRunner {
	for _, p := range s.pollers {
		if p.Name() == name {
			return p
		}
	}
	return nil
}

func (s *Server) Close() error { return s.db.Close() }

func (s *Server) Token() string { return s.token }

func (s *Server) GitHubSecret() string { return s.githubSecret }

func (s *Server) LinearSecret() string { return s.linearSecret }

func Serve(ctx context.Context, opts Options) error {
	srv, err := Open(ctx, opts)
	if err != nil {
		return err
	}
	defer srv.Close()
	go srv.db.Maintain(ctx)
	for _, p := range srv.pollers {
		go p.Run(ctx)
	}

	addr := opts.Listen
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	out := opts.Out
	if out == nil {
		out = os.Stderr
	}
	displayURL := srv.publicURL
	if displayURL == "" {
		displayURL = "http://" + listener.Addr().String()
	}
	srv.writeBanner(out, listener.Addr().String(), displayURL, opts.GitHubTokenSource, opts.GitHubToken, isInteractive(out))

	httpServer := http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	stopped := make(chan error, 1)
	go func() { stopped <- httpServer.Serve(listener) }()
	select {
	case <-ctx.Done():
		deadline, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpServer.Shutdown(deadline)
	case err := <-stopped:
		return err
	}
}

func isInteractive(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func (s *Server) writeBanner(out io.Writer, listenAddr, displayURL, ghSource, ghToken string, interactive bool) {
	showSecrets := s.generated && interactive
	fmt.Fprintf(out, "listening on %s\n", listenAddr)
	if s.noAuth {
		fmt.Fprintf(out, "auth: disabled (--no-auth)\n")
		fmt.Fprintf(out, "connect host: wireway login --server %s\n", displayURL)
	} else if showSecrets {
		fmt.Fprintf(out, "token: %s\n", s.token)
		fmt.Fprintf(out, "connect host: wireway login --server %s --token %s\n", displayURL, s.token)
	} else {
		fmt.Fprintf(out, "connect host: wireway login --server %s --token <token>\n", displayURL)
	}
	if s.githubMode == "poll" {
		if r := s.pollerNamed("github"); r != nil {
			if gh, ok := r.poller.(*githubPoller); ok {
				fmt.Fprintf(out, "github mode: poll (interval=%s, queries=%d)\n", r.interval, len(gh.queries))
			}
		}
	} else if showSecrets {
		fmt.Fprintf(out, "github webhook: %s/webhooks/github (secret: %s)\n", displayURL, s.githubSecret)
	} else {
		fmt.Fprintf(out, "github webhook: %s/webhooks/github\n", displayURL)
	}
	switch {
	case ghSource != "":
		fmt.Fprintf(out, "github api: using %s\n", ghSource)
	case ghToken != "":
		fmt.Fprintf(out, "github api: configured\n")
	default:
		fmt.Fprintf(out, "github api: unauthenticated (set GITHUB_TOKEN or run gh auth login for inline review comments)\n")
	}
	if s.linearMode == "poll" {
		if lin := s.pollerNamed("linear"); lin != nil {
			fmt.Fprintf(out, "linear mode: poll (interval=%s)\n", lin.interval)
		}
	} else if showSecrets {
		fmt.Fprintf(out, "linear webhook: %s/webhooks/linear (secret: %s)\n", displayURL, s.linearSecret)
	} else {
		fmt.Fprintf(out, "linear webhook: %s/webhooks/linear\n", displayURL)
	}
	if !showSecrets {
		fmt.Fprintf(out, "run `wireway serve credentials` to show the token and webhook secrets\n")
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if s.db.Ping(r.Context()) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /v1/info", s.info)
	mux.HandleFunc("GET /v1/auth/check", s.authCheck)
	mux.HandleFunc("GET /v1/webhooks/github", s.githubWebhookInfo)
	mux.HandleFunc("POST /webhooks/github", s.ingest(s.githubDelivery))
	mux.HandleFunc("POST /webhooks/linear", s.ingest(s.linearDelivery))
	mux.HandleFunc("POST /hooks/{hook}/{secret}", s.ingest(s.genericDelivery))
	mux.HandleFunc("POST /v1/hooks", s.createHook)
	mux.HandleFunc("GET /v1/stream", s.stream)
	return http.MaxBytesHandler(mux, 25<<20)
}

func (s *Server) authorized(r *http.Request) bool {
	if s.noAuth {
		return true
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) == 1
}

func (s *Server) baseURL(r *http.Request) string {
	if s.publicURL != "" {
		return s.publicURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	mode := "token"
	if s.noAuth {
		mode = "none"
	}
	resp := map[string]string{
		"mode": "self-hosted",
		"auth": mode,
	}
	if s.publicURL != "" {
		resp["public_url"] = s.publicURL
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (s *Server) authCheck(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

func (s *Server) githubWebhookInfo(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{
		"url":    s.baseURL(r) + "/webhooks/github",
		"secret": s.githubSecret,
		"events": s.githubEvents,
	})
}

type delivery struct {
	source string
	scope  string
	id     string
	events []event.Event
}

type normalizeFunc func(*http.Request, []byte) (delivery, int)

func (s *Server) ingest(decode normalizeFunc) http.HandlerFunc {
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
		if err := s.db.Append(r.Context(), batch.source, batch.scope, batch.id, batch.events); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}
}

func (s *Server) githubDelivery(r *http.Request, body []byte) (delivery, int) {
	signature, ok := strings.CutPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256=")
	if !ok || !whsource.Verify(s.githubSecret, signature, body) {
		return delivery{}, http.StatusUnauthorized
	}
	kind := r.Header.Get("X-GitHub-Event")
	var fetch ghsource.Fetcher
	if s.github.canCallAPI() {
		fetch = func(ctx context.Context, _ int64, path string, out any) error {
			return s.github.get(ctx, path, out)
		}
	}
	scope, events, err := ghsource.Normalize(r.Context(), kind, body, ghsource.Options{
		Bot:   s.github.Bot,
		Fetch: fetch,
	})
	if err != nil {
		return delivery{}, http.StatusBadGateway
	}
	return delivery{source: "github", scope: scope, id: r.Header.Get("X-GitHub-Delivery"), events: events}, http.StatusAccepted
}

func (s *Server) linearDelivery(r *http.Request, body []byte) (delivery, int) {
	signature := r.Header.Get("Linear-Signature")
	if !whsource.Verify(s.linearSecret, signature, body) {
		return delivery{}, http.StatusUnauthorized
	}
	scope, events, err := linsource.Normalize(body, s.linearApp)
	if err != nil {
		return delivery{}, http.StatusBadGateway
	}
	if scope == "" {
		scope = "default"
	}
	return delivery{source: "linear", scope: scope, id: r.Header.Get("Linear-Delivery"), events: events}, http.StatusAccepted
}

func (s *Server) genericDelivery(r *http.Request, body []byte) (delivery, int) {
	scope := r.PathValue("hook")
	name, ok := s.db.HookName(r.Context(), scope, r.PathValue("secret"))
	if !ok {
		return delivery{}, http.StatusUnauthorized
	}
	id := r.Header.Get("Idempotency-Key")
	if id == "" {
		id = randomSecret()
	}
	return delivery{
		source: "webhook", scope: scope, id: id,
		events: []event.Event{whsource.Normalize(name, r.Header, body)},
	}, http.StatusAccepted
}

var hookNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func (s *Server) createHook(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var in struct{ Name string }
	if json.NewDecoder(r.Body).Decode(&in) != nil || !hookNameRE.MatchString(in.Name) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	hook, secret, err := s.db.CreateHook(r.Context(), in.Name)
	if err != nil {
		if errors.Is(err, errConflict) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]string{"url": s.baseURL(r) + "/hooks/" + hook + "/" + secret})
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	cursor, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if err != nil || cursor < 0 {
		http.Error(w, "invalid cursor", http.StatusBadRequest)
		return
	}
	floor, err := s.db.StreamFloor(r.Context())
	if err != nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := conn.CloseRead(r.Context())
	if cursor < floor {
		if err := sendMessage(ctx, conn, event.Message{Gap: true}); err != nil {
			return
		}
		cursor = floor
	}
	s.follow(ctx, conn, cursor)
}

func sendMessage(ctx context.Context, conn *websocket.Conn, message event.Message) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return wsjson.Write(ctx, conn, message)
}

func (s *Server) follow(ctx context.Context, conn *websocket.Conn, cursor int64) {
	updates, stop := s.db.subscribe()
	defer stop()
	poll := time.NewTicker(5 * time.Second)
	defer poll.Stop()
	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()
	for {
		messages, err := s.db.Read(ctx, cursor)
		if err != nil {
			return
		}
		for _, message := range messages {
			if err := sendMessage(ctx, conn, message); err != nil {
				return
			}
			cursor = message.Seq
		}
		if len(messages) == batchSize {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-updates:
		case <-poll.C:
		case <-heartbeat.C:
			timeout, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Ping(timeout)
			cancel()
			if err != nil {
				return
			}
		}
	}
}
