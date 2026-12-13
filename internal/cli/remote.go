package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"wireway/internal/check"
	"wireway/internal/daemon"
	"wireway/internal/hosted"
)

func validRemoteArgs(command string, args []string) bool {
	switch command {
	case "token":
		return len(args) == 1 && args[0] == "github"
	case "hook":
		return len(args) == 2 && args[0] == "create"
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
		return o.call(daemon.Request{Op: "token", ID: o.get("repo")})
	}
	cfg, err := check.Read()
	if err != nil {
		return o.fail(1, err)
	}
	client := hosted.Client{Server: cfg.Server, Token: check.Token()}
	switch command {
	case "hook":
		return o.createHook(client, cfg, args[1])
	case "token":
		token, err := client.InstallationToken(context.Background(), o.get("repo"))
		if err != nil {
			return o.fail(1, err)
		}
		return o.show(token)
	case "connect":
		return o.signIn(client, cfg, args[0])
	default:
		return o.signIn(client, cfg, "login")
	}
}

func (o options) createHook(client hosted.Client, cfg check.Config, name string) int {
	url, err := client.CreateHook(context.Background(), name)
	if err != nil {
		return o.fail(1, err)
	}
	if err := cfg.SetIdentity("webhook", "connected"); err != nil {
		return o.fail(1, err)
	}
	return o.show(url)
}

func (o options) signIn(client hosted.Client, cfg check.Config, action string) int {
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
		err = check.Write(check.State()+"/token", []byte(auth.Token))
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
