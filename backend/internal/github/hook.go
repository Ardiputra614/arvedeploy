package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// WebhookURL returns the address the GitHub App sends its events to.
func (a *App) WebhookURL(ctx context.Context) (string, error) {
	jwt, err := a.JWT()
	if err != nil {
		return "", err
	}
	var body struct {
		URL string `json:"url"`
	}
	if _, err := a.client().get(ctx, jwt, "/app/hook/config", nil, &body); err != nil {
		return "", err
	}
	return body.URL, nil
}

// SetWebhookURL moves the GitHub App's events to url. secret is the one
// already in use; it is sent along so the change can never clear it.
func (a *App) SetWebhookURL(ctx context.Context, url, secret string) error {
	if secret == "" {
		return errors.New("the webhook secret is not configured")
	}
	jwt, err := a.JWT()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{"url": url, "content_type": "json", "insecure_ssl": "0", "secret": secret})
	if err != nil {
		return err
	}
	c := a.client()
	base := c.BaseURL
	if base == "" {
		base = defaultBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, strings.TrimRight(base, "/")+"/app/hook/config", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "ARVEDEPLOY")
	req.Header.Set("Authorization", "Bearer "+jwt)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("github api request failed: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		URL string `json:"url"`
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("github api returned status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || out.URL != url {
		return errors.New("github did not confirm the new webhook address")
	}
	return nil
}
