package hosted

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

type Client struct {
	Server string
	Token  string
}

type Challenge struct {
	Code     string `json:"device_code"`
	UserCode string `json:"user_code"`
	URL      string `json:"verification_uri"`
}

type Authorization struct {
	Identity string `json:"identity"`
	Token    string `json:"token"`
}

func (c Client) post(ctx context.Context, path string, fields map[string]string, result any) error {
	body, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Server+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		return fmt.Errorf("server: %s", response.Status)
	}
	return json.NewDecoder(response.Body).Decode(result)
}

func (c Client) InstallationToken(ctx context.Context, repo string) (string, error) {
	var response struct{ Token string }
	err := c.post(ctx, "/v1/token/github", map[string]string{"repo": repo}, &response)
	if err == nil && response.Token == "" {
		return "", fmt.Errorf("installation token unavailable")
	}
	return response.Token, err
}

func (c Client) CreateHook(ctx context.Context, name string) (string, error) {
	var response struct{ URL string }
	err := c.post(ctx, "/v1/hooks", map[string]string{"name": name}, &response)
	return response.URL, err
}

func (c Client) StartSignIn(ctx context.Context, action string) (Challenge, error) {
	var challenge Challenge
	err := c.post(ctx, "/v1/device", map[string]string{"action": action}, &challenge)
	return challenge, err
}

func (c Client) WaitForSignIn(ctx context.Context, code string) (Authorization, error) {
	fields := map[string]string{"device_code": code}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		var auth Authorization
		err := c.post(ctx, "/v1/device/poll", fields, &auth)
		if err != nil || auth.Identity != "" {
			return auth, err
		}
		select {
		case <-ctx.Done():
			return Authorization{}, ctx.Err()
		case <-ticker.C:
		}
	}
}
