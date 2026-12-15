package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/daemon"
	"github.com/Aether-Runtime/wireway/internal/hosted"
	"github.com/Aether-Runtime/wireway/internal/serve"
	ghsource "github.com/Aether-Runtime/wireway/source/github"
)

func validRemoteArgs(command string, args []string) bool {
	switch command {
	case "token":
		return len(args) == 1 && args[0] == "github"
	case "hook":
		return len(args) == 2 && (args[0] == "create" || args[0] == "github")
	case "connect":
		return len(args) == 1 && (args[0] == "github" || args[0] == "linear")
	case "login":
		return len(args) == 0
	}
	return false
}

func (o options) remote(command string, args []string) int {
	if !validRemoteArgs(command, args) {
		return o.fail(64, usage)
	}
	if command == "token" && os.Getenv("WIREWAY_SOCKET") != "" {
		return o.call(daemon.Request{Op: "token", Source: args[0], Params: map[string]string{"repo": o.get("repo")}})
	}
	cfg, err := config.Read()
	if err != nil {
		return o.fail(1, err)
	}
	if command == "login" {
		return o.login(cfg)
	}
	if cfg.Server == "" || cfg.Server == "local" {
		return o.fail(1, "webhooks require an HTTP event server; run wireway login --server URL")
	}
	client := hosted.Client{Server: cfg.Server, Token: config.Token()}
	switch command {
	case "hook":
		if args[0] == "github" {
			return o.hookGitHub(client, args[1])
		}
		return o.createHook(client, args[1])
	case "token":
		token, err := client.SourceToken(context.Background(), args[0], map[string]string{"repo": o.get("repo")})
		if err != nil {
			return o.fail(1, err)
		}
		return o.show(token)
	case "connect":
		return o.signIn(client, cfg, args[0])
	}
	return o.fail(64, usage)
}

func (o options) login(cfg config.Config) int {
	server := strings.TrimRight(o.get("server"), "/")
	if server == "" {
		server = cfg.Server
	}
	if server == "" {
		return o.fail(64, "pass --server URL or set server in config.toml")
	}
	ctx := context.Background()
	info, err := (hosted.Client{Server: server}).Info(ctx)
	if err != nil {
		return o.fail(1, err)
	}
	saveServer := func() error {
		cfg.Server = server
		if cfg.Path == "" {
			cfg.Path = os.Getenv("PATH")
		}
		return cfg.Save()
	}
	switch info.Auth {
	case "none":
		token := o.get("token")
		if err := (hosted.Client{Server: server, Token: token}).CheckAuth(ctx); err != nil {
			return o.fail(1, err)
		}
		if token != "" {
			if err := config.Write(config.State()+"/token", []byte(token)); err != nil {
				return o.fail(1, err)
			}
		} else {
			_ = os.Remove(config.State() + "/token")
		}
		if err := saveServer(); err != nil {
			return o.fail(1, err)
		}
		return o.show(server)
	case "token":
		token := o.get("token")
		if token == "" {
			token = strings.TrimSpace(os.Getenv("WIREWAY_TOKEN"))
		}
		if token == "" {
			return o.fail(64, "server requires a token; pass --token TOKEN (or set WIREWAY_TOKEN)")
		}
		if err := (hosted.Client{Server: server, Token: token}).CheckAuth(ctx); err != nil {
			return o.fail(1, err)
		}
		if err := config.Write(config.State()+"/token", []byte(token)); err != nil {
			return o.fail(1, err)
		}
		if err := saveServer(); err != nil {
			return o.fail(1, err)
		}
		return o.show(server)
	default:
		if o.has("server") {
			if err := saveServer(); err != nil {
				return o.fail(1, err)
			}
		}
		return o.signIn(hosted.Client{Server: server, Token: config.Token()}, cfg, "login")
	}
}

func (o options) createHook(client hosted.Client, name string) int {
	url, err := client.CreateHook(context.Background(), name)
	if err != nil {
		return o.fail(1, err)
	}
	return o.show(url)
}

func (o options) hookGitHub(client hosted.Client, repo string) int {
	if !ghsource.ValidRepo(repo) {
		return o.fail(64, "expected OWNER/REPO")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg, err := client.WebhookInfo(ctx, "github")
	if err != nil {
		if errors.Is(err, hosted.ErrUnsupported) {
			return o.fail(1, "server does not support repo webhooks; use wireway connect github")
		}
		if errors.Is(err, hosted.ErrUnauthorized) {
			return o.fail(1, "unauthorized; run wireway login --server URL --token TOKEN")
		}
		return o.fail(1, err)
	}
	payload, err := json.Marshal(map[string]any{
		"name":   "web",
		"active": true,
		"events": cfg.Events,
		"config": map[string]string{
			"url":          cfg.URL,
			"content_type": "json",
			"secret":       cfg.Secret,
		},
	})
	if err != nil {
		return o.fail(1, err)
	}
	ghArgs := []string{"api"}
	if fileCfg, err := serve.LoadConfig(serveConfigPath(), false); err == nil {
		if host := serve.GitHubHostname(fileCfg.GitHub.APIURL); host != "" {
			ghArgs = append(ghArgs, "--hostname", host)
		}
	}
	ghArgs = append(ghArgs, "repos/"+repo+"/hooks", "--method", "POST", "--input", "-")
	cmd := exec.CommandContext(ctx, "gh", ghArgs...)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return o.fail(1, "gh api: "+msg)
	}
	var created struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(stdout.Bytes(), &created)
	if o.json {
		return o.show(map[string]any{"repo": repo, "id": created.ID, "url": cfg.URL, "events": cfg.Events})
	}
	return o.show(cfg.URL)
}

func (o options) signIn(client hosted.Client, cfg config.Config, action string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	challenge, err := client.StartSignIn(ctx, action)
	if err != nil {
		return o.fail(1, err)
	}
	fmt.Fprintf(os.Stderr, "Visit %s and enter %s\n", challenge.URL, challenge.UserCode)
	openBrowser(challenge.URL)
	auth, err := client.WaitForSignIn(ctx, challenge.Code)
	if err != nil {
		return o.fail(1, err)
	}
	if action == "login" {
		err = config.Write(config.State()+"/token", []byte(auth.Token))
	} else {
		err = cfg.SetIdentity(action, auth.Identity)
	}
	if err != nil {
		return o.fail(1, err)
	}
	return o.show(auth.Identity)
}

func openBrowser(url string) {
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return
	}
	program := "xdg-open"
	if runtime.GOOS == "darwin" {
		program = "open"
	}
	cmd := exec.Command(program, url)
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}
