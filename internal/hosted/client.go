package hosted

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrUnsupported  = errors.New("unsupported")
)

type Client struct {
	Server string
	Token  string
}

type ServerInfo struct {
	Mode      string `json:"mode"`
	Auth      string `json:"auth"`
	PublicURL string `json:"public_url,omitempty"`
}

type WebhookConfig struct {
	URL    string   `json:"url"`
	Secret string   `json:"secret"`
	Events []string `json:"events"`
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

func (c Client) do(ctx context.Context, method, path string, body []byte, result any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var reader *bytes.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Server+path, reader)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		return response.StatusCode, ErrUnauthorized
	}
	if response.StatusCode >= 300 {
		return response.StatusCode, fmt.Errorf("server: %s", response.Status)
	}
	if result != nil {
		if err := json.NewDecoder(response.Body).Decode(result); err != nil {
			return response.StatusCode, err
		}
	}
	return response.StatusCode, nil
}

func (c Client) post(ctx context.Context, path string, fields map[string]string, result any) error {
	body, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPost, path, body, result)
	return err
}

func (c Client) Info(ctx context.Context) (ServerInfo, error) {
	var info ServerInfo
	status, err := c.do(ctx, http.MethodGet, "/v1/info", nil, &info)
	if status == http.StatusNotFound {
		return ServerInfo{Mode: "hosted", Auth: "device"}, nil
	}
	if err != nil {
		return ServerInfo{}, err
	}
	if info.Auth == "" {
		info.Auth = "device"
	}
	return info, nil
}

func (c Client) CheckAuth(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodGet, "/v1/auth/check", nil, nil)
	return err
}

func (c Client) WebhookInfo(ctx context.Context, source string) (WebhookConfig, error) {
	var cfg WebhookConfig
	status, err := c.do(ctx, http.MethodGet, "/v1/webhooks/"+source, nil, &cfg)
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented {
		return WebhookConfig{}, ErrUnsupported
	}
	return cfg, err
}

func (c Client) SourceToken(ctx context.Context, source string, params map[string]string) (string, error) {
	if params == nil {
		params = map[string]string{}
	}
	var response struct{ Token string }
	err := c.post(ctx, "/v1/token/"+source, params, &response)
	if err == nil && response.Token == "" {
		return "", fmt.Errorf("source token unavailable")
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
