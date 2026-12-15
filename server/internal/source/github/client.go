package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"
	gh "github.com/google/go-github/v88/github"

	"github.com/Aether-Runtime/wireway/event"
	ghsource "github.com/Aether-Runtime/wireway/source/github"
)

func ValidRepo(name string) bool { return ghsource.ValidRepo(name) }

type API struct {
	AppID  int64
	Key    []byte
	Bot    string
	Base   string
	Client *http.Client
}

func (a API) Normalize(ctx context.Context, kind string, body []byte) (string, []event.Event, error) {
	return ghsource.Normalize(ctx, kind, body, ghsource.Options{
		Bot:                 a.Bot,
		RequireInstallation: true,
		Fetch:               a.get,
	})
}

func (a API) transport(id int64) (*ghinstallation.Transport, error) {
	t, err := ghinstallation.New(http.DefaultTransport, a.AppID, id, a.Key)
	if err == nil && a.Base != "" {
		t.BaseURL = a.Base
	}
	return t, err
}

func (a API) Token(ctx context.Context, installation, repo string) (string, error) {
	id, err := strconv.ParseInt(installation, 10, 64)
	if err != nil {
		return "", err
	}
	t, err := a.transport(id)
	if err != nil {
		return "", err
	}

	if repo != "" {
		if err := a.verifyInstallation(ctx, id, repo); err != nil {
			return "", err
		}
		_, name, _ := strings.Cut(repo, "/")
		t.InstallationTokenOptions = &gh.InstallationTokenOptions{Repositories: []string{name}}
	}
	return t.Token(ctx)
}

func (a API) baseURL() string {
	if a.Base != "" {
		return a.Base
	}
	return "https://api.github.com"
}

func (a API) verifyInstallation(ctx context.Context, id int64, repo string) error {
	if !ValidRepo(repo) {
		return fmt.Errorf("invalid repository")
	}
	app, err := ghinstallation.NewAppsTransport(http.DefaultTransport, a.AppID, a.Key)
	if err != nil {
		return err
	}
	app.BaseURL = a.baseURL()
	client := &http.Client{Transport: app, Timeout: 15 * time.Second}
	var installation struct{ ID int64 }
	endpoint := a.baseURL() + "/repos/" + repo + "/installation"
	if err := getJSON(ctx, client, endpoint, &installation); err != nil {
		return err
	}
	if installation.ID != id {
		return fmt.Errorf("repository not connected")
	}
	return nil
}

func (a API) get(ctx context.Context, id int64, path string, out any) error {
	c := a.Client
	if c == nil {
		t, err := a.transport(id)
		if err != nil {
			return err
		}
		c = &http.Client{Transport: t, Timeout: 20 * time.Second}
	}
	return getJSON(ctx, c, a.baseURL()+path, out)
}

func getJSON(ctx context.Context, c *http.Client, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
