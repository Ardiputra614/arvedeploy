package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// AppManifest is the GitHub App manifest that the dashboard posts to
// github.com/settings/apps/new so the operator creates the app in one click.
type AppManifest struct {
	Name               string            `json:"name"`
	URL                string            `json:"url"`
	HookAttributes     ManifestHook      `json:"hook_attributes"`
	RedirectURL        string            `json:"redirect_url"`
	CallbackURLs       []string          `json:"callback_urls"`
	SetupURL           string            `json:"setup_url"`
	SetupOnUpdate      bool              `json:"setup_on_update"`
	Description        string            `json:"description"`
	Public             bool              `json:"public"`
	DefaultEvents      []string          `json:"default_events"`
	DefaultPermissions map[string]string `json:"default_permissions"`
	RequestOAuth       bool              `json:"request_oauth_on_install"`
}

// ManifestHook is the webhook part of an AppManifest.
type ManifestHook struct {
	URL    string `json:"url"`
	Active bool   `json:"active"`
}

// NewAppManifest builds the manifest for a panel reachable at origin
// (scheme://host[:port], no path).
func NewAppManifest(name, origin string) AppManifest {
	return AppManifest{
		Name:           name,
		URL:            origin,
		HookAttributes: ManifestHook{URL: origin + "/api/v1/webhooks/github", Active: true},
		RedirectURL:    origin + "/api/v1/github/app/manifest/callback",
		CallbackURLs:   []string{origin + "/api/v1/auth/github/callback"},
		SetupURL:       origin + "/api/v1/github/app/setup",
		SetupOnUpdate:  true,
		Description:    "ARVEDEPLOY: deploy on push from this server",
		Public:         false,
		DefaultEvents:  []string{"push"},
		DefaultPermissions: map[string]string{
			"contents": "read",
			"metadata": "read",
		},
	}
}

// NewAppURL is where the manifest form is posted: the personal account, or
// an organization when org is set.
func NewAppURL(org, state string) (string, error) {
	base := "https://github.com/settings/apps/new"
	if org != "" {
		if !validLogin.MatchString(org) {
			return "", errors.New("invalid organization name")
		}
		base = "https://github.com/organizations/" + url.PathEscape(org) + "/settings/apps/new"
	}
	return base + "?state=" + url.QueryEscape(state), nil
}

var (
	validLogin        = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	validManifestCode = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)
	validSlug         = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)
	validToken        = regexp.MustCompile(`^[A-Za-z0-9._-]{8,255}$`)
)

// ManifestApp is the app GitHub created, as returned once by the conversion
// endpoint. ClientSecret, WebhookSecret and PEM are not available later.
type ManifestApp struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	WebhookSecret string `json:"webhook_secret"`
	PEM           string `json:"pem"`
	Owner         struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"owner"`
}

// Validate rejects a conversion result that cannot be stored safely in the
// env file (no quotes, spaces or newlines) or is incomplete.
func (m *ManifestApp) Validate() error {
	switch {
	case m.ID <= 0:
		return errors.New("missing app id")
	case !validSlug.MatchString(m.Slug):
		return errors.New("invalid app slug")
	case !validToken.MatchString(m.ClientID):
		return errors.New("invalid client id")
	case !validToken.MatchString(m.ClientSecret):
		return errors.New("invalid client secret")
	case !validToken.MatchString(m.WebhookSecret):
		return errors.New("invalid webhook secret")
	case m.Owner.Login != "" && !validLogin.MatchString(m.Owner.Login):
		return errors.New("invalid owner login")
	}
	if _, err := ParseAppPrivateKey([]byte(m.PEM)); err != nil {
		return err
	}
	return nil
}

// ConvertManifest exchanges the one-time code GitHub sent to the manifest
// redirect URL for the new app's credentials (POST
// /app-manifests/{code}/conversions, no authentication).
func (c *Client) ConvertManifest(ctx context.Context, code string) (*ManifestApp, error) {
	if !validManifestCode.MatchString(code) {
		return nil, errors.New("invalid manifest code")
	}
	var app ManifestApp
	if err := c.post(ctx, "", "/app-manifests/"+url.PathEscape(code)+"/conversions", &app); err != nil {
		return nil, err
	}
	if err := app.Validate(); err != nil {
		return nil, err
	}
	return &app, nil
}

// ManifestJSON encodes m for the form field.
func ManifestJSON(m AppManifest) (string, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}
