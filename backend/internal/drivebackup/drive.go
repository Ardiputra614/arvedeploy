// Package drivebackup uploads the server's encrypted backups to Google Drive.
//
// The account is connected with Google's device flow, so a server without a
// browser only shows a code to type on a phone. The only scope is drive.file:
// ARVEDEPLOY can see and change nothing but the files it created itself.
package drivebackup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	scope      = "https://www.googleapis.com/auth/drive.file"
	folderName = "ARVEDEPLOY Backup"
	folderType = "application/vnd.google-apps.folder"
	// Old backups are deleted after keepFor, but never the newest keepLast.
	keepFor  = 30 * 24 * time.Hour
	keepLast = 7
)

// Config is stored by root only: it holds the account's refresh token.
type Config struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token,omitempty"`
	FolderID     string `json:"folder_id,omitempty"`
}

// Client talks to Google. The base addresses are replaced by tests.
type Client struct {
	HTTP  *http.Client
	OAuth string
	API   string
	Now   func() time.Time
	Sleep func(context.Context, time.Duration) error
}

// New returns a client for Google's servers.
func New() *Client {
	return &Client{
		HTTP:  &http.Client{},
		OAuth: "https://oauth2.googleapis.com",
		API:   "https://www.googleapis.com",
		Now:   time.Now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}
}

// Load reads the configuration file.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// Save writes the configuration, readable by its owner only.
func Save(path string, c *Config) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".drive-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Google answered %d %s", e.status, strings.TrimSpace(e.code+" "+e.msg))
}

// do sends a request and decodes a JSON answer into out (when not nil).
func (c *Client) do(req *http.Request, out any) (http.Header, error) {
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		e := &apiError{status: res.StatusCode}
		var oauth struct {
			Error json.RawMessage `json:"error"`
			Desc  string          `json:"error_description"`
		}
		if json.Unmarshal(body, &oauth) == nil {
			var code string
			var nested struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(oauth.Error, &code) == nil {
				e.code, e.msg = code, oauth.Desc
			} else if json.Unmarshal(oauth.Error, &nested) == nil {
				e.msg = nested.Message
			}
		}
		return res.Header, e
	}
	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return nil, fmt.Errorf("unexpected answer from Google: %w", err)
		}
	}
	return res.Header, nil
}

func (c *Client) form(ctx context.Context, path string, values url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.OAuth+path, strings.NewReader(values.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, err = c.do(req, out)
	return err
}

// Connect runs the device flow: show tells the user where to go and which
// code to type; Connect then waits for them and fills in the refresh token.
func (c *Client) Connect(ctx context.Context, cfg *Config, show func(verificationURL, code string)) error {
	var dev struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURL string `json:"verification_url"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
	}
	if err := c.form(ctx, "/device/code", url.Values{"client_id": {cfg.ClientID}, "scope": {scope}}, &dev); err != nil {
		return err
	}
	if dev.DeviceCode == "" || dev.UserCode == "" {
		return errors.New("Google returned no device code")
	}
	show(dev.VerificationURL, dev.UserCode)
	wait := time.Duration(max(dev.Interval, 5)) * time.Second
	deadline := c.Now().Add(time.Duration(dev.ExpiresIn) * time.Second)
	for c.Now().Before(deadline) {
		if err := c.Sleep(ctx, wait); err != nil {
			return err
		}
		var tok struct {
			RefreshToken string `json:"refresh_token"`
		}
		err := c.form(ctx, "/token", url.Values{
			"client_id": {cfg.ClientID}, "client_secret": {cfg.ClientSecret}, "device_code": {dev.DeviceCode},
			"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"},
		}, &tok)
		var api *apiError
		switch {
		case err == nil:
			if tok.RefreshToken == "" {
				return errors.New("Google returned no refresh token")
			}
			cfg.RefreshToken = tok.RefreshToken
			return nil
		case errors.As(err, &api) && api.code == "authorization_pending":
		case errors.As(err, &api) && api.code == "slow_down":
			wait += 5 * time.Second
		case errors.As(err, &api) && api.code == "access_denied":
			return errors.New("access was refused on the Google page")
		default:
			return err
		}
	}
	return errors.New("the code expired; run the command again")
}

// session is a signed-in client for one run.
type session struct {
	c     *Client
	token string
}

func (c *Client) signIn(ctx context.Context, cfg *Config) (*session, error) {
	if cfg.RefreshToken == "" {
		return nil, errors.New("Google Drive is not connected")
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	err := c.form(ctx, "/token", url.Values{
		"client_id": {cfg.ClientID}, "client_secret": {cfg.ClientSecret},
		"refresh_token": {cfg.RefreshToken}, "grant_type": {"refresh_token"},
	}, &tok)
	var api *apiError
	if errors.As(err, &api) && api.code == "invalid_grant" {
		return nil, errors.New("Google no longer accepts the saved sign-in; connect again (and publish the app: in Testing it expires after 7 days)")
	}
	if err != nil {
		return nil, err
	}
	if tok.AccessToken == "" {
		return nil, errors.New("Google returned no access token")
	}
	return &session{c: c, token: tok.AccessToken}, nil
}

func (s *session) request(ctx context.Context, method, u string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	return req, nil
}

func (s *session) json(ctx context.Context, method, path string, in, out any) (http.Header, error) {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = strings.NewReader(string(raw))
	}
	req, err := s.request(ctx, method, s.c.API+path, body)
	if err != nil {
		return nil, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	}
	return s.c.do(req, out)
}

// folder returns the backup folder, creating it when it is missing or was
// moved to the trash.
func (s *session) folder(ctx context.Context, cfg *Config) (string, error) {
	if cfg.FolderID != "" {
		var f struct {
			ID      string `json:"id"`
			Trashed bool   `json:"trashed"`
		}
		_, err := s.json(ctx, http.MethodGet, "/drive/v3/files/"+url.PathEscape(cfg.FolderID)+"?fields=id,trashed", nil, &f)
		var api *apiError
		switch {
		case err == nil && !f.Trashed:
			return cfg.FolderID, nil
		case err != nil && !(errors.As(err, &api) && api.status == http.StatusNotFound):
			return "", err
		}
	}
	var f struct {
		ID string `json:"id"`
	}
	if _, err := s.json(ctx, http.MethodPost, "/drive/v3/files?fields=id", map[string]any{"name": folderName, "mimeType": folderType}, &f); err != nil {
		return "", fmt.Errorf("create the folder: %w", err)
	}
	if f.ID == "" {
		return "", errors.New("Google returned no folder id")
	}
	cfg.FolderID = f.ID
	return f.ID, nil
}

// Upload stores the file in the backup folder and reports the size Google
// holds. cfg.FolderID may change and should be saved afterwards.
func (c *Client) Upload(ctx context.Context, cfg *Config, path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	s, err := c.signIn(ctx, cfg)
	if err != nil {
		return 0, err
	}
	folder, err := s.folder(ctx, cfg)
	if err != nil {
		return 0, err
	}
	meta, err := json.Marshal(map[string]any{"name": filepath.Base(path), "parents": []string{folder}})
	if err != nil {
		return 0, err
	}
	start, err := s.request(ctx, http.MethodPost, c.API+"/upload/drive/v3/files?uploadType=resumable&fields=id,size", strings.NewReader(string(meta)))
	if err != nil {
		return 0, err
	}
	start.Header.Set("Content-Type", "application/json; charset=UTF-8")
	start.Header.Set("X-Upload-Content-Type", "application/octet-stream")
	start.Header.Set("X-Upload-Content-Length", strconv.FormatInt(info.Size(), 10))
	header, err := c.do(start, nil)
	if err != nil {
		return 0, fmt.Errorf("start the upload: %w", err)
	}
	location := header.Get("Location")
	if !strings.HasPrefix(location, c.API+"/") {
		return 0, errors.New("Google returned no upload address")
	}
	put, err := s.request(ctx, http.MethodPut, location, f)
	if err != nil {
		return 0, err
	}
	put.ContentLength = info.Size()
	put.Header.Set("Content-Type", "application/octet-stream")
	var out struct {
		ID   string `json:"id"`
		Size string `json:"size"`
	}
	if _, err := c.do(put, &out); err != nil {
		return 0, fmt.Errorf("upload: %w", err)
	}
	stored, err := strconv.ParseInt(out.Size, 10, 64)
	if out.ID == "" || err != nil || stored != info.Size() {
		return 0, fmt.Errorf("Google holds %q bytes of %d; the upload is incomplete", out.Size, info.Size())
	}
	return stored, nil
}

type remoteFile struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Created time.Time `json:"createdTime"`
}

// Prune deletes backups older than 30 days from the folder, keeping at least
// the newest 7, and returns how many it deleted.
func (c *Client) Prune(ctx context.Context, cfg *Config) (int, error) {
	s, err := c.signIn(ctx, cfg)
	if err != nil {
		return 0, err
	}
	folder, err := s.folder(ctx, cfg)
	if err != nil {
		return 0, err
	}
	var files []remoteFile
	page := ""
	for {
		q := url.Values{
			"q":        {"'" + strings.ReplaceAll(folder, "'", "") + "' in parents and trashed=false"},
			"fields":   {"nextPageToken,files(id,name,createdTime)"},
			"pageSize": {"100"},
		}
		if page != "" {
			q.Set("pageToken", page)
		}
		var out struct {
			Next  string       `json:"nextPageToken"`
			Files []remoteFile `json:"files"`
		}
		if _, err := s.json(ctx, http.MethodGet, "/drive/v3/files?"+q.Encode(), nil, &out); err != nil {
			return 0, err
		}
		for _, f := range out.Files {
			if strings.HasPrefix(f.Name, "arvedeploy-backup-") {
				files = append(files, f)
			}
		}
		if page = out.Next; page == "" {
			break
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Created.After(files[j].Created) })
	deleted := 0
	for i, f := range files {
		if i < keepLast || c.Now().Sub(f.Created) < keepFor {
			continue
		}
		if _, err := s.json(ctx, http.MethodDelete, "/drive/v3/files/"+url.PathEscape(f.ID), nil, nil); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}
