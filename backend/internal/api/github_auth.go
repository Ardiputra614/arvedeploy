package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/github"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

const (
	oauthStateCookie = "arvedeploy_oauth_state"
	webLoginTTL      = 10 * time.Minute
	installStateTTL  = 30 * time.Minute
)

var (
	errGitHubLoginNotAllowed = errors.New("this GitHub account is not allowed to sign in")
	errUserDisabled          = errors.New("account is disabled")
)

func hashFlowID(id string) string {
	sum := sha256.Sum256([]byte("arvedeploy-auth-flow:" + id))
	return hex.EncodeToString(sum[:])
}

// githubWebLoginEnabled reports whether the redirect (authorization code)
// login is usable: it needs the client secret and a public origin.
func (s *Server) githubWebLoginEnabled() bool {
	return s.GitHubLogin != nil && s.GitHubLogin.ClientSecret != "" && s.Cfg.BaseURL() != ""
}

func (s *Server) githubDeviceLoginEnabled() bool {
	return s.GitHubLogin != nil && s.GitHubLogin.ClientID != ""
}

func (s *Server) githubCallbackURL() string {
	return s.Cfg.BaseURL() + "/api/v1/auth/github/callback"
}

// handleAuthProviders tells the login page which sign-in options exist.
func (s *Server) handleAuthProviders(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"password": true,
		"github": map[string]bool{
			"web":    s.githubWebLoginEnabled(),
			"device": s.githubDeviceLoginEnabled(),
		},
	})
}

// handleGitHubWebLogin starts the redirect login. The state is single-use,
// stored server-side, and bound to this browser with a short-lived cookie so
// an attacker cannot log a victim into the attacker's account (login CSRF).
func (s *Server) handleGitHubWebLogin(w http.ResponseWriter, r *http.Request) {
	if !s.LoginLimit.Allow(s.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}
	if !s.githubWebLoginEnabled() {
		writeError(w, http.StatusNotFound, "GitHub web login is not configured")
		return
	}
	state, err := crypto.RandomHex(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start login")
		return
	}
	now := time.Now().UTC()
	_ = s.Store.DeleteExpiredAuthFlows(r.Context(), now)
	if err := s.Store.CreateAuthFlow(r.Context(), &models.AuthFlow{
		IDHash: hashFlowID(state), Kind: models.AuthFlowWebLogin, ExpiresAt: now.Add(webLoginTTL), CreatedAt: now,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start login")
		return
	}
	authURL, err := s.GitHubLogin.AuthorizeURL(state, s.githubCallbackURL())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start login")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookie,
		Value:    state,
		Path:     "/api/v1/auth/github",
		HttpOnly: true,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(webLoginTTL.Seconds()),
	})
	http.Redirect(w, r, authURL, http.StatusFound)
}

// handleGitHubWebCallback finishes the redirect login. Errors redirect back to
// the dashboard with a short code instead of rendering JSON in the browser.
func (s *Server) handleGitHubWebCallback(w http.ResponseWriter, r *http.Request) {
	fail := func(code string) {
		http.SetCookie(w, &http.Cookie{Name: oauthStateCookie, Value: "", Path: "/api/v1/auth/github", MaxAge: -1, HttpOnly: true})
		http.Redirect(w, r, "/?login_error="+url.QueryEscape(code), http.StatusFound)
	}
	if !s.LoginLimit.Allow(s.clientIP(r)) {
		fail("rate_limited")
		return
	}
	if !s.githubWebLoginEnabled() {
		fail("not_configured")
		return
	}
	q := r.URL.Query()
	if q.Get("error") != "" {
		fail("denied")
		return
	}
	state := q.Get("state")
	c, err := r.Cookie(oauthStateCookie)
	if state == "" || err != nil || c.Value == "" || len(c.Value) != len(state) || c.Value != state {
		fail("invalid_state")
		return
	}
	if _, err := s.Store.ConsumeAuthFlow(r.Context(), hashFlowID(state), models.AuthFlowWebLogin); err != nil {
		fail("invalid_state")
		return
	}
	token, err := s.GitHubLogin.ExchangeCode(r.Context(), q.Get("code"), s.githubCallbackURL())
	if err != nil {
		s.Logger.Warn("github code exchange failed", "error", err)
		fail("exchange_failed")
		return
	}
	user, err := s.signInGitHubUser(r.Context(), token)
	if err != nil {
		fail(loginErrorCode(err))
		return
	}
	if _, err := s.startSession(w, r, user, "github_web"); err != nil {
		fail("session_failed")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oauthStateCookie, Value: "", Path: "/api/v1/auth/github", MaxAge: -1, HttpOnly: true})
	http.Redirect(w, r, "/", http.StatusFound)
}

func loginErrorCode(err error) string {
	switch {
	case errors.Is(err, errGitHubLoginNotAllowed):
		return "not_allowed"
	case errors.Is(err, errUserDisabled):
		return "disabled"
	default:
		return "github_error"
	}
}

type devicePayload struct {
	DeviceCode string `json:"device_code"`
	Interval   int    `json:"interval"`
}

// handleGitHubDeviceStart begins the device flow (github.com/login/device).
// The device code is a bearer secret, so it is encrypted at rest and the
// browser only gets an opaque login_id.
func (s *Server) handleGitHubDeviceStart(w http.ResponseWriter, r *http.Request) {
	if !s.LoginLimit.Allow(s.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}
	if !s.githubDeviceLoginEnabled() {
		writeError(w, http.StatusNotFound, "GitHub device login is not configured")
		return
	}
	dc, err := s.GitHubLogin.StartDeviceFlow(r.Context())
	if err != nil {
		s.Logger.Warn("github device flow start failed", "error", err)
		writeError(w, http.StatusBadGateway, "GitHub did not start the device login; check that Device Flow is enabled for the GitHub App")
		return
	}
	interval := dc.Interval
	if interval <= 0 {
		interval = 5
	}
	expiresIn := dc.ExpiresIn
	if expiresIn <= 0 || expiresIn > 900 {
		expiresIn = 900
	}
	payload, _ := json.Marshal(devicePayload{DeviceCode: dc.DeviceCode, Interval: interval})
	sealed, err := crypto.EncryptAESGCM(s.MasterKey, payload)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start login")
		return
	}
	loginID, err := crypto.RandomHex(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start login")
		return
	}
	now := time.Now().UTC()
	_ = s.Store.DeleteExpiredAuthFlows(r.Context(), now)
	if err := s.Store.CreateAuthFlow(r.Context(), &models.AuthFlow{
		IDHash: hashFlowID(loginID), Kind: models.AuthFlowDeviceLogin, Payload: sealed,
		ExpiresAt: now.Add(time.Duration(expiresIn) * time.Second), CreatedAt: now,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start login")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"login_id":         loginID,
		"user_code":        dc.UserCode,
		"verification_uri": dc.VerificationURI,
		"expires_in":       expiresIn,
		"interval":         interval,
	})
}

// handleGitHubDevicePoll makes one token attempt per call. The client calls it
// every `interval` seconds until it returns status "authorized".
func (s *Server) handleGitHubDevicePoll(w http.ResponseWriter, r *http.Request) {
	if !s.DeviceLimit.Allow(s.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}
	if !s.githubDeviceLoginEnabled() {
		writeError(w, http.StatusNotFound, "GitHub device login is not configured")
		return
	}
	var req struct {
		LoginID string `json:"login_id"`
	}
	if err := decodeJSON(r, &req, 1024); err != nil || len(req.LoginID) != 64 {
		writeError(w, http.StatusBadRequest, "invalid login_id")
		return
	}
	idHash := hashFlowID(req.LoginID)
	flow, err := s.Store.GetAuthFlow(r.Context(), idHash, models.AuthFlowDeviceLogin)
	if err != nil {
		writeError(w, http.StatusGone, "login expired; start again")
		return
	}
	plain, err := crypto.DecryptAESGCM(s.MasterKey, flow.Payload)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "login state is unreadable")
		return
	}
	var payload devicePayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		writeError(w, http.StatusInternalServerError, "login state is unreadable")
		return
	}
	token, err := s.GitHubLogin.ExchangeDeviceCode(r.Context(), payload.DeviceCode)
	switch {
	case errors.Is(err, github.ErrAuthorizationPending):
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "pending", "interval": payload.Interval})
		return
	case errors.Is(err, github.ErrSlowDown):
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "slow_down", "interval": payload.Interval + 5})
		return
	case errors.Is(err, github.ErrAccessDenied):
		_, _ = s.Store.ConsumeAuthFlow(r.Context(), idHash, models.AuthFlowDeviceLogin)
		writeError(w, http.StatusForbidden, "login was cancelled on GitHub")
		return
	case errors.Is(err, github.ErrDeviceCodeExpired):
		_, _ = s.Store.ConsumeAuthFlow(r.Context(), idHash, models.AuthFlowDeviceLogin)
		writeError(w, http.StatusGone, "login expired; start again")
		return
	case err != nil:
		s.Logger.Warn("github device token exchange failed", "error", err)
		writeError(w, http.StatusBadGateway, "GitHub login failed")
		return
	}
	// Consume before creating a session so two concurrent polls cannot both log in.
	if _, err := s.Store.ConsumeAuthFlow(r.Context(), idHash, models.AuthFlowDeviceLogin); err != nil {
		writeError(w, http.StatusConflict, "login already completed")
		return
	}
	user, err := s.signInGitHubUser(r.Context(), token)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, errGitHubLoginNotAllowed) || errors.Is(err, errUserDisabled) {
			status = http.StatusForbidden
		}
		writeError(w, status, err.Error())
		return
	}
	csrf, err := s.startSession(w, r, user, "github_device")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create session")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "authorized", "user": user, "csrf_token": csrf})
}

// signInGitHubUser maps a GitHub user token to an ARVEDEPLOY user. Accounts
// are matched by numeric GitHub id. A new account is created only for logins
// listed in ARVEDEPLOY_GITHUB_ALLOWED_LOGINS, and never for a username an
// existing account already had; it receives the global owner role. Email addresses are never used to link accounts.
func (s *Server) signInGitHubUser(ctx context.Context, userToken string) (*models.User, error) {
	gh, err := s.githubClient().CurrentUser(ctx, userToken)
	if err != nil {
		return nil, fmt.Errorf("read GitHub account: %w", err)
	}
	user, err := s.Store.GetUserByGitHubID(ctx, gh.ID)
	if err == nil {
		if user.Status != "active" {
			return nil, errUserDisabled
		}
		return user, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	allowed := s.Cfg.GitHubLoginAllowed(gh.Login, gh.ID)
	if allowed {
		// The username belongs to an existing account with another ID: it was
		// given up on GitHub and taken by someone else.
		if _, err := s.Store.GetUserByGitHubLogin(ctx, gh.Login); err == nil {
			allowed = false
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	if !allowed {
		audID, _ := crypto.RandomHex(8)
		_ = s.Store.RecordAudit(ctx, &models.AuditLog{
			ID: "aud_" + audID, ActorID: "-", Action: "auth.github_login_rejected",
			ResourceType: "github_user", ResourceID: strconv.FormatInt(gh.ID, 10),
			MetadataJSON: fmt.Sprintf(`{"login":%q}`, gh.Login), CreatedAt: time.Now().UTC(),
		})
		return nil, errGitHubLoginNotAllowed
	}
	idHex, err := crypto.RandomHex(8)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	user = &models.User{
		ID:          "usr_" + idHex,
		Email:       fmt.Sprintf("%d+%s@users.noreply.github.com", gh.ID, strings.ToLower(gh.Login)),
		Status:      "active",
		GitHubID:    gh.ID,
		GitHubLogin: gh.Login,
		CreatedAt:   now,
	}
	if err := s.Store.CreateUser(ctx, user); err != nil {
		// A concurrent first login may have created the user already.
		if existing, getErr := s.Store.GetUserByGitHubID(ctx, gh.ID); getErr == nil {
			return existing, nil
		}
		return nil, err
	}
	if err := s.Store.AddMembership(ctx, &models.Membership{
		ID: "mem_" + idHex, UserID: user.ID, Role: models.RoleOwner, ScopeType: "global", CreatedAt: now,
	}); err != nil {
		return nil, err
	}
	_ = s.Store.RecordAudit(ctx, &models.AuditLog{
		ID: "aud_" + idHex, ActorID: user.ID, Action: "user.create_github",
		ResourceType: "user", ResourceID: user.ID,
		MetadataJSON: fmt.Sprintf(`{"login":%q,"github_id":%d}`, gh.Login, gh.ID), CreatedAt: now,
	})
	return user, nil
}

// --- GitHub App installation ---

func (s *Server) handleGitHubAppStatus(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authorize(r, rbac.PermServerManage, ""); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if s.GitHubApp == nil {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false, "installations": []any{}})
		return
	}
	installs, err := s.Store.ListGitHubInstallations(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list installations")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"configured":    true,
		"slug":          s.GitHubApp.Slug,
		"installations": installs,
	})
}

// handleGitHubAppInstall returns the GitHub URL that installs the app on an
// account or organization. The state is bound to the current user.
func (s *Server) handleGitHubAppInstall(w http.ResponseWriter, r *http.Request) {
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if s.GitHubApp == nil {
		writeError(w, http.StatusNotFound, "GitHub App is not configured")
		return
	}
	state, err := crypto.RandomHex(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start installation")
		return
	}
	now := time.Now().UTC()
	if err := s.Store.CreateAuthFlow(r.Context(), &models.AuthFlow{
		IDHash: hashFlowID(state), Kind: models.AuthFlowAppInstall, UserID: actorID,
		ExpiresAt: now.Add(installStateTTL), CreatedAt: now,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start installation")
		return
	}
	installURL, err := s.GitHubApp.InstallURL(state)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": installURL})
}

// handleGitHubAppSetup is the GitHub App "Setup URL". GitHub redirects the
// browser here after installation with installation_id and our state.
func (s *Server) handleGitHubAppSetup(w http.ResponseWriter, r *http.Request) {
	done := func(result string) {
		http.Redirect(w, r, "/?github_install="+url.QueryEscape(result), http.StatusFound)
	}
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		done("forbidden")
		return
	}
	if s.GitHubApp == nil {
		done("not_configured")
		return
	}
	q := r.URL.Query()
	switch q.Get("setup_action") {
	case "request":
		// An organization member requested installation; an org owner must approve it.
		done("requested")
		return
	case "update":
		// Repository access changed on GitHub; nothing to link. Repo lists are
		// always read live from GitHub, so the change is already visible.
		done("updated")
		return
	}
	state := q.Get("state")
	if state == "" {
		done("invalid_state")
		return
	}
	flow, err := s.Store.ConsumeAuthFlow(r.Context(), hashFlowID(state), models.AuthFlowAppInstall)
	if err != nil || flow.UserID != actorID {
		done("invalid_state")
		return
	}
	installationID, err := strconv.ParseInt(q.Get("installation_id"), 10, 64)
	if err != nil || installationID <= 0 {
		done("invalid_installation")
		return
	}
	// Confirm with GitHub that this installation belongs to our app.
	inst, err := s.GitHubApp.GetInstallation(r.Context(), installationID)
	if err != nil {
		s.Logger.Warn("github installation lookup failed", "installation_id", installationID, "error", err)
		done("invalid_installation")
		return
	}
	if err := s.Store.SaveGitHubInstallation(r.Context(), &models.GitHubInstallation{
		ID: inst.ID, AccountLogin: inst.Account.Login, AccountType: inst.Account.Type, CreatedBy: actorID,
	}); err != nil {
		done("save_failed")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "github.app_install",
		ResourceType: "github_installation", ResourceID: strconv.FormatInt(inst.ID, 10),
		MetadataJSON: fmt.Sprintf(`{"account":%q}`, inst.Account.Login), CreatedAt: time.Now().UTC(),
	})
	done("ok")
}

// handleGitHubAppSync links installations that already exist on GitHub (for
// example the app was installed before ARVEDEPLOY was configured).
func (s *Server) handleGitHubAppSync(w http.ResponseWriter, r *http.Request) {
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if s.GitHubApp == nil {
		writeError(w, http.StatusNotFound, "GitHub App is not configured")
		return
	}
	remote, err := s.GitHubApp.ListInstallations(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to list GitHub App installations: "+err.Error())
		return
	}
	for _, inst := range remote {
		if err := s.Store.SaveGitHubInstallation(r.Context(), &models.GitHubInstallation{
			ID: inst.ID, AccountLogin: inst.Account.Login, AccountType: inst.Account.Type, CreatedBy: actorID,
		}); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to save installation")
			return
		}
	}
	installs, err := s.Store.ListGitHubInstallations(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list installations")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"installations": installs})
}

func (s *Server) handleGitHubAppUnlink(w http.ResponseWriter, r *http.Request) {
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	id, err := strconv.ParseInt(r.PathValue("installation_id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid installation id")
		return
	}
	if err := s.Store.DeleteGitHubInstallation(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to unlink installation")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "github.app_unlink",
		ResourceType: "github_installation", ResourceID: strconv.FormatInt(id, 10), MetadataJSON: "{}", CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]any{"unlinked": id})
}

// repoWithInstallation is a repository plus the installation that grants it.
type repoWithInstallation struct {
	github.Repo
	InstallationID int64  `json:"installation_id,omitempty"`
	Account        string `json:"account,omitempty"`
}

// listAppRepos lists repositories across every linked installation.
func (s *Server) listAppRepos(ctx context.Context) ([]repoWithInstallation, error) {
	installs, err := s.Store.ListGitHubInstallations(ctx)
	if err != nil {
		return nil, err
	}
	out := []repoWithInstallation{}
	for _, inst := range installs {
		repos, err := s.GitHubApp.InstallationRepos(ctx, inst.ID)
		if err != nil {
			return nil, fmt.Errorf("installation %s: %w", inst.AccountLogin, err)
		}
		for _, repo := range repos {
			out = append(out, repoWithInstallation{Repo: repo, InstallationID: inst.ID, Account: inst.AccountLogin})
		}
	}
	return out, nil
}

// installationToken mints a token for a linked installation only.
func (s *Server) installationToken(ctx context.Context, installationID int64) (string, error) {
	if s.GitHubApp == nil {
		return "", errors.New("GitHub App is not configured")
	}
	if _, err := s.Store.GetGitHubInstallation(ctx, installationID); err != nil {
		return "", fmt.Errorf("installation %d is not linked: %w", installationID, err)
	}
	token, _, err := s.GitHubApp.InstallationToken(ctx, installationID)
	return token, err
}

// resolveInstallationForRepo picks the linked installation for owner/name
// when the client did not send one: the installation on the repo owner.
func (s *Server) resolveInstallationForRepo(ctx context.Context, repoFullName string) int64 {
	if s.GitHubApp == nil || repoFullName == "" {
		return 0
	}
	owner, _, _ := strings.Cut(repoFullName, "/")
	installs, err := s.Store.ListGitHubInstallations(ctx)
	if err != nil {
		return 0
	}
	for _, inst := range installs {
		if strings.EqualFold(inst.AccountLogin, owner) {
			return inst.ID
		}
	}
	return 0
}
