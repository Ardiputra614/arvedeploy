package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/arvedeploy/arvedeploy/internal/access"
	"github.com/arvedeploy/arvedeploy/internal/toolchain"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/arvedeploy/arvedeploy/internal/acme"
	"github.com/arvedeploy/arvedeploy/internal/admission"
	"github.com/arvedeploy/arvedeploy/internal/artifact"
	"github.com/arvedeploy/arvedeploy/internal/build"
	"github.com/arvedeploy/arvedeploy/internal/config"
	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/dbinfo"
	"github.com/arvedeploy/arvedeploy/internal/github"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/nginx"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/runtimever"
	"github.com/arvedeploy/arvedeploy/internal/store"
	"github.com/arvedeploy/arvedeploy/internal/traffic"
)

type Server struct {
	Cfg        *config.Config
	Store      store.Store
	Sessions   *SessionManager
	LoginLimit *RateLimiter
	// PasswordFails and CodeFails count failed logins per account, whatever
	// address they come from. Only someone who already knows the password can
	// add to CodeFails.
	PasswordFails *RateLimiter
	CodeFails     *RateLimiter
	HookLimit     *RateLimiter
	Metrics       admission.MetricsProvider
	Logger        *slog.Logger
	MasterKey     []byte
	Runtime       *runtime.Manager
	Switcher      TrafficSwitcher
	CertIssuer    CertIssuer
	// Toolchains reports and installs Go/Node.js/PHP; nil disables the API.
	Toolchains *toolchain.Manager
	// InspectDB reads a database's size and status; nil connects to it.
	InspectDB func(context.Context, dbinfo.Target) dbinfo.Result
	// pg replaces the PostgreSQL programs behind database jobs (tests).
	pg        *dbOps
	dbJobMu   sync.Mutex
	dbJobs    map[string]*dbJob
	dbJobWait sync.WaitGroup
	GitHub    *github.Client
	// GitHubApp is nil unless ARVEDEPLOY_GITHUB_APP_* is configured.
	GitHubApp *github.App
	// GitHubLogin is nil unless ARVEDEPLOY_GITHUB_CLIENT_ID is configured.
	GitHubLogin *github.Login
	DeviceLimit *RateLimiter
	// GitHubActions verifies the identity tokens of GitHub Actions jobs and
	// Versions chooses the toolchains they build with; ciMu serialises opening
	// a deployment that waits for such a build.
	GitHubActions *github.ActionsVerifier
	// Access checks logins when the panel is behind Cloudflare Access.
	Access   *access.Verifier
	Versions *runtimever.Resolver
	ciMu     sync.Mutex
	// ApplyGitHubApp stores a GitHub App created from the dashboard and
	// restarts the services; nil uses the root helper arvedeploy-github.
	ApplyGitHubApp func(ctx context.Context, input []byte) error
	// Files runs the file-manager helper; nil uses "sudo arvedeploy-api files".
	Files FilesRunner
	// Terminal builds the project shell for the dashboard terminal; nil uses
	// Runtime. Terminals tracks open sessions (created on first use).
	Terminal   TerminalStarter
	Terminals  *TerminalRegistry
	termOnce   sync.Once
	termLimits *terminalLimits
	// tlsIssuing holds the "Buat HTTPS" request in progress (domain ID ->
	// start time). certbot runs one at a time, and the dashboard shows the
	// loading state from it, also after a page reload.
	tlsMu      sync.Mutex
	tlsIssuing map[string]time.Time
}

// errTLSBusy is returned while another certificate request is running.
const errTLSBusy = "a certificate request is already running; wait until it finishes"

// startTLSIssue marks domainID as being issued. It returns false while any
// certificate request is running.
func (s *Server) startTLSIssue(domainID string) bool {
	s.tlsMu.Lock()
	defer s.tlsMu.Unlock()
	if len(s.tlsIssuing) > 0 {
		return false
	}
	if s.tlsIssuing == nil {
		s.tlsIssuing = map[string]time.Time{}
	}
	s.tlsIssuing[domainID] = time.Now()
	return true
}

func (s *Server) finishTLSIssue(domainID string) {
	s.tlsMu.Lock()
	defer s.tlsMu.Unlock()
	delete(s.tlsIssuing, domainID)
}

// tlsIssuingSince reports when the running request for domainID started.
func (s *Server) tlsIssuingSince(domainID string) (time.Time, bool) {
	s.tlsMu.Lock()
	defer s.tlsMu.Unlock()
	t, ok := s.tlsIssuing[domainID]
	return t, ok
}

// domainView is a domain as the dashboard sees it: the stored row plus
// whether a "Buat HTTPS" request for it is running right now.
type domainView struct {
	models.Domain
	Issuing           bool  `json:"issuing,omitempty"`
	IssuingForSeconds int64 `json:"issuing_for_seconds,omitempty"`
}

// TrafficSwitcher applies the runtime-side traffic change for a release. It is
// implemented by traffic.Switcher and injected by cmd/arvedeploy-api.
type TrafficSwitcher interface {
	Switch(ctx context.Context, project *models.Project, candidate *models.Release) error
	Revert(ctx context.Context, project *models.Project, previous *models.Release) error
	// RemoveDomain removes the nginx site for a single hostname.
	RemoveDomain(ctx context.Context, project *models.Project, hostname string) error
}

// CertIssuer requests and reports TLS certificates for a hostname.
type CertIssuer interface {
	Issue(ctx context.Context, hostname string) (time.Time, error)
}

var (
	slugRegex      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	envKeyRegex    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	commitSHARegex = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
	digestRegex    = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)
	repoNameRegex  = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	branchRegex    = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,250}$`)
)

// maxManifestBytes bounds the multipart manifest form value. The manifest is a
// small JSON document; rejecting oversized values prevents a client from using
// the form parser's memory/disk budget as an unauthenticated DoS vector.
const maxManifestBytes = 64 << 10

// maxMultipartMemory is intentionally much smaller than the artifact limit so
// large uploads spill to bounded temp files instead of consuming hundreds of
// megabytes of RAM on a 2 GB host.
const maxMultipartMemory = 8 << 20

var allowedProjectStatuses = map[string]bool{
	"created": true, "configured": true, "ready": true, "deploying": true,
	"active": true, "paused": true, "archived": true, "degraded": true,
}

func validateBranch(branch string) error {
	if branch == "" || !branchRegex.MatchString(branch) || strings.Contains(branch, "..") || strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") {
		return errors.New("invalid branch name")
	}
	return nil
}

func validateHealthPath(path string) error {
	if path == "" || !strings.HasPrefix(path, "/") || strings.Contains(path, "..") || strings.ContainsAny(path, "\r\n") {
		return errors.New("health_check_path must be an absolute path without traversal")
	}
	return nil
}

func NewServer(cfg *config.Config, st store.Store, metrics admission.MetricsProvider, logger *slog.Logger) (*Server, error) {
	var key []byte
	if strings.TrimSpace(cfg.MasterKeyHex) != "" {
		decoded, err := hex.DecodeString(strings.TrimSpace(cfg.MasterKeyHex))
		if err != nil || len(decoded) != 32 {
			return nil, errors.New("ARVEDEPLOY_MASTER_KEY must be 64 hex chars (32 bytes)")
		}
		key = decoded
	} else if cfg != nil && cfg.Env == "production" {
		return nil, errors.New("ARVEDEPLOY_MASTER_KEY is required in production")
	} else {
		// Require explicit key in all modes to avoid silent insecure zero-key encryption.
		return nil, errors.New("ARVEDEPLOY_MASTER_KEY must be set (64 hex chars)")
	}
	var app *github.App
	if cfg.GitHubAppConfigured() {
		pemBytes, err := os.ReadFile(cfg.GitHubAppKeyPath)
		if err != nil {
			return nil, fmt.Errorf("read GitHub App private key: %w", err)
		}
		key, err := github.ParseAppPrivateKey(pemBytes)
		if err != nil {
			return nil, err
		}
		app = &github.App{ID: cfg.GitHubAppID, Slug: cfg.GitHubAppSlug, PrivateKey: key, Client: github.New(cfg.GitHubAPIURL)}
	}
	var login *github.Login
	if cfg.GitHubClientID != "" {
		login = &github.Login{ClientID: cfg.GitHubClientID, ClientSecret: cfg.GitHubClientSecret}
	}
	return &Server{
		Cfg:           cfg,
		Store:         st,
		Sessions:      NewSessionManager(st),
		LoginLimit:    NewRateLimiter(20, time.Minute),
		PasswordFails: NewRateLimiter(30, 15*time.Minute),
		CodeFails:     NewRateLimiter(5, 15*time.Minute),
		HookLimit:     NewRateLimiter(120, time.Minute),
		DeviceLimit:   NewRateLimiter(60, time.Minute),
		GitHubApp:     app,
		GitHubLogin:   login,
		Metrics:       metrics,
		Logger:        logger,
		MasterKey:     key,
		Runtime: &runtime.Manager{
			ReleasesDir: cfg.ReleasesDir,
			Mode:        cfg.RuntimeMode,
			RuntimeBin:  cfg.RuntimeBin,
			RunSudo:     cfg.RuntimeUseSudo,
		},
		GitHub:        github.New(cfg.GitHubAPIURL),
		GitHubActions: &github.ActionsVerifier{},
		Access:        &access.Verifier{Team: cfg.AccessTeam, AUD: cfg.AccessAUD},
		Versions:      &runtimever.Resolver{},
	}, nil
}

func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealthz)
	// For nginx and the arvedeploy command on this server; nginx passes only
	// /api/ on to here, so neither is reachable from outside.
	mux.HandleFunc("GET /internal/access/check", s.handleAccessCheck)
	mux.HandleFunc("GET /internal/access/status", s.handleAccessStatus)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.requireAuth(s.handleLogout))
	mux.HandleFunc("GET /api/v1/me", s.requireAuth(s.handleMe))
	mux.HandleFunc("POST /api/v1/auth/totp/setup", s.requireAuth(s.handleTOTPSetup))
	mux.HandleFunc("POST /api/v1/auth/totp/enable", s.requireAuth(s.handleTOTPEnable))
	mux.HandleFunc("POST /api/v1/auth/totp/disable", s.requireAuth(s.handleTOTPDisable))
	mux.HandleFunc("GET /api/v1/auth/providers", s.handleAuthProviders)
	mux.HandleFunc("GET /api/v1/auth/github/login", s.handleGitHubWebLogin)
	mux.HandleFunc("GET /api/v1/auth/github/callback", s.handleGitHubWebCallback)
	mux.HandleFunc("POST /api/v1/auth/github/device", s.handleGitHubDeviceStart)
	mux.HandleFunc("POST /api/v1/auth/github/device/poll", s.handleGitHubDevicePoll)

	mux.HandleFunc("GET /api/v1/projects", s.requireAuth(s.handleListProjects))
	mux.HandleFunc("POST /api/v1/projects", s.requireAuth(s.handleCreateProject))
	mux.HandleFunc("GET /api/v1/projects/{id}", s.requireAuth(s.handleGetProject))
	mux.HandleFunc("PATCH /api/v1/projects/{id}", s.requireAuth(s.handleUpdateProject))

	mux.HandleFunc("POST /api/v1/projects/{id}/deployments", s.requireAuth(s.handleTriggerDeployment))
	mux.HandleFunc("GET /api/v1/projects/{id}/deployments", s.requireAuth(s.handleListDeployments))
	mux.HandleFunc("GET /api/v1/deployments/latest", s.requireAuth(s.handleLatestDeployments))
	mux.HandleFunc("POST /api/v1/deployments/{id}/rollback", s.requireAuth(s.handleRollback))
	mux.HandleFunc("POST /api/v1/deployments/{id}/cancel", s.requireAuth(s.handleCancelDeployment))
	mux.HandleFunc("GET /api/v1/deployments/{id}/stream", s.requireAuth(s.handleStreamLogs))

	mux.HandleFunc("POST /api/v1/projects/{id}/domains", s.requireAuth(s.handleCreateDomain))
	mux.HandleFunc("GET /api/v1/projects/{id}/domains", s.requireAuth(s.handleListDomains))
	mux.HandleFunc("DELETE /api/v1/projects/{id}", s.requireAuth(s.handleDeleteProject))
	mux.HandleFunc("DELETE /api/v1/projects/{id}/domains/{domain_id}", s.requireAuth(s.handleDeleteDomain))
	mux.HandleFunc("POST /api/v1/projects/{id}/domains/{domain_id}/tls", s.requireAuth(s.handleIssueTLS))

	mux.HandleFunc("GET /api/v1/projects/{id}/releases", s.requireAuth(s.handleListReleases))
	mux.HandleFunc("GET /api/v1/audit", s.requireAuth(s.handleListAudit))

	mux.HandleFunc("GET /api/v1/projects/{id}/env", s.requireAuth(s.handleListEnv))
	mux.HandleFunc("GET /api/v1/projects/{id}/env/template", s.requireAuth(s.handleEnvTemplate))
	mux.HandleFunc("PUT /api/v1/projects/{id}/env/{key}", s.requireAuth(s.handlePutEnv))
	mux.HandleFunc("DELETE /api/v1/projects/{id}/env/{key}", s.requireAuth(s.handleDeleteEnv))
	mux.HandleFunc("GET /api/v1/databases", s.requireAuth(s.handleListDatabases))
	mux.HandleFunc("GET /api/v1/projects/{id}/database", s.requireAuth(s.handleGetProjectDatabase))
	mux.HandleFunc("POST /api/v1/projects/{id}/database", s.requireAuth(s.handleProvisionDatabase))
	mux.HandleFunc("GET /api/v1/projects/{id}/database/manage", s.requireAuth(s.handleDatabaseManage))
	mux.HandleFunc("POST /api/v1/projects/{id}/database/backup", s.requireAuth(s.handleDatabaseBackup))
	mux.HandleFunc("POST /api/v1/projects/{id}/database/restore", s.requireAuth(s.handleDatabaseRestore))
	mux.HandleFunc("POST /api/v1/projects/{id}/database/password", s.requireAuth(s.handleDatabasePassword))
	mux.HandleFunc("POST /api/v1/projects/{id}/database/move", s.requireAuth(s.handleDatabaseMove))
	mux.HandleFunc("POST /api/v1/projects/{id}/database/move/undo", s.requireAuth(s.handleDatabaseMoveUndo))
	mux.HandleFunc("GET /api/v1/projects/{id}/database/backups/{file}", s.requireAuth(s.handleDatabaseBackupDownload))
	mux.HandleFunc("DELETE /api/v1/projects/{id}/database/backups/{file}", s.requireAuth(s.handleDatabaseBackupDelete))

	mux.HandleFunc("GET /api/v1/monitoring/server", s.requireAuth(s.handleMonitoringServer))
	mux.HandleFunc("GET /api/v1/toolchains", s.requireAuth(s.handleListToolchains))
	mux.HandleFunc("POST /api/v1/toolchains/{name}/install", s.requireAuth(s.handleInstallToolchain))
	mux.HandleFunc("GET /api/v1/projects/{id}/health", s.requireAuth(s.handleProjectHealth))
	mux.HandleFunc("POST /api/v1/projects/{id}/restart", s.requireAuth(s.handleProjectControl("restart")))
	mux.HandleFunc("POST /api/v1/projects/{id}/stop", s.requireAuth(s.handleProjectControl("stop")))
	mux.HandleFunc("POST /api/v1/projects/{id}/start", s.requireAuth(s.handleProjectControl("start")))
	mux.HandleFunc("POST /api/v1/projects/{id}/maintenance", s.requireAuth(s.handleProjectMaintenance))
	mux.HandleFunc("POST /api/v1/projects/{id}/auto-deploy", s.requireAuth(s.handleProjectAutoDeploy))
	mux.HandleFunc("POST /api/v1/projects/{id}/build-mode", s.requireAuth(s.handleProjectBuildMode))
	mux.HandleFunc("GET /api/v1/projects/{id}/github-build", s.requireAuth(s.handleGetGitHubBuild))
	mux.HandleFunc("GET /api/v1/projects/{id}/app-logs", s.requireAuth(s.handleAppLogs))
	mux.HandleFunc("GET /api/v1/projects/{id}/terminal", s.requireAuth(s.handleTerminal))
	mux.HandleFunc("GET /api/v1/projects/{id}/files", s.requireAuth(s.handleListFiles))
	mux.HandleFunc("GET /api/v1/projects/{id}/files/content", s.requireAuth(s.handleReadFile))
	mux.HandleFunc("PUT /api/v1/projects/{id}/files/content", s.requireAuth(s.handleWriteFile))
	mux.HandleFunc("POST /api/v1/projects/{id}/files/mkdir", s.requireAuth(s.handleFileOp("mkdir")))
	mux.HandleFunc("POST /api/v1/projects/{id}/files/rename", s.requireAuth(s.handleFileOp("rename")))
	mux.HandleFunc("DELETE /api/v1/projects/{id}/files", s.requireAuth(s.handleFileOp("delete")))
	mux.HandleFunc("GET /api/v1/notifications", s.requireAuth(s.handleNotifications))
	mux.HandleFunc("GET /api/v1/settings/https", s.requireAuth(s.handleGetHTTPSSettings))
	mux.HandleFunc("PUT /api/v1/settings/https", s.requireAuth(s.handlePutHTTPSSettings))

	mux.HandleFunc("POST /api/v1/webhooks/github", s.handleGitHubWebhook)
	mux.HandleFunc("POST /api/v1/webhooks/github/{installation_id}", s.handleGitHubWebhook)
	mux.HandleFunc("POST /api/v1/artifacts", s.requireAuth(s.handleUploadArtifact))

	// Called by GitHub Actions with a signed GitHub identity token (ci.go).
	mux.HandleFunc("POST /api/v1/ci/{id}/start", s.handleCIStart)
	mux.HandleFunc("POST /api/v1/ci/{id}/plan", s.handleCIPlan)
	mux.HandleFunc("POST /api/v1/ci/{id}/artifact", s.handleCIArtifact)
	mux.HandleFunc("POST /api/v1/ci/{id}/failed", s.handleCIFailed)

	mux.HandleFunc("GET /api/v1/github/connection", s.requireAuth(s.handleGetGitHubConnection))
	mux.HandleFunc("POST /api/v1/github/connection", s.requireAuth(s.handleConnectGitHub))
	mux.HandleFunc("DELETE /api/v1/github/connection", s.requireAuth(s.handleDisconnectGitHub))
	mux.HandleFunc("GET /api/v1/github/repos", s.requireAuth(s.handleListGitHubRepos))
	mux.HandleFunc("GET /api/v1/github/branches", s.requireAuth(s.handleListGitHubBranches))
	mux.HandleFunc("GET /api/v1/github/detect", s.requireAuth(s.handleDetectFramework))
	mux.HandleFunc("GET /api/v1/github/app", s.requireAuth(s.handleGitHubAppStatus))
	mux.HandleFunc("POST /api/v1/github/app/install", s.requireAuth(s.handleGitHubAppInstall))
	mux.HandleFunc("GET /api/v1/github/app/setup", s.requireAuth(s.handleGitHubAppSetup))
	mux.HandleFunc("POST /api/v1/github/app/manifest", s.requireAuth(s.handleGitHubManifestStart))
	mux.HandleFunc("GET /api/v1/github/app/manifest/callback", s.requireAuth(s.handleGitHubManifestCallback))
	mux.HandleFunc("POST /api/v1/github/app/sync", s.requireAuth(s.handleGitHubAppSync))
	mux.HandleFunc("DELETE /api/v1/github/app/installations/{installation_id}", s.requireAuth(s.handleGitHubAppUnlink))

	return SecurityHeaders(mux)
}

func (s *Server) authorize(r *http.Request, perm rbac.Permission, projectID string) (string, error) {
	userID, _ := r.Context().Value(ctxUserIDKey).(string)
	memberships, err := s.Store.ListMemberships(r.Context(), userID)
	if err != nil {
		return "", err
	}
	if err := rbac.Authorize(memberships, perm, projectID); err != nil {
		return "", err
	}
	return userID, nil
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.LoginLimit.Allow(s.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := decodeJSON(r, &req, 4096); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	email := strings.TrimSpace(req.Email)
	accountKey := strings.ToLower(email)
	if !s.PasswordFails.Allow(accountKey) {
		writeError(w, http.StatusTooManyRequests, "too many failed logins for this account; try again in 15 minutes")
		return
	}
	user, err := s.Store.GetUserByEmail(r.Context(), email)
	if err != nil {
		user = &models.User{}
	}
	if !verifyLoginPassword(req.Password, user.PasswordHash) || user.Status != "active" {
		s.auditLoginFailed(r, email, "password")
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	s.PasswordFails.Reset(accountKey)
	method := "password"
	if user.TOTPEnabled {
		if strings.TrimSpace(req.Code) == "" {
			// The dashboard shows the code field on this exact message.
			writeError(w, http.StatusUnauthorized, errTOTPRequired)
			return
		}
		if status, msg := s.checkTOTP(r, user, req.Code); status != 0 {
			s.auditLoginFailed(r, email, "totp")
			writeError(w, status, msg)
			return
		}
		method = "password_totp"
	}
	csrf, err := s.startSession(w, r, user, method)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create session")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user, "csrf_token": csrf})
}

// startSession creates a server-side session for user, sets the session
// cookie, records the login, and returns the CSRF token for the client.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, user *models.User, method string) (string, error) {
	token, err := crypto.RandomHex(32)
	if err != nil {
		return "", err
	}
	csrf, err := crypto.RandomHex(24)
	if err != nil {
		return "", err
	}
	if err := s.Sessions.Put(r.Context(), token, Session{
		UserID:    user.ID,
		CSRFToken: csrf,
		ExpiresAt: time.Now().UTC().Add(s.Cfg.SessionTTL),
	}); err != nil {
		return "", err
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: user.ID, Action: "auth.login_success",
		ResourceType: "user", ResourceID: user.ID, MetadataJSON: fmt.Sprintf(`{"method":%q}`, method), CreatedAt: time.Now().UTC(),
	})
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(s.Cfg.SessionTTL.Seconds()),
	})
	return csrf, nil
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	userID, _ := r.Context().Value(ctxUserIDKey).(string)
	if c, err := r.Cookie(sessionCookieName); err == nil {
		_ = s.Sessions.Delete(r.Context(), c.Value)
		s.terminals().CloseSession(crypto.TokenHash(c.Value), "logged_out")
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{ID: "aud_" + audID, ActorID: userID, Action: "auth.logout", ResourceType: "user", ResourceID: userID, MetadataJSON: "{}", CreatedAt: time.Now().UTC()})
	http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	userID, _ := r.Context().Value(ctxUserIDKey).(string)
	user, err := s.Store.GetUserByID(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusNotFound, "user not found")
		return
	}
	memberships, err := s.Store.ListMemberships(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load memberships")
		return
	}
	// Return the session's CSRF token so a reloaded page (or a page reached
	// through the GitHub login redirect) can make state-changing requests.
	// Same-origin only: the API sends no CORS headers, so other sites cannot
	// read this response.
	csrf := ""
	if c, err := r.Cookie(sessionCookieName); err == nil {
		if sess, ok := s.Sessions.Get(r.Context(), c.Value); ok {
			csrf = sess.CSRFToken
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"user": user, "memberships": memberships, "csrf_token": csrf})
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	userID, _ := r.Context().Value(ctxUserIDKey).(string)
	memberships, err := s.Store.ListMemberships(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load memberships")
		return
	}
	all, err := s.Store.ListProjects(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list projects")
		return
	}
	var allowed []models.Project
	for _, p := range all {
		if rbac.Authorize(memberships, rbac.PermProjectRead, p.ID) == nil {
			allowed = append(allowed, p)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": allowed})
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	actorID, err := s.authorize(r, rbac.PermProjectCreate, "")
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	var req struct {
		Name            string               `json:"name"`
		Slug            string               `json:"slug"`
		RepoFullName    string               `json:"repo_full_name"`
		Branch          string               `json:"branch"`
		Preset          models.RuntimePreset `json:"preset"`
		HealthCheckPath string               `json:"health_check_path"`
		OutputDir       string               `json:"output_dir"`
		BuildTarget     string               `json:"build_target"`
		InstallationID  int64                `json:"github_installation_id"`
	}
	if err := decodeJSON(r, &req, 16384); err != nil {
		writeError(w, http.StatusBadRequest, "invalid payload")
		return
	}
	if req.Name == "" || req.Slug == "" || !req.Preset.Valid() {
		writeError(w, http.StatusBadRequest, "name, slug, and valid preset are required")
		return
	}
	if !req.Preset.Supported() {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("preset %q is not supported; use react-static or go-binary", req.Preset))
		return
	}
	if len(req.Name) > 120 || !slugRegex.MatchString(req.Slug) {
		writeError(w, http.StatusBadRequest, "invalid name or slug (lowercase letters, digits, single hyphens, max 63 chars)")
		return
	}
	if req.RepoFullName != "" {
		if err := build.ValidateRepoFullName(req.RepoFullName); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.Branch == "" {
		req.Branch = "main"
	}
	if err := build.ValidateBranch(req.Branch); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	outputDir, err := build.NormalizeOutputDir(req.Preset, req.OutputDir)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	buildTarget, err := build.NormalizeBuildTarget(req.Preset, req.BuildTarget)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.HealthCheckPath == "" {
		// "/" only checks that the app answers; set a specific path for a
		// stricter check.
		req.HealthCheckPath = "/"
		if req.Preset == models.PresetWordPress {
			// Proves PHP serves the release without depending on whether
			// WordPress is installed yet (the front page redirects until then).
			req.HealthCheckPath = "/arvedeploy-health.php"
		}
	}
	if err := validateHealthPath(req.HealthCheckPath); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	installationID, err := s.projectInstallation(r.Context(), req.RepoFullName, req.InstallationID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	now := time.Now().UTC()
	idHex, _ := crypto.RandomHex(8)
	p := &models.Project{
		ID:                "proj_" + idHex,
		Name:              req.Name,
		Slug:              req.Slug,
		RepoFullName:      req.RepoFullName,
		Branch:            req.Branch,
		Preset:            req.Preset,
		Status:            "configured",
		HealthCheckPath:   req.HealthCheckPath,
		HealthCheckStatus: 200,
		RetentionCount:    3,
		OutputDir:         outputDir,
		BuildTarget:       buildTarget,
		CreatedAt:         now,
		UpdatedAt:         now,

		GitHubInstallationID: installationID,
	}
	if err := s.Store.CreateProject(r.Context(), p); err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			writeError(w, http.StatusConflict, "project slug already exists")
			return
		}
		s.Logger.Error("create project failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create project")
		return
	}
	s.assignAppsDomain(r.Context(), p)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + idHex, ActorID: actorID, Action: "project.create",
		ResourceType: "project", ResourceID: p.ID, MetadataJSON: "{}", CreatedAt: now,
	})
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.authorize(r, rbac.PermProjectRead, id); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	p, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID, err := s.authorize(r, rbac.PermProjectUpdate, id)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	p, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	var req struct {
		Branch       string `json:"branch"`
		Status       string `json:"status"`
		RepoFullName string `json:"repo_full_name"`
		// Pointers: absent keeps the value, "" clears it (e.g. no frontend).
		OutputDir       *string `json:"output_dir"`
		BuildTarget     *string `json:"build_target"`
		Preset          string  `json:"preset"`
		HealthCheckPath *string `json:"health_check_path"`
		// Runtime versions: nil keeps the value, "" means automatic.
		GoVersion   *string `json:"go_version"`
		NodeVersion *string `json:"node_version"`
		PHPVersion  *string `json:"php_version"`
		// InstallationID: nil keeps the current value; 0 re-resolves it.
		InstallationID *int64 `json:"github_installation_id"`
	}
	if err := decodeJSON(r, &req, 8192); err != nil {
		writeError(w, http.StatusBadRequest, "invalid payload")
		return
	}
	if req.RepoFullName != "" {
		if err := build.ValidateRepoFullName(req.RepoFullName); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		p.RepoFullName = req.RepoFullName
	}
	if req.Branch != "" {
		if err := build.ValidateBranch(req.Branch); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		p.Branch = req.Branch
	}
	if req.Preset != "" && models.RuntimePreset(req.Preset) != p.Preset {
		preset := models.RuntimePreset(req.Preset)
		if !preset.Supported() {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("preset %q is not supported", req.Preset))
			return
		}
		p.Preset = preset
		// Settings of the old preset do not carry over unless sent again.
		if req.OutputDir == nil {
			empty := ""
			req.OutputDir = &empty
		}
		if req.BuildTarget == nil {
			empty := ""
			req.BuildTarget = &empty
		}
	}
	if req.OutputDir != nil {
		outputDir, err := build.NormalizeOutputDir(p.Preset, *req.OutputDir)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		p.OutputDir = outputDir
	}
	if req.BuildTarget != nil {
		buildTarget, err := build.NormalizeBuildTarget(p.Preset, *req.BuildTarget)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		p.BuildTarget = buildTarget
	}
	for _, f := range []struct {
		in   *string
		out  *string
		norm func(string) (string, error)
	}{
		{req.GoVersion, &p.GoVersion, runtimever.NormalizeGo},
		{req.NodeVersion, &p.NodeVersion, runtimever.NormalizeNode},
		{req.PHPVersion, &p.PHPVersion, runtimever.NormalizePHP},
	} {
		if f.in == nil {
			continue
		}
		v, err := f.norm(*f.in)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		*f.out = v
	}
	if req.HealthCheckPath != nil {
		hp := strings.TrimSpace(*req.HealthCheckPath)
		if hp == "" {
			hp = "/"
		}
		if err := validateHealthPath(hp); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		p.HealthCheckPath = hp
	}
	if req.InstallationID != nil || (req.RepoFullName != "" && s.GitHubApp != nil) {
		requested := p.GitHubInstallationID
		if req.InstallationID != nil {
			requested = *req.InstallationID
		}
		installationID, err := s.projectInstallation(r.Context(), p.RepoFullName, requested)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		p.GitHubInstallationID = installationID
	}
	if req.Status != "" {
		if !allowedProjectStatuses[req.Status] {
			writeError(w, http.StatusBadRequest, "invalid project status")
			return
		}
		p.Status = req.Status
	}
	p.UpdatedAt = time.Now().UTC()
	if err := s.Store.UpdateProject(r.Context(), p); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update project")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "project.update",
		ResourceType: "project", ResourceID: p.ID, MetadataJSON: "{}", CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleTriggerDeployment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID, err := s.authorize(r, rbac.PermDeployTrigger, id)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	proj, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	var req struct {
		CommitSHA      string `json:"commit_sha"`
		ArtifactDigest string `json:"artifact_digest"`
	}
	if err := decodeJSON(r, &req, 4096); err != nil {
		writeError(w, http.StatusBadRequest, "invalid payload")
		return
	}
	if req.CommitSHA != "" && req.CommitSHA != "manual-trigger" && !commitSHARegex.MatchString(req.CommitSHA) {
		writeError(w, http.StatusBadRequest, "commit_sha must be a 40-character hex SHA")
		return
	}
	if req.ArtifactDigest != "" && !digestRegex.MatchString(req.ArtifactDigest) {
		writeError(w, http.StatusBadRequest, "artifact_digest must be a 64-character hex SHA-256")
		return
	}
	if proj.BuildMode == models.BuildModeGitHub {
		// Nothing is built here, so only a commit whose build is already on
		// this server (uploaded, or left by a failed deployment) can deploy.
		staged := filepath.Join(s.Cfg.ReleasesDir, id, "staging", strings.ToLower(req.CommitSHA), "manifest.json")
		if _, err := os.Stat(staged); !commitSHARegex.MatchString(req.CommitSHA) || err != nil {
			writeError(w, http.StatusConflict, "project ini di-build di GitHub; jalankan workflow ARVEDEPLOY di tab Actions repository")
			return
		}
	}
	if err := s.checkQueueCapacity(r.Context(), id, true); err != nil {
		writeError(w, http.StatusTooManyRequests, err.Error())
		return
	}
	depID, _ := crypto.RandomHex(8)
	now := time.Now().UTC()
	dep := &models.Deployment{
		ID:             "dep_" + depID,
		ProjectID:      id,
		CommitSHA:      req.CommitSHA,
		ArtifactDigest: req.ArtifactDigest,
		Status:         models.StatusQueued,
		TriggerType:    "manual",
		StartedAt:      now,
	}
	if err := s.Store.CreateDeployment(r.Context(), dep); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create deployment")
		return
	}
	if err := s.Store.EnqueueJob(r.Context(), &models.Job{
		ID: "job_" + depID, ProjectID: id, DeploymentID: dep.ID,
		Status: "pending", MaxAttempts: 3, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		dep.Status = models.StatusFailed
		dep.ErrorMessage = "failed to enqueue deployment job"
		dep.FinishedAt = &now
		_ = s.Store.UpdateDeployment(r.Context(), dep)
		writeError(w, http.StatusInternalServerError, "failed to enqueue deployment job")
		return
	}
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + depID, ActorID: actorID, Action: "deployment.trigger",
		ResourceType: "deployment", ResourceID: dep.ID, MetadataJSON: "{}", CreatedAt: now,
	})
	writeJSON(w, http.StatusAccepted, dep)
}

func (s *Server) handleListDeployments(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.authorize(r, rbac.PermProjectRead, id); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	deps, err := s.Store.ListDeployments(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list deployments")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployments": deps})
}

// handleLatestDeployments returns the newest deployment of each project the
// user can read, so the dashboard can show live progress cheaply.
func (s *Server) handleLatestDeployments(w http.ResponseWriter, r *http.Request) {
	userID, _ := r.Context().Value(ctxUserIDKey).(string)
	memberships, err := s.Store.ListMemberships(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load memberships")
		return
	}
	latest, err := s.Store.LatestDeployments(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list deployments")
		return
	}
	out := []models.Deployment{}
	for _, d := range latest {
		if rbac.Authorize(memberships, rbac.PermProjectRead, d.ProjectID) == nil {
			out = append(out, d)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployments": out})
}

func (s *Server) handleRollback(w http.ResponseWriter, r *http.Request) {
	depID := r.PathValue("id")
	dep, err := s.Store.GetDeployment(r.Context(), depID)
	if err != nil {
		writeError(w, http.StatusNotFound, "deployment not found")
		return
	}
	actorID, err := s.authorize(r, rbac.PermDeployRollback, dep.ProjectID)
	if err != nil {
		// Do not reveal whether a deployment exists in another tenant.
		writeError(w, http.StatusNotFound, "deployment not found")
		return
	}
	if dep.ReleaseID == "" {
		writeError(w, http.StatusBadRequest, "deployment has no associated release to rollback to")
		return
	}
	proj, err := s.Store.GetProject(r.Context(), dep.ProjectID)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	rel, err := s.Store.GetRelease(r.Context(), dep.ReleaseID)
	if err != nil || rel.ProjectID != dep.ProjectID {
		writeError(w, http.StatusNotFound, "release not found")
		return
	}
	// Serialise with deploys and restarts in the worker: both read the active
	// release and then rewrite nginx.
	unlockTraffic, err := s.Store.LockProjectTraffic(r.Context(), proj.ID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "project traffic is busy; retry")
		return
	}
	defer unlockTraffic()
	prevActive, _ := s.Store.GetActiveRelease(r.Context(), proj.ID)
	startedProcess := false

	switch proj.Preset {
	case models.PresetReactStatic:
		if s.Switcher != nil {
			if err := s.Switcher.Switch(r.Context(), proj, rel); err != nil {
				writeError(w, http.StatusInternalServerError, "rollback traffic switch failed")
				return
			}
		} else {
			rt := s.Runtime
			if rt == nil {
				rt = &runtime.Manager{
					ReleasesDir: s.Cfg.ReleasesDir,
					Mode:        s.Cfg.RuntimeMode,
					RuntimeBin:  s.Cfg.RuntimeBin,
					RunSudo:     s.Cfg.RuntimeUseSudo,
				}
			}
			if _, err := rt.SwitchStaticSymlink(proj.ID, rel.ArtifactPath); err != nil {
				writeError(w, http.StatusInternalServerError, "rollback traffic switch failed")
				return
			}
		}
	case models.PresetGoBinary, models.PresetNextJSNode, models.PresetLaravel, models.PresetWordPress:
		if s.Switcher == nil || s.Runtime == nil {
			writeError(w, http.StatusNotImplemented, "native rollback requires runtime traffic switching to be configured")
			return
		}
		entrypoint := runtime.ParseManifestEntrypoint(rel.ManifestJSON)
		if entrypoint == "" {
			entrypoint, err = runtime.DetectEntrypoint(rel.ArtifactPath)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "rollback release has no executable entrypoint")
				return
			}
		}
		env, err := s.runtimeEnv(r.Context(), proj.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load runtime environment")
			return
		}
		wasRunning := s.Runtime.IsProcessRunning(proj.ID, rel.ID)
		state, err := s.Runtime.EnsureProcess(r.Context(), proj.ID, rel.ID, rel.ArtifactPath, entrypoint, env)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to start rollback release")
			return
		}
		startedProcess = !wasRunning
		if rel.Port != state.Port {
			rel.Port = state.Port
			if err := s.Store.UpdateRelease(r.Context(), rel); err != nil {
				_ = s.Runtime.StopReleaseProcess(proj.ID, rel.ID)
				writeError(w, http.StatusInternalServerError, "failed to persist rollback release port")
				return
			}
		}
		if err := s.Switcher.Switch(r.Context(), proj, rel); err != nil {
			if startedProcess {
				_ = s.Runtime.StopReleaseProcess(proj.ID, rel.ID)
			}
			writeError(w, http.StatusInternalServerError, "rollback traffic switch failed")
			return
		}
	default:
		writeError(w, http.StatusNotImplemented, "rollback for this runtime preset is not yet automated; active release not changed")
		return
	}

	if err := s.Store.SetActiveRelease(r.Context(), dep.ProjectID, dep.ReleaseID); err != nil {
		if startedProcess && s.Runtime != nil {
			_ = s.Runtime.StopReleaseProcess(proj.ID, rel.ID)
		}
		if s.Switcher != nil && prevActive != nil {
			_ = s.Switcher.Revert(r.Context(), proj, prevActive)
		}
		writeError(w, http.StatusInternalServerError, "rollback failed")
		return
	}
	// The rolled-back release is live again; stop the process that was active
	// before the rollback to avoid leaking a second runtime slot.
	if proj.Preset.IsNative() && prevActive != nil && prevActive.ID != rel.ID && s.Runtime != nil {
		s.stopAfterDrain(proj.ID, prevActive.ID)
	}
	dep.Status = models.StatusRolledBack
	_ = s.Store.UpdateDeployment(r.Context(), dep)
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "deployment.rollback",
		ResourceType: "deployment", ResourceID: dep.ID, MetadataJSON: fmt.Sprintf(`{"release_id":%q}`, dep.ReleaseID), CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "rolled_back", "release_id": dep.ReleaseID})
}

// runtimeEnv decrypts runtime-scope environment variables for native rollbacks.
func (s *Server) runtimeEnv(ctx context.Context, projectID string) ([]string, error) {
	vars, err := s.Store.ListEnvVars(ctx, projectID)
	if err != nil {
		return nil, err
	}
	sort.Slice(vars, func(i, j int) bool { return vars[i].Key < vars[j].Key })
	out := make([]string, 0, len(vars))
	for _, ev := range vars {
		if ev.Scope != "runtime" {
			continue
		}
		if len(s.MasterKey) != 32 {
			return nil, errors.New("master key is unavailable")
		}
		plain, err := crypto.DecryptAESGCM(s.MasterKey, ev.Ciphertext)
		if err != nil {
			return nil, fmt.Errorf("decrypt %s: %w", ev.Key, err)
		}
		out = append(out, ev.Key+"="+string(plain))
	}
	return out, nil
}

func (s *Server) handleStreamLogs(w http.ResponseWriter, r *http.Request) {
	depID := r.PathValue("id")
	dep, err := s.Store.GetDeployment(r.Context(), depID)
	if err != nil {
		writeError(w, http.StatusNotFound, "deployment not found")
		return
	}
	if _, err := s.authorize(r, rbac.PermProjectRead, dep.ProjectID); err != nil {
		// Do not reveal whether a deployment exists in another tenant.
		writeError(w, http.StatusNotFound, "deployment not found")
		return
	}
	var afterSeq int64
	if lastID := r.Header.Get("Last-Event-ID"); lastID != "" {
		afterSeq, _ = strconv.ParseInt(lastID, 10, 64)
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	writeAndFlush := func(payload string) bool {
		// A write deadline prevents a dead client from pinning a goroutine
		// forever. Unsupported writers (httptest) simply ignore it.
		_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if _, err := io.WriteString(w, payload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	seen := afterSeq
	sendLogs := func() bool {
		logs, err := s.Store.ListDeploymentLogs(r.Context(), depID, seen)
		if err != nil {
			return true // transient store error; keep the stream alive
		}
		for _, l := range logs {
			data, _ := json.Marshal(l)
			if !writeAndFlush(fmt.Sprintf("id: %d\nevent: log\ndata: %s\n\n", l.Seq, data)) {
				return false
			}
			seen = l.Seq
		}
		return true
	}

	if !sendLogs() {
		return
	}

	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if !writeAndFlush(": keepalive\n\n") {
				return
			}
		case <-poll.C:
			if !sendLogs() {
				return
			}
			current, err := s.Store.GetDeployment(r.Context(), depID)
			if err != nil {
				continue
			}
			if isTerminalDeployment(current.Status) {
				// Drain any logs written between the poll and the status read,
				// then close the stream explicitly.
				if !sendLogs() {
					return
				}
				statusJSON, _ := json.Marshal(map[string]string{"status": string(current.Status), "error_message": current.ErrorMessage})
				writeAndFlush(fmt.Sprintf("event: done\ndata: %s\n\n", statusJSON))
				return
			}
		}
	}
}

func isTerminalDeployment(status models.DeploymentStatus) bool {
	switch status {
	case models.StatusSuccess, models.StatusFailed, models.StatusCancelled, models.StatusRolledBack, models.StatusSuperseded:
		return true
	default:
		return false
	}
}

func (s *Server) handleCreateDomain(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID, err := s.authorize(r, rbac.PermDomainManage, id)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	proj, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	var req struct {
		Hostname string `json:"hostname"`
	}
	if err := decodeJSON(r, &req, 4096); err != nil {
		writeError(w, http.StatusBadRequest, "invalid payload")
		return
	}
	if err := nginx.ValidateHostname(req.Hostname); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	domID, _ := crypto.RandomHex(8)
	now := time.Now().UTC()
	dom := &models.Domain{
		ID:                 "dom_" + domID,
		ProjectID:          id,
		Hostname:           req.Hostname,
		TLSStatus:          "pending",
		VerificationStatus: "unverified",
		CreatedAt:          now,
	}
	if err := s.Store.CreateDomain(r.Context(), dom); err != nil {
		writeError(w, http.StatusConflict, "domain already exists")
		return
	}
	// Provision the new hostname immediately when an active release exists.
	if s.Switcher != nil {
		if err := s.switchActive(r.Context(), proj); err != nil && !errors.Is(err, store.ErrNotFound) {
			s.Logger.Warn("domain created but nginx provisioning failed", "domain", dom.Hostname, "error", err)
		}
	}
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + domID, ActorID: actorID, Action: "domain.create",
		ResourceType: "domain", ResourceID: dom.ID, MetadataJSON: "{}", CreatedAt: now,
	})
	writeJSON(w, http.StatusCreated, dom)
}

func (s *Server) handleListDomains(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.authorize(r, rbac.PermProjectRead, id); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	domains, err := s.Store.ListDomains(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list domains")
		return
	}
	views := make([]domainView, 0, len(domains))
	for _, d := range domains {
		v := domainView{Domain: d}
		if since, ok := s.tlsIssuingSince(d.ID); ok {
			v.Issuing = true
			v.IssuingForSeconds = int64(time.Since(since).Seconds())
		}
		views = append(views, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"domains": views})
}

func (s *Server) findDomain(ctx context.Context, projectID, domainID string) (*models.Domain, error) {
	domains, err := s.Store.ListDomains(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i := range domains {
		if domains[i].ID == domainID {
			return &domains[i], nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Server) handleDeleteDomain(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	domainID := r.PathValue("domain_id")
	actorID, err := s.authorize(r, rbac.PermDomainManage, id)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	proj, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	dom, err := s.findDomain(r.Context(), id, domainID)
	if err != nil {
		writeError(w, http.StatusNotFound, "domain not found")
		return
	}
	if err := s.Store.DeleteDomain(r.Context(), id, domainID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "domain not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to delete domain")
		return
	}
	// Best-effort nginx cleanup: the database row is already gone, so a reload
	// failure must be logged rather than reported as a failed deletion.
	if s.Switcher != nil {
		if err := s.Switcher.RemoveDomain(r.Context(), proj, dom.Hostname); err != nil {
			s.Logger.Warn("domain deleted but nginx site cleanup failed", "domain", dom.Hostname, "error", err)
		}
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "domain.delete",
		ResourceType: "domain", ResourceID: dom.ID,
		MetadataJSON: fmt.Sprintf(`{"hostname":%q}`, dom.Hostname), CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// tlsIssueTimeout bounds one "Buat HTTPS" request, including both nginx
// reloads around certbot.
const tlsIssueTimeout = 5 * time.Minute

func (s *Server) handleIssueTLS(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	domainID := r.PathValue("domain_id")
	actorID, err := s.authorize(r, rbac.PermDomainManage, id)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if s.CertIssuer == nil {
		writeError(w, http.StatusNotImplemented, "certificate automation is not configured on this server")
		return
	}
	if s.Cfg.SSLMode == "off" {
		writeError(w, http.StatusConflict, "TLS is disabled by ARVEDEPLOY_SSL_MODE=off")
		return
	}
	// Check the Let's Encrypt email before touching nginx.
	if ce, ok := s.CertIssuer.(interface {
		ContactEmail(context.Context) (string, error)
	}); ok {
		if _, err := ce.ContactEmail(r.Context()); err != nil {
			if errors.Is(err, acme.ErrEmailNotConfigured) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to read the Let's Encrypt email")
			return
		}
	}
	proj, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	dom, err := s.findDomain(r.Context(), id, domainID)
	if err != nil {
		writeError(w, http.StatusNotFound, "domain not found")
		return
	}
	if _, err := s.Store.GetActiveRelease(r.Context(), id); err != nil {
		writeError(w, http.StatusConflict, "deploy a release before issuing TLS for this domain")
		return
	}
	if !s.startTLSIssue(dom.ID) {
		writeError(w, http.StatusConflict, errTLSBusy)
		return
	}
	defer s.finishTLSIssue(dom.ID)
	// Requesting a certificate takes a while. Keep going when the browser
	// tab is closed or the proxy gives up waiting, so certbot is never killed
	// halfway; the dashboard picks up the result from the domain status.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), tlsIssueTimeout)
	defer cancel()
	// Make sure the HTTP-01 challenge location is served before certbot runs.
	if s.Switcher != nil {
		if err := s.switchActive(ctx, proj); err != nil {
			writeError(w, http.StatusBadGateway, "failed to prepare nginx for the ACME challenge")
			return
		}
	}
	expires, err := s.CertIssuer.Issue(ctx, dom.Hostname)
	if errors.Is(err, acme.ErrEmailNotConfigured) {
		// Nothing was requested from Let's Encrypt, so the domain keeps its
		// status; the dashboard points the user to Settings > HTTPS.
		writeError(w, http.StatusConflict, acme.ErrEmailNotConfigured.Error())
		return
	}
	now := time.Now().UTC()
	dom.LastCheckedAt = &now
	if err != nil {
		dom.TLSStatus = "failed"
		_ = s.Store.UpdateDomain(ctx, dom)
		s.Logger.Warn("certificate issuance failed", "domain", dom.Hostname, "error", err)
		writeError(w, http.StatusBadGateway, "certificate issuance failed")
		return
	}
	if errors.Is(traffic.CheckCertificate(s.Cfg.CertRoot, dom.Hostname), traffic.ErrCertificateUnreadable) {
		// nginx would keep serving HTTP only: the switcher cannot see the
		// certificate, so say why instead of reporting HTTPS as active.
		dom.TLSStatus = "failed"
		_ = s.Store.UpdateDomain(ctx, dom)
		s.Logger.Warn("certificate issued but unreadable by the service user", "domain", dom.Hostname)
		writeError(w, http.StatusInternalServerError, "certificate issued, but "+traffic.ErrCertificateUnreadable.Error())
		return
	}
	dom.TLSStatus = "active"
	if !expires.IsZero() {
		dom.ExpiresAt = &expires
	}
	if err := s.Store.UpdateDomain(ctx, dom); err != nil {
		writeError(w, http.StatusInternalServerError, "certificate issued but domain status could not be saved")
		return
	}
	// Re-apply the site so nginx starts serving the new certificate.
	if s.Switcher != nil {
		if err := s.switchActive(ctx, proj); err != nil {
			dom.TLSStatus = "failed"
			_ = s.Store.UpdateDomain(ctx, dom)
			writeError(w, http.StatusBadGateway, "certificate issued but nginx reload failed")
			return
		}
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(ctx, &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "domain.tls_issue",
		ResourceType: "domain", ResourceID: dom.ID,
		MetadataJSON: fmt.Sprintf(`{"hostname":%q}`, dom.Hostname), CreatedAt: now,
	})
	writeJSON(w, http.StatusOK, dom)
}

func (s *Server) handleListReleases(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.authorize(r, rbac.PermProjectRead, id); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	releases, err := s.Store.ListReleases(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list releases")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"releases": releases})
}

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	// Audit logs include metadata across every project. Restrict them to the
	// server owner rather than any global-scoped role.
	if _, err := s.authorize(r, rbac.PermServerManage, ""); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 500 {
			writeError(w, http.StatusBadRequest, "limit must be between 1 and 500")
			return
		}
		limit = parsed
	}
	logs, err := s.Store.ListAuditLogs(r.Context(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list audit logs")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit_logs": logs})
}

func (s *Server) handleListEnv(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.authorize(r, rbac.PermEnvReadMasked, id); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	vars, err := s.Store.ListEnvVars(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list env vars")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"env_vars": vars})
}

func (s *Server) handlePutEnv(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	key := r.PathValue("key")
	actorID, err := s.authorize(r, rbac.PermEnvManage, id)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if !envKeyRegex.MatchString(key) {
		writeError(w, http.StatusBadRequest, "invalid environment variable key")
		return
	}
	// The runtime refuses these at start (they configure ARVEDEPLOY itself);
	// reject them here instead of failing the next deploy.
	if strings.HasPrefix(key, "ARVEDEPLOY_") {
		writeError(w, http.StatusBadRequest, "environment variable names starting with ARVEDEPLOY_ are reserved")
		return
	}
	if _, err := s.Store.GetProject(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	var req struct {
		Value string `json:"value"`
		Scope string `json:"scope"`
	}
	if err := decodeJSON(r, &req, 16384); err != nil {
		writeError(w, http.StatusBadRequest, "invalid payload")
		return
	}
	if req.Scope != "build" && req.Scope != "runtime" {
		req.Scope = "runtime"
	}
	ct, err := crypto.EncryptAESGCM(s.MasterKey, []byte(req.Value))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "encryption failed")
		return
	}
	evID, _ := crypto.RandomHex(8)
	now := time.Now().UTC()
	ev := &models.EnvVar{
		ID:         "env_" + evID,
		ProjectID:  id,
		Key:        key,
		Scope:      req.Scope,
		Ciphertext: ct,
		KeyVersion: 1,
		MaskedVal:  crypto.MaskSecret(req.Value),
		UpdatedAt:  now,
	}
	if err := s.Store.UpsertEnvVar(r.Context(), ev); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save env var")
		return
	}
	// Audit log records key & scope, NEVER the secret value.
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + evID, ActorID: actorID, Action: "env.upsert",
		ResourceType: "project", ResourceID: id,
		MetadataJSON: fmt.Sprintf(`{"key":%q,"scope":%q}`, key, req.Scope), CreatedAt: now,
	})
	writeJSON(w, http.StatusOK, ev)
}

func (s *Server) handleDeleteEnv(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	key := r.PathValue("key")
	actorID, err := s.authorize(r, rbac.PermEnvManage, id)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if !envKeyRegex.MatchString(key) {
		writeError(w, http.StatusBadRequest, "invalid environment variable key")
		return
	}
	if _, err := s.Store.GetProject(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = "runtime"
	}
	if err := s.Store.DeleteEnvVar(r.Context(), id, key, scope); err != nil {
		writeError(w, http.StatusNotFound, "env var not found")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "env.delete",
		ResourceType: "project", ResourceID: id,
		MetadataJSON: fmt.Sprintf(`{"key":%q,"scope":%q}`, key, scope), CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleMonitoringServer(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authorize(r, rbac.PermMonitoringRead, ""); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	snap, err := s.Metrics.Snapshot(s.Cfg.DataDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read server metrics")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"free_disk_bytes":   snap.FreeDiskBytes,
		"free_mem_bytes":    snap.FreeMemBytes,
		"total_mem_bytes":   snap.TotalMemBytes,
		"cpu_percent":       snap.CPUPercent,
		"access_mode":       s.Cfg.AccessMode,
		"ssl_mode":          s.Cfg.SSLMode,
		"build_concurrency": s.Cfg.BuildConcurrency,
		"apply_concurrency": s.Cfg.ApplyConcurrency,
	})
}

func (s *Server) handleProjectHealth(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.authorize(r, rbac.PermProjectRead, id); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	active, err := s.Store.GetActiveRelease(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{"status": "no_active_release"})
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to read active release")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": active.HealthStatus, "active_release": active})
}

func (s *Server) handleNotifications(w http.ResponseWriter, r *http.Request) {
	userID, _ := r.Context().Value(ctxUserIDKey).(string)
	memberships, err := s.Store.ListMemberships(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load memberships")
		return
	}
	all, err := s.Store.ListNotifications(r.Context(), 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list notifications")
		return
	}
	visible := make([]models.Notification, 0, len(all))
	for _, n := range all {
		if n.ProjectID == "" {
			if rbac.Authorize(memberships, rbac.PermMonitoringRead, "") == nil {
				visible = append(visible, n)
			}
			continue
		}
		if rbac.Authorize(memberships, rbac.PermProjectRead, n.ProjectID) == nil {
			visible = append(visible, n)
		}
	}
	if rbac.Authorize(memberships, rbac.PermServerManage, "") == nil {
		// First, so the dashboard's short list always shows them.
		visible = append(s.backupNotifications(time.Now().UTC()), visible...)
	}
	writeJSON(w, http.StatusOK, map[string]any{"notifications": visible})
}

// handleGitHubWebhook verifies X-Hub-Signature-256 over the raw body, then
// deploys every project tracking the pushed repo+branch with auto deploy on. Delivery IDs are
// deduplicated per project, and older still-queued deployments of the same
// project are superseded so a burst of pushes builds only the newest commit.
func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.HookLimit.Allow(s.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	sig := r.Header.Get("X-Hub-Signature-256")
	if !crypto.VerifyGitHubSignature(s.Cfg.WebhookSecret, rawBody, sig) &&
		(s.Cfg.GitHubAppWebhookSecret == "" || !crypto.VerifyGitHubSignature(s.Cfg.GitHubAppWebhookSecret, rawBody, sig)) {
		writeError(w, http.StatusUnauthorized, "invalid webhook signature")
		return
	}
	deliveryID := r.Header.Get("X-GitHub-Delivery")
	if deliveryID == "" || len(deliveryID) > 100 {
		writeError(w, http.StatusBadRequest, "missing X-GitHub-Delivery header")
		return
	}
	event := r.Header.Get("X-GitHub-Event")
	switch event {
	case "ping":
		writeJSON(w, http.StatusOK, map[string]string{"status": "pong"})
		return
	case "installation":
		s.handleInstallationEvent(w, r, rawBody)
		return
	case "push":
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "unsupported event"})
		return
	}

	var payload struct {
		Ref        string `json:"ref"`
		After      string `json:"after"`
		HeadCommit struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		} `json:"head_commit"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		Installation struct {
			ID int64 `json:"id"`
		} `json:"installation"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json payload")
		return
	}
	if !repoNameRegex.MatchString(payload.Repository.FullName) {
		writeError(w, http.StatusBadRequest, "invalid repository full_name")
		return
	}
	if payload.After == strings.Repeat("0", 40) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "branch deletion"})
		return
	}
	if !commitSHARegex.MatchString(payload.After) {
		writeError(w, http.StatusBadRequest, "invalid commit sha in payload")
		return
	}
	branch := strings.TrimPrefix(payload.Ref, "refs/heads/")
	if branch == payload.Ref {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "non-branch ref"})
		return
	}
	projects, err := s.Store.ListProjectsByRepoBranch(r.Context(), payload.Repository.FullName, branch)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to look up projects")
		return
	}
	var accepted []*models.Deployment
	var duplicates []string
	queueFull := false
	autoOff, failed := 0, false
	for i := range projects {
		proj := &projects[i]
		// A project bound to an installation only accepts pushes delivered for it.
		if proj.GitHubInstallationID != 0 && payload.Installation.ID != 0 && proj.GitHubInstallationID != payload.Installation.ID {
			continue
		}
		if !proj.AutoDeploy {
			autoOff++
			continue
		}
		if existing, err := s.Store.GetDeploymentByDeliveryID(r.Context(), proj.ID, deliveryID); err == nil {
			duplicates = append(duplicates, existing.ID)
			continue
		}
		if proj.BuildMode == models.BuildModeGitHub {
			if skipActions.MatchString(payload.HeadCommit.Message) {
				autoOff++
				continue
			}
			dep, err := s.expectGitHubBuild(r.Context(), proj, deliveryID, payload.After, commitTitle(payload.HeadCommit.Message))
			if err != nil {
				s.Logger.Error("webhook deployment for GitHub build failed", "project", proj.ID, "error", err)
				failed = true
				continue
			}
			accepted = append(accepted, dep)
			continue
		}
		// Newer pushes supersede queued ones, so only the global bound applies.
		if err := s.checkQueueCapacity(r.Context(), proj.ID, false); err != nil {
			queueFull = true
			s.Logger.Warn("webhook push dropped: build queue is full", "project", proj.ID, "delivery_id", deliveryID)
			continue
		}
		message := ""
		if strings.EqualFold(payload.HeadCommit.ID, payload.After) {
			message = commitTitle(payload.HeadCommit.Message)
		}
		dep, err := s.enqueueWebhookDeployment(r.Context(), proj, deliveryID, payload.After, message)
		if err != nil {
			s.Logger.Error("webhook deployment enqueue failed", "project", proj.ID, "error", err)
			failed = true
			continue
		}
		accepted = append(accepted, dep)
	}
	switch {
	case len(accepted) > 0:
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "accepted", "deployments": accepted})
	case len(duplicates) > 0:
		writeJSON(w, http.StatusOK, map[string]any{"status": "duplicate_ignored", "deployment_id": duplicates[0], "deployment_ids": duplicates})
	case queueFull:
		// 503 shows up as a failed delivery on GitHub, where it can be redelivered.
		writeError(w, http.StatusServiceUnavailable, errQueueFull.Error())
	case len(projects) == 0:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "no matching project/branch"})
	case autoOff > 0 && !failed:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "auto deploy is off"})
	default:
		writeError(w, http.StatusInternalServerError, "failed to enqueue deployment job")
	}
}

// commitTitle is the first line of a commit message, without control
// characters and cut to 120 characters, for showing next to a deployment.
func commitTitle(message string) string {
	line, _, _ := strings.Cut(message, "\n")
	line = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, line)
	line = strings.TrimSpace(line)
	if r := []rune(line); len(r) > 120 {
		line = strings.TrimSpace(string(r[:119])) + "…"
	}
	return line
}

func (s *Server) enqueueWebhookDeployment(ctx context.Context, proj *models.Project, deliveryID, commitSHA, commitMessage string) (*models.Deployment, error) {
	depID, err := crypto.RandomHex(8)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	dep := &models.Deployment{
		ID:            "dep_" + depID,
		ProjectID:     proj.ID,
		CommitSHA:     commitSHA,
		Status:        models.StatusQueued,
		TriggerType:   "github_webhook",
		DeliveryID:    deliveryID,
		CommitMessage: commitMessage,
		StartedAt:     now,
	}
	if err := s.Store.CreateDeployment(ctx, dep); err != nil {
		return nil, fmt.Errorf("create deployment: %w", err)
	}
	if err := s.Store.EnqueueJob(ctx, &models.Job{
		ID: "job_" + depID, ProjectID: proj.ID, DeploymentID: dep.ID,
		Status: "pending", MaxAttempts: 3, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		dep.Status = models.StatusFailed
		dep.ErrorMessage = "failed to enqueue deployment job"
		dep.FinishedAt = &now
		_ = s.Store.UpdateDeployment(ctx, dep)
		return nil, err
	}
	if n, err := s.Store.SupersedeQueuedDeployments(ctx, proj.ID, dep.ID); err != nil {
		s.Logger.Warn("could not supersede older queued deployments", "project", proj.ID, "error", err)
	} else if n > 0 {
		s.Logger.Info("superseded older queued deployments", "project", proj.ID, "count", n)
	}
	_ = s.Store.RecordAudit(ctx, &models.AuditLog{
		ID: "aud_" + depID, ActorID: "github_webhook", Action: "deployment.trigger",
		ResourceType: "deployment", ResourceID: dep.ID,
		MetadataJSON: fmt.Sprintf(`{"delivery_id":%q,"commit_sha":%q}`, deliveryID, commitSHA), CreatedAt: now,
	})
	return dep, nil
}

// handleInstallationEvent unlinks an installation when it is removed on
// GitHub. New installations are linked through the setup redirect (or sync)
// so they are always tied to the ARVEDEPLOY user who installed them.
func (s *Server) handleInstallationEvent(w http.ResponseWriter, r *http.Request, rawBody []byte) {
	var payload struct {
		Action       string `json:"action"`
		Installation struct {
			ID      int64 `json:"id"`
			Account struct {
				Login string `json:"login"`
				Type  string `json:"type"`
			} `json:"account"`
		} `json:"installation"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil || payload.Installation.ID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid installation payload")
		return
	}
	switch payload.Action {
	case "deleted":
		if err := s.Store.DeleteGitHubInstallation(r.Context(), payload.Installation.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to unlink installation")
			return
		}
		audID, _ := crypto.RandomHex(8)
		_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
			ID: "aud_" + audID, ActorID: "github_webhook", Action: "github.app_uninstalled",
			ResourceType: "github_installation", ResourceID: strconv.FormatInt(payload.Installation.ID, 10),
			MetadataJSON: fmt.Sprintf(`{"account":%q}`, payload.Installation.Account.Login), CreatedAt: time.Now().UTC(),
		})
		writeJSON(w, http.StatusOK, map[string]string{"status": "unlinked"})
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "installation action " + payload.Action})
	}
}

// stopAfterDrain stops a replaced native release once in-flight requests had
// time to finish (nginx reloads gracefully). It runs in the background so the
// rollback request returns as soon as traffic has moved.
// switchActive re-applies nginx for the project's current active release
// under the traffic lock, so it cannot undo a concurrent deploy or rollback.
func (s *Server) switchActive(ctx context.Context, proj *models.Project) error {
	unlock, err := s.Store.LockProjectTraffic(ctx, proj.ID)
	if err != nil {
		return err
	}
	defer unlock()
	active, err := s.Store.GetActiveRelease(ctx, proj.ID)
	if err != nil {
		return err
	}
	return s.Switcher.Switch(ctx, proj, active)
}

func (s *Server) stopAfterDrain(projectID, releaseID string) {
	drain := s.Cfg.DrainTimeout
	rt := s.Runtime
	logger := s.Logger
	stop := func() {
		if err := rt.StopReleaseProcess(projectID, releaseID); err != nil && logger != nil {
			logger.Warn("failed to stop replaced release after drain", "project", projectID, "release", releaseID, "error", err)
		}
	}
	if drain <= 0 {
		stop()
		return
	}
	go func() {
		time.Sleep(drain)
		stop()
	}()
}

func (s *Server) githubClient() *github.Client {
	if s.GitHub != nil {
		return s.GitHub
	}
	return github.New(s.Cfg.GitHubAPIURL)
}

func (s *Server) handleGetGitHubConnection(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authorize(r, rbac.PermServerManage, ""); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	conn, err := s.Store.GetGitHubConnection(r.Context())
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"connected": false})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load GitHub connection")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"connected":   true,
		"account":     conn.Account,
		"key_version": conn.KeyVersion,
		"created_at":  conn.CreatedAt,
		"updated_at":  conn.UpdatedAt,
	})
}

func (s *Server) handleConnectGitHub(w http.ResponseWriter, r *http.Request) {
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &req, 4096); err != nil {
		writeError(w, http.StatusBadRequest, "invalid payload")
		return
	}
	token := strings.TrimSpace(req.Token)
	if !validGitHubToken(token) {
		writeError(w, http.StatusBadRequest, "token must be a GitHub token without whitespace")
		return
	}
	if len(s.MasterKey) != 32 {
		writeError(w, http.StatusInternalServerError, "credential encryption is not configured")
		return
	}
	account, err := s.githubClient().Identify(r.Context(), token)
	if err != nil {
		writeError(w, http.StatusBadRequest, "GitHub token could not be verified: "+err.Error())
		return
	}
	ciphertext, err := crypto.EncryptAESGCM(s.MasterKey, []byte(token))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encrypt GitHub token")
		return
	}
	now := time.Now().UTC()
	conn := &models.GitHubConnection{
		ID:              "default",
		Account:         account,
		TokenCiphertext: ciphertext,
		KeyVersion:      1,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.Store.SaveGitHubConnection(r.Context(), conn); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save GitHub connection")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "github.connect",
		ResourceType: "github_connection", ResourceID: "default",
		MetadataJSON: fmt.Sprintf(`{"account":%q}`, account), CreatedAt: now,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"connected": true,
		"account":   account,
	})
}

func (s *Server) handleDisconnectGitHub(w http.ResponseWriter, r *http.Request) {
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := s.Store.DeleteGitHubConnection(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete GitHub connection")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "github.disconnect",
		ResourceType: "github_connection", ResourceID: "default",
		MetadataJSON: "{}", CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]any{"connected": false})
}

func (s *Server) handleListGitHubRepos(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authorize(r, rbac.PermServerManage, ""); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if s.GitHubApp != nil {
		repos, err := s.listAppRepos(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, "failed to list GitHub repositories: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"repositories": repos, "source": "github_app"})
		return
	}
	token, err := s.decryptGitHubToken(r.Context())
	if err != nil {
		writeGitHubCredentialError(w, err)
		return
	}
	repos, err := s.githubClient().ListRepos(r.Context(), token)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to list GitHub repositories: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repositories": repos})
}

func (s *Server) handleListGitHubBranches(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authorize(r, rbac.PermServerManage, ""); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if err := build.ValidateRepoFullName(repo); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	owner, name, _ := strings.Cut(repo, "/")
	var (
		token string
		err   error
	)
	installationID, _ := strconv.ParseInt(r.URL.Query().Get("installation_id"), 10, 64)
	if installationID == 0 {
		installationID = s.resolveInstallationForRepo(r.Context(), repo)
	}
	if installationID > 0 {
		token, err = s.installationToken(r.Context(), installationID)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		token, err = s.decryptGitHubToken(r.Context())
		if err != nil {
			writeGitHubCredentialError(w, err)
			return
		}
	}
	branches, err := s.githubClient().ListBranches(r.Context(), token, owner, name)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to list GitHub branches: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"branches": branches})
}

func (s *Server) decryptGitHubToken(ctx context.Context) (string, error) {
	conn, err := s.Store.GetGitHubConnection(ctx)
	if err != nil {
		return "", err
	}
	if len(s.MasterKey) != 32 {
		return "", errors.New("credential encryption is not configured")
	}
	plain, err := crypto.DecryptAESGCM(s.MasterKey, conn.TokenCiphertext)
	if err != nil {
		return "", errors.New("stored GitHub credential cannot be decrypted")
	}
	if !validGitHubToken(string(plain)) {
		return "", errors.New("stored GitHub credential has an invalid format")
	}
	return string(plain), nil
}

func writeGitHubCredentialError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "GitHub is not connected")
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}

func validGitHubToken(token string) bool {
	if len(token) < 20 || len(token) > 4096 {
		return false
	}
	for _, r := range token {
		if r <= 0x20 || r >= 0x7f {
			return false
		}
	}
	return true
}

// handleUploadArtifact validates manifest + checksum and stages artifact safely.
func (s *Server) handleUploadArtifact(w http.ResponseWriter, r *http.Request) {
	// Bound the entire multipart body, not just the extracted artifact. Without
	// this, ParseMultipartForm buffers up to maxMemory in RAM and spills the
	// rest to temp files before the per-field checks below can run.
	r.Body = http.MaxBytesReader(w, r.Body, s.Cfg.MaxArtifactBytes+maxManifestBytes+(1<<20))
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
		writeError(w, http.StatusBadRequest, "invalid multipart form or size exceeded")
		return
	}
	if r.MultipartForm != nil {
		// Remove temp files created for parts that exceeded maxMultipartMemory.
		defer r.MultipartForm.RemoveAll()
	}
	manifestStr := r.FormValue("manifest")
	if len(manifestStr) == 0 || len(manifestStr) > maxManifestBytes {
		writeError(w, http.StatusBadRequest, "missing or oversized manifest")
		return
	}
	manifest, err := artifact.ParseAndValidateManifest([]byte(manifestStr), "")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Authorize against the claimed project before looking it up so an
	// authenticated user without membership cannot probe project existence or
	// preset configuration.
	actorID, err := s.authorize(r, rbac.PermDeployTrigger, manifest.ProjectID)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	project, err := s.Store.GetProject(r.Context(), manifest.ProjectID)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	if manifest.Preset != project.Preset {
		writeError(w, http.StatusBadRequest, "artifact preset does not match project preset")
		return
	}
	file, _, err := r.FormFile("artifact")
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing artifact file")
		return
	}
	defer file.Close()

	stagingDir := filepath.Join(s.Cfg.ReleasesDir, project.ID, "staging", manifest.CommitSHA)
	if !pathWithin(s.Cfg.ReleasesDir, stagingDir) {
		writeError(w, http.StatusBadRequest, "invalid staging path")
		return
	}
	if err := os.MkdirAll(stagingDir, 0o750); err != nil {
		writeError(w, http.StatusInternalServerError, "staging dir error")
		return
	}
	archivePath := filepath.Join(stagingDir, "artifact.tar.gz")
	out, err := os.OpenFile(archivePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to write artifact")
		return
	}
	_, copyErr := io.Copy(out, io.LimitReader(file, s.Cfg.MaxArtifactBytes))
	_ = out.Close()
	if copyErr != nil {
		writeError(w, http.StatusInternalServerError, "failed to save artifact")
		return
	}
	if err := artifact.VerifyFileSHA256(archivePath, manifest.SHA256); err != nil {
		_ = os.RemoveAll(stagingDir)
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := artifact.SafeExtractTarGz(archivePath, filepath.Join(stagingDir, "unpacked"), s.Cfg.MaxArtifactBytes); err != nil {
		_ = os.RemoveAll(stagingDir)
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Persist the validated manifest next to the artifact so the worker can
	// resolve the declared entrypoint without trusting the uploaded archive.
	if err := os.WriteFile(filepath.Join(stagingDir, "manifest.json"), []byte(manifestStr), 0o640); err != nil {
		_ = os.RemoveAll(stagingDir)
		writeError(w, http.StatusInternalServerError, "failed to store artifact manifest")
		return
	}
	// Mark the artifact as uploaded so the worker deploys it as is, even for
	// a project that also builds from its repository.
	if err := os.WriteFile(filepath.Join(stagingDir, artifact.UploadedMarker), nil, 0o640); err != nil {
		_ = os.RemoveAll(stagingDir)
		writeError(w, http.StatusInternalServerError, "failed to store artifact manifest")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{ID: "aud_" + audID, ActorID: actorID, Action: "artifact.upload", ResourceType: "project", ResourceID: project.ID, MetadataJSON: fmt.Sprintf(`{"commit_sha":%q}`, manifest.CommitSHA), CreatedAt: time.Now().UTC()})
	writeJSON(w, http.StatusCreated, map[string]string{
		"status":     "accepted",
		"project_id": manifest.ProjectID,
		"commit_sha": manifest.CommitSHA,
		"sha256":     manifest.SHA256,
	})
}

func pathWithin(root, target string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func decodeJSON(r *http.Request, dst any, maxBytes int64) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBytes))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
