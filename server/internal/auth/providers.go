package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/Aether-Runtime/wireway/server/internal/db"
)

type githubUser struct {
	ID    int64
	Login string
	Type  string
}

type installation struct {
	ID      int64
	Account githubUser
}

func (s Service) verifyProvider(ctx context.Context, client *http.Client, device *db.Device) bool {
	switch device.Action {
	case "linear":
		return s.verifyLinear(ctx, client, device)
	case "login", "github":
		return s.verifyGitHub(ctx, client, device)
	}
	return false
}

func (s Service) verifyLinear(ctx context.Context, client *http.Client, device *db.Device) bool {
	var response struct {
		Data struct {
			Viewer struct {
				Email        string
				Admin        bool
				Organization struct{ ID string }
			}
		}
	}
	endpoint := s.LinearAPI
	if endpoint == "" {
		endpoint = "https://api.linear.app/graphql"
	}
	const query = `{"query":"{ viewer { email admin organization { id } } }"}`
	if !read(ctx, client, "POST", endpoint, query, &response) {
		return false
	}
	viewer := response.Data.Viewer
	device.Identity = viewer.Email
	device.Scope = viewer.Organization.ID
	return viewer.Admin && device.Identity != "" && device.Scope != ""
}

func (s Service) verifyGitHub(ctx context.Context, client *http.Client, device *db.Device) bool {
	base := s.GitHubAPI
	if base == "" {
		base = "https://api.github.com"
	}
	var user githubUser
	if !read(ctx, client, "GET", base+"/user", "", &user) || user.ID == 0 || user.Login == "" {
		return false
	}
	device.Identity = user.Login
	id := fmt.Sprintf("github:%d", user.ID)
	if device.Action == "login" {
		device.Account = id
		return true
	}
	if device.Account != id || device.Scope == "" {
		return false
	}
	return ownsInstallation(ctx, client, base, user.ID, device.Scope)
}

func ownsInstallation(ctx context.Context, client *http.Client, base string, userID int64, scope string) bool {
	var response struct{ Installations []installation }
	if !read(ctx, client, "GET", base+"/user/installations?per_page=100", "", &response) {
		return false
	}
	for _, install := range response.Installations {
		if fmt.Sprint(install.ID) != scope {
			continue
		}
		owner := install.Account
		if owner.ID == userID {
			return true
		}
		if owner.Type != "Organization" {
			return false
		}
		endpoint := base + "/user/memberships/orgs/" + url.PathEscape(owner.Login)
		var membership struct{ Role, State string }
		if !read(ctx, client, "GET", endpoint, "", &membership) {
			return false
		}
		return membership.Role == "admin" && membership.State == "active"
	}
	return false
}
