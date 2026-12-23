package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/github"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
)

// GitHub gives an hour to finish the manifest flow.
const manifestStateTTL = time.Hour

const githubAppHelper = "/usr/local/sbin/arvedeploy-github"

var validOriginHost = regexp.MustCompile(`^[A-Za-z0-9.\-]+(:[0-9]{1,5})?$|^\[[0-9A-Fa-f:.]+\](:[0-9]{1,5})?$`)

// panelOrigin is the address GitHub must send the browser and webhooks back
// to: ARVEDEPLOY_PUBLIC_URL, else the Origin of this same-origin request (the
// panel as the owner opened it, e.g. http://IP:PORT).
func (s *Server) panelOrigin(r *http.Request) (string, error) {
	if base := s.Cfg.BaseURL(); base != "" {
		return strings.TrimRight(base, "/"), nil
	}
	origin := r.Header.Get("Origin")
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || !validOriginHost.MatchString(u.Host) {
		return "", errors.New("cannot determine the panel address; set ARVEDEPLOY_PUBLIC_URL")
	}
	return u.Scheme + "://" + u.Host, nil
}

type manifestStartRequest struct {
	Organization string `json:"organization"`
}

// handleGitHubManifestStart returns the GitHub form URL and manifest. The
// dashboard posts them to GitHub, where the owner clicks "Create GitHub App".
func (s *Server) handleGitHubManifestStart(w http.ResponseWriter, r *http.Request) {
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if s.GitHubApp != nil {
		writeError(w, http.StatusConflict, "GitHub App is already configured")
		return
	}
	var req manifestStartRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	org := strings.TrimSpace(strings.TrimPrefix(req.Organization, "@"))
	origin, err := s.panelOrigin(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	state, err := crypto.RandomHex(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start")
		return
	}
	formURL, err := github.NewAppURL(org, state)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	suffix, err := crypto.RandomHex(3)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start")
		return
	}
	manifest, err := github.ManifestJSON(github.NewAppManifest("arvedeploy-"+suffix, origin))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start")
		return
	}
	now := time.Now().UTC()
	_ = s.Store.DeleteExpiredAuthFlows(r.Context(), now)
	if err := s.Store.CreateAuthFlow(r.Context(), &models.AuthFlow{
		IDHash: hashFlowID(state), Kind: models.AuthFlowAppManifest, UserID: actorID,
		Payload: []byte(origin), ExpiresAt: now.Add(manifestStateTTL), CreatedAt: now,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": formURL, "manifest": manifest})
}

// handleGitHubManifestCallback is the manifest redirect URL. It turns the
// one-time code into the app's credentials, stores them through the root
// helper and lets the services restart with the new app.
func (s *Server) handleGitHubManifestCallback(w http.ResponseWriter, r *http.Request) {
	done := func(result string) {
		http.Redirect(w, r, "/?github_install="+url.QueryEscape(result), http.StatusFound)
	}
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		done("forbidden")
		return
	}
	if s.GitHubApp != nil {
		done("app_exists")
		return
	}
	q := r.URL.Query()
	state, code := q.Get("state"), q.Get("code")
	if state == "" || code == "" {
		done("invalid_state")
		return
	}
	flow, err := s.Store.ConsumeAuthFlow(r.Context(), hashFlowID(state), models.AuthFlowAppManifest)
	if err != nil || flow.UserID != actorID {
		done("invalid_state")
		return
	}
	origin := string(flow.Payload)
	app, err := s.GitHub.ConvertManifest(r.Context(), code)
	if err != nil {
		s.Logger.Warn("github app manifest conversion failed", "error", err)
		done("manifest_failed")
		return
	}
	if err := s.applyGitHubApp(r.Context(), githubAppHelperInput(app, origin)); err != nil {
		s.Logger.Error("storing the new GitHub App failed", "app_id", app.ID, "slug", app.Slug, "error", err)
		done("apply_failed")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "github.app_create",
		ResourceType: "github_app", ResourceID: strconv.FormatInt(app.ID, 10),
		MetadataJSON: fmt.Sprintf(`{"slug":%q,"owner":%q}`, app.Slug, app.Owner.Login), CreatedAt: time.Now().UTC(),
	})
	done("app_created")
}

// githubAppHelperInput is the KEY=VALUE input of "arvedeploy-github apply".
// Every value was validated to contain no spaces, quotes or newlines; the
// private key is base64 encoded.
func githubAppHelperInput(app *github.ManifestApp, origin string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "APP_ID=%d\n", app.ID)
	fmt.Fprintf(&b, "APP_SLUG=%s\n", app.Slug)
	fmt.Fprintf(&b, "CLIENT_ID=%s\n", app.ClientID)
	fmt.Fprintf(&b, "CLIENT_SECRET=%s\n", app.ClientSecret)
	fmt.Fprintf(&b, "APP_WEBHOOK_SECRET=%s\n", app.WebhookSecret)
	fmt.Fprintf(&b, "PUBLIC_URL=%s\n", origin)
	if app.Owner.Type == "User" && app.Owner.Login != "" && app.Owner.ID > 0 {
		// Pinned to the account ID: usernames can change hands.
		fmt.Fprintf(&b, "ALLOW_LOGIN=%s:%d\n", app.Owner.Login, app.Owner.ID)
	}
	fmt.Fprintf(&b, "PEM_B64=%s\n", base64.StdEncoding.EncodeToString([]byte(app.PEM)))
	return b.Bytes()
}

func (s *Server) applyGitHubApp(ctx context.Context, input []byte) error {
	if s.ApplyGitHubApp != nil {
		return s.ApplyGitHubApp(ctx, input)
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if s.Cfg.RuntimeUseSudo {
		cmd = exec.CommandContext(ctx, "sudo", "-n", githubAppHelper, "apply")
	} else {
		cmd = exec.CommandContext(ctx, githubAppHelper, "apply")
	}
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
