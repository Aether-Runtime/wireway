package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/oauth2"

	server "github.com/Aether-Runtime/wireway/server/internal"
	"github.com/Aether-Runtime/wireway/server/internal/auth"
	"github.com/Aether-Runtime/wireway/server/internal/db"
	"github.com/Aether-Runtime/wireway/server/internal/source/github"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := serve(ctx); err != nil {
		log.Fatal(err)
	}
}

func serve(ctx context.Context) error {
	base := strings.TrimRight(os.Getenv("WIREWAY_PUBLIC_URL"), "/")
	database := os.Getenv("DATABASE_URL")
	if base == "" || database == "" {
		return fmt.Errorf("set DATABASE_URL and WIREWAY_PUBLIC_URL")
	}
	store, err := db.Open(ctx, database)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.Expire(ctx); err != nil {
		return err
	}
	go store.Maintain(ctx)

	app, err := application(store, base)
	if err != nil {
		return err
	}
	addr := os.Getenv("WIREWAY_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := http.Server{
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       90 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	log.Println("listening on", listener.Addr())
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(listener) }()
	select {
	case <-ctx.Done():
		deadline, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(deadline)
	case err := <-stopped:
		return err
	}
}

func application(store *db.DB, base string) (server.Server, error) {
	appID, _ := strconv.ParseInt(os.Getenv("GITHUB_APP_ID"), 10, 64)
	slug := os.Getenv("GITHUB_APP_SLUG")
	var key []byte
	if path := os.Getenv("GITHUB_PRIVATE_KEY_FILE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return server.Server{}, err
		}
		key = data
	}
	return server.Server{
		Service:      auth.Service{DB: store, Config: providerConfig(base, slug)},
		GitHubSource: github.API{AppID: appID, Key: key, Bot: slug + "[bot]"},
		GitHubSecret: os.Getenv("GITHUB_WEBHOOK_SECRET"),
		LinearSecret: os.Getenv("LINEAR_WEBHOOK_SECRET"),
		LinearApp:    os.Getenv("LINEAR_APP_ID"),
	}, nil
}

func providerConfig(base, slug string) auth.Config {
	return auth.Config{
		URL:  base,
		Slug: slug,
		GitHub: oauth2.Config{
			ClientID:     os.Getenv("GITHUB_CLIENT_ID"),
			ClientSecret: os.Getenv("GITHUB_CLIENT_SECRET"),
			Endpoint: oauth2.Endpoint{
				AuthURL:   "https://github.com/login/oauth/authorize",
				TokenURL:  "https://github.com/login/oauth/access_token",
				AuthStyle: oauth2.AuthStyleInParams,
			},
		},
		Linear: oauth2.Config{
			ClientID:     os.Getenv("LINEAR_CLIENT_ID"),
			ClientSecret: os.Getenv("LINEAR_CLIENT_SECRET"),
			Scopes:       []string{"read"},
			Endpoint: oauth2.Endpoint{
				AuthURL:   "https://linear.app/oauth/authorize",
				TokenURL:  "https://api.linear.app/oauth/token",
				AuthStyle: oauth2.AuthStyleInParams,
			},
		},
	}
}
