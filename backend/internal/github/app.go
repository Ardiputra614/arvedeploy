package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// App authenticates as a GitHub App. It mints short-lived installation tokens
// so ARVEDEPLOY never stores user PATs for repository access.
type App struct {
	ID         int64
	Slug       string
	PrivateKey *rsa.PrivateKey
	Client     *Client
	Now        func() time.Time

	mu     sync.Mutex
	tokens map[int64]cachedToken
}

type cachedToken struct {
	token   string
	expires time.Time
}

// Installation describes the account a GitHub App installation belongs to.
type Installation struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
}

// ParseAppPrivateKey accepts the PKCS#1 or PKCS#8 PEM that GitHub generates.
func ParseAppPrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("github app private key is not PEM encoded")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("github app private key could not be parsed")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("github app private key must be RSA")
	}
	return key, nil
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *App) client() *Client {
	if a.Client != nil {
		return a.Client
	}
	return New("")
}

// JWT returns a signed RS256 app JWT valid for about nine minutes, as GitHub requires.
func (a *App) JWT() (string, error) {
	if a.ID <= 0 {
		return "", errors.New("github app id is not configured")
	}
	if a.PrivateKey == nil {
		return "", errors.New("github app private key is not configured")
	}
	now := a.now()
	header := `{"alg":"RS256","typ":"JWT"}`
	claims, err := json.Marshal(map[string]any{
		"iat": now.Add(-60 * time.Second).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": strconv.FormatInt(a.ID, 10),
	})
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString([]byte(header)) + "." +
		base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.PrivateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign github app jwt: %w", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// InstallationToken exchanges the app JWT for an installation access token.
// Tokens are cached in memory until five minutes before they expire.
func (a *App) InstallationToken(ctx context.Context, installationID int64) (string, time.Time, error) {
	if installationID <= 0 {
		return "", time.Time{}, errors.New("invalid installation id")
	}
	a.mu.Lock()
	if c, ok := a.tokens[installationID]; ok && a.now().Add(5*time.Minute).Before(c.expires) {
		a.mu.Unlock()
		return c.token, c.expires, nil
	}
	a.mu.Unlock()
	jwt, err := a.JWT()
	if err != nil {
		return "", time.Time{}, err
	}
	var body struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	path := "/app/installations/" + strconv.FormatInt(installationID, 10) + "/access_tokens"
	if err := a.client().post(ctx, jwt, path, &body); err != nil {
		return "", time.Time{}, err
	}
	if body.Token == "" {
		return "", time.Time{}, errors.New("github returned an empty installation token")
	}
	if body.ExpiresAt.IsZero() {
		body.ExpiresAt = a.now().Add(time.Hour)
	}
	a.mu.Lock()
	if a.tokens == nil {
		a.tokens = make(map[int64]cachedToken)
	}
	a.tokens[installationID] = cachedToken{token: body.Token, expires: body.ExpiresAt}
	a.mu.Unlock()
	return body.Token, body.ExpiresAt, nil
}

// GetInstallation returns the account an installation of this app belongs to.
// A 404 means the installation does not belong to this app.
func (a *App) GetInstallation(ctx context.Context, installationID int64) (*Installation, error) {
	if installationID <= 0 {
		return nil, errors.New("invalid installation id")
	}
	jwt, err := a.JWT()
	if err != nil {
		return nil, err
	}
	var inst Installation
	if _, err := a.client().get(ctx, jwt, "/app/installations/"+strconv.FormatInt(installationID, 10), nil, &inst); err != nil {
		return nil, err
	}
	if inst.ID != installationID || inst.Account.Login == "" {
		return nil, errors.New("github returned an unexpected installation")
	}
	return &inst, nil
}

// InstallationRepos lists the repositories the installation was granted.
func (a *App) InstallationRepos(ctx context.Context, installationID int64) ([]Repo, error) {
	token, _, err := a.InstallationToken(ctx, installationID)
	if err != nil {
		return nil, err
	}
	c := a.client()
	pages := c.MaxPages
	if pages <= 0 {
		pages = 1
	}
	var all []Repo
	for page := 1; page <= pages; page++ {
		var body struct {
			Repositories []Repo `json:"repositories"`
		}
		q := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		if _, err := c.get(ctx, token, "/installation/repositories", q, &body); err != nil {
			return nil, err
		}
		all = append(all, body.Repositories...)
		if len(body.Repositories) < 100 {
			break
		}
	}
	return all, nil
}

// ListInstallations returns every installation of this app (first 100).
func (a *App) ListInstallations(ctx context.Context) ([]Installation, error) {
	jwt, err := a.JWT()
	if err != nil {
		return nil, err
	}
	var out []Installation
	if _, err := a.client().get(ctx, jwt, "/app/installations", url.Values{"per_page": {"100"}}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// InstallURL is where a user is sent to install the app on an account or org.
// state must be a server-generated, single-use value checked on callback.
func (a *App) InstallURL(state string) (string, error) {
	slug := strings.TrimSpace(a.Slug)
	if slug == "" {
		return "", errors.New("github app slug is not configured")
	}
	return "https://github.com/apps/" + url.PathEscape(slug) + "/installations/new?state=" + url.QueryEscape(state), nil
}

func (c *Client) post(ctx context.Context, token, path string, out any) error {
	base := c.BaseURL
	if base == "" {
		base = defaultBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+path, bytes.NewReader(nil))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "ARVEDEPLOY")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("github api request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return ErrUnauthorized
		case http.StatusForbidden:
			return ErrForbidden
		case http.StatusNotFound:
			return ErrNotFound
		default:
			return fmt.Errorf("github api returned status %d", resp.StatusCode)
		}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
		return fmt.Errorf("decode github response: %w", err)
	}
	return nil
}
