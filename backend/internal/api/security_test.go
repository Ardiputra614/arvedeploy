package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/config"
	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

func newTestServer(t *testing.T, st store.Store) *Server {
	t.Helper()
	cfg := &config.Config{
		Env:              "development",
		AccessMode:       "both",
		SSLMode:          "off",
		ApplyConcurrency: 1,
		WebhookSecret:    "test-secret",
		MasterKeyHex:     strings.Repeat("22", 32),
		SessionTTL:       time.Hour,
		MaxArtifactBytes: 1 << 20,
		ReleasesDir:      t.TempDir(),
		DataDir:          t.TempDir(),
		// Never look at the machine's real /etc/letsencrypt in tests.
		CertRoot: t.TempDir(),
	}
	srv, err := NewServer(cfg, st, testMetrics{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func attachSession(t *testing.T, srv *Server, userID string) (*http.Cookie, string) {
	t.Helper()
	csrf := "csrf-token"
	if err := srv.Sessions.Put(context.Background(), "session-"+userID, Session{
		UserID:    userID,
		CSRFToken: csrf,
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookieName, Value: "session-" + userID}, csrf
}

func artifactManifest(projectID string) string {
	return fmt.Sprintf(`{"schema_version":1,"project_id":%q,"commit_sha":%q,"preset":"go-binary","artifact":"app.tar.gz","sha256":%q,"created_at":"2026-01-01T00:00:00Z","entrypoint":"bin/app"}`,
		projectID, strings.Repeat("a", 40), strings.Repeat("b", 64))
}

func multipartManifestRequest(t *testing.T, projectID string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("manifest", artifactManifest(projectID)); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestArtifactUploadRequiresAuthentication(t *testing.T) {
	srv := newTestServer(t, store.NewMemoryStore())
	req := multipartManifestRequest(t, "p1")
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without session, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestArtifactUploadRequiresProjectPermission(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "p1", Name: "One", Slug: "one", Preset: models.PresetGoBinary, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleDeveloper, ScopeType: "project", ScopeID: "p2"})

	srv := newTestServer(t, st)
	cookie, _ := attachSession(t, srv, "u1")
	req := multipartManifestRequest(t, "p1")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for project without permission, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestArtifactUploadRejectsUnauthorizedProjectBeforeLookup(t *testing.T) {
	srv := newTestServer(t, store.NewMemoryStore())
	cookie, csrf := attachSession(t, srv, "u1")
	req := multipartManifestRequest(t, "does-not-exist")
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	// Authorization happens before the project lookup so an authenticated user
	// without membership cannot probe whether a project exists.
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized project, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestNotificationsAreScopedToProjects(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "p1", Name: "One", Slug: "one", Preset: models.PresetGoBinary, Status: "active"})
	_ = st.CreateProject(ctx, &models.Project{ID: "p2", Name: "Two", Slug: "two", Preset: models.PresetGoBinary, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleViewer, ScopeType: "project", ScopeID: "p1"})
	_ = st.AddNotification(ctx, &models.Notification{ID: "n1", ProjectID: "p1", Severity: "info", Title: "one", Message: "one", CreatedAt: time.Now().UTC()})
	_ = st.AddNotification(ctx, &models.Notification{ID: "n2", ProjectID: "p2", Severity: "info", Title: "two", Message: "two", CreatedAt: time.Now().UTC()})
	_ = st.AddNotification(ctx, &models.Notification{ID: "n3", Severity: "warning", Title: "server", Message: "global", CreatedAt: time.Now().UTC()})

	srv := newTestServer(t, st)
	cookie, _ := attachSession(t, srv, "u1")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/notifications", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"id":"n1"`) {
		t.Fatalf("expected project p1 notification, got %s", body)
	}
	if strings.Contains(body, `"id":"n2"`) {
		t.Fatalf("must not leak notification from project p2: %s", body)
	}
	if strings.Contains(body, `"id":"n3"`) {
		t.Fatalf("must not expose global server notification to project viewer: %s", body)
	}
}

func TestClientIPIgnoresSpoofedForwardedFor(t *testing.T) {
	srv := newTestServer(t, store.NewMemoryStore())
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.10:5555"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")

	if got := srv.clientIP(req); got != "203.0.113.10" {
		t.Fatalf("expected direct client IP, got %q", got)
	}

	// Request came through loopback proxy; only loopback is trusted by default,
	// so the nearest untrusted hop (10.0.0.1) must be returned, not the spoofable left-most value.
	trusted := httptest.NewRequest(http.MethodGet, "/", nil)
	trusted.RemoteAddr = "127.0.0.1:5555"
	trusted.Header.Set("X-Forwarded-For", "1.2.3.4, 10.0.0.1")
	if got := srv.clientIP(trusted); got != "10.0.0.1" {
		t.Fatalf("expected nearest untrusted client IP, got %q", got)
	}

	// When the proxy chain is explicitly trusted, return the real client IP.
	srv.Cfg.TrustedProxies = []string{"127.0.0.1", "10.0.0.1"}
	if got := srv.clientIP(trusted); got != "1.2.3.4" {
		t.Fatalf("expected forwarded client IP from trusted proxy chain, got %q", got)
	}
}

func TestSessionSurvivesServerRestart(t *testing.T) {
	st := store.NewMemoryStore()
	hash, err := crypto.HashPassword("correct-horse-battery")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(context.Background(), &models.User{ID: "u1", Email: "u1@example.com", PasswordHash: hash, Status: "active"}); err != nil {
		t.Fatal(err)
	}

	srv1 := newTestServer(t, st)
	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"u1@example.com","password":"correct-horse-battery"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	srv1.Router().ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("login did not set a session cookie")
	}

	// A new Server instance with the same store simulates an API restart.
	srv2 := newTestServer(t, st)
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	meReq.AddCookie(sessionCookie)
	meRec := httptest.NewRecorder()
	srv2.Router().ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("expected session to survive restart, got %d: %s", meRec.Code, meRec.Body.String())
	}
	if !strings.Contains(meRec.Body.String(), `"id":"u1"`) {
		t.Fatalf("expected user u1, got %s", meRec.Body.String())
	}
}

func TestProjectScopedAccessIsNotSharedAcrossProjects(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "p1", Name: "One", Slug: "one", Preset: models.PresetGoBinary, Status: "active"})
	_ = st.CreateProject(ctx, &models.Project{ID: "p2", Name: "Two", Slug: "two", Preset: models.PresetGoBinary, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleViewer, ScopeType: "project", ScopeID: "p1"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m2", UserID: "u2", Role: models.RoleDeveloper, ScopeType: "project", ScopeID: "p1"})

	srv := newTestServer(t, st)

	// Viewer can read their own project's env (masked) but not another project.
	viewerCookie, _ := attachSession(t, srv, "u1")
	own := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/env", nil)
	own.AddCookie(viewerCookie)
	ownRec := httptest.NewRecorder()
	srv.Router().ServeHTTP(ownRec, own)
	if ownRec.Code != http.StatusOK {
		t.Fatalf("expected viewer to read own project env, got %d: %s", ownRec.Code, ownRec.Body.String())
	}

	other := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p2/env", nil)
	other.AddCookie(viewerCookie)
	otherRec := httptest.NewRecorder()
	srv.Router().ServeHTTP(otherRec, other)
	if otherRec.Code != http.StatusForbidden {
		t.Fatalf("expected cross-project env read to be forbidden, got %d: %s", otherRec.Code, otherRec.Body.String())
	}

	// Developer can deploy their own project but not another project.
	devCookie, devCSRF := attachSession(t, srv, "u2")
	deployOwn := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/deployments", strings.NewReader(`{"commit_sha":"manual-trigger"}`))
	deployOwn.AddCookie(devCookie)
	deployOwn.Header.Set("X-CSRF-Token", devCSRF)
	deployOwnRec := httptest.NewRecorder()
	srv.Router().ServeHTTP(deployOwnRec, deployOwn)
	if deployOwnRec.Code != http.StatusAccepted {
		t.Fatalf("expected developer to deploy own project, got %d: %s", deployOwnRec.Code, deployOwnRec.Body.String())
	}

	deployOther := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p2/deployments", strings.NewReader(`{"commit_sha":"manual-trigger"}`))
	deployOther.AddCookie(devCookie)
	deployOther.Header.Set("X-CSRF-Token", devCSRF)
	deployOtherRec := httptest.NewRecorder()
	srv.Router().ServeHTTP(deployOtherRec, deployOther)
	if deployOtherRec.Code != http.StatusForbidden {
		t.Fatalf("expected cross-project deploy to be forbidden, got %d: %s", deployOtherRec.Code, deployOtherRec.Body.String())
	}
}

func TestEnvWriteRequiresProjectExistence(t *testing.T) {
	st := store.NewMemoryStore()
	_ = st.AddMembership(context.Background(), &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleOwner, ScopeType: "global"})
	srv := newTestServer(t, st)
	cookie, csrf := attachSession(t, srv, "u1")
	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/missing/env/FOO", strings.NewReader(`{"value":"bar","scope":"runtime"}`))
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown project, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestEnvResponsesNeverLeakPlaintext(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "p1", Name: "One", Slug: "one", Preset: models.PresetGoBinary, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleOwner, ScopeType: "global"})
	srv := newTestServer(t, st)
	cookie, csrf := attachSession(t, srv, "u1")

	const secret = "super-secret-value"
	put := httptest.NewRequest(http.MethodPut, "/api/v1/projects/p1/env/DATABASE_URL", strings.NewReader(`{"value":"`+secret+`","scope":"runtime"}`))
	put.AddCookie(cookie)
	put.Header.Set("X-CSRF-Token", csrf)
	putRec := httptest.NewRecorder()
	srv.Router().ServeHTTP(putRec, put)
	if putRec.Code != http.StatusOK {
		t.Fatalf("expected env upsert to succeed, got %d: %s", putRec.Code, putRec.Body.String())
	}
	if strings.Contains(putRec.Body.String(), secret) {
		t.Fatalf("env upsert response leaked plaintext: %s", putRec.Body.String())
	}

	get := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/env", nil)
	get.AddCookie(cookie)
	getRec := httptest.NewRecorder()
	srv.Router().ServeHTTP(getRec, get)
	if getRec.Code != http.StatusOK {
		t.Fatalf("expected env list to succeed, got %d: %s", getRec.Code, getRec.Body.String())
	}
	if strings.Contains(getRec.Body.String(), secret) {
		t.Fatalf("env list response leaked plaintext: %s", getRec.Body.String())
	}
	if !strings.Contains(getRec.Body.String(), "DATABASE_URL") {
		t.Fatalf("expected env key in response, got %s", getRec.Body.String())
	}
}

func TestLoginCreatesSessionAndLogoutInvalidates(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	pw, err := crypto.HashPassword("StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	_ = st.CreateUser(ctx, &models.User{ID: "u1", Email: "a@b.com", PasswordHash: pw, Status: "active", CreatedAt: time.Now().UTC()})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleOwner, ScopeType: "global", ScopeID: ""})
	srv := newTestServer(t, st)

	loginBody := bytes.NewBufferString(`{"email":"a@b.com","password":"StrongPass123!"}`)
	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", loginBody)
	loginRec := httptest.NewRecorder()
	srv.Router().ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login expected 200 got %d: %s", loginRec.Code, loginRec.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("expected session cookie")
	}
	var loginResp map[string]any
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginResp); err != nil {
		t.Fatal(err)
	}
	csrf, _ := loginResp["csrf_token"].(string)
	if csrf == "" {
		t.Fatal("expected csrf token")
	}

	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	meReq.AddCookie(sessionCookie)
	meRec := httptest.NewRecorder()
	srv.Router().ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("me expected 200 got %d: %s", meRec.Code, meRec.Body.String())
	}

	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.AddCookie(sessionCookie)
	logoutReq.Header.Set("X-CSRF-Token", csrf)
	logoutRec := httptest.NewRecorder()
	srv.Router().ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout expected 200 got %d: %s", logoutRec.Code, logoutRec.Body.String())
	}

	meReq2 := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	meReq2.AddCookie(sessionCookie)
	meRec2 := httptest.NewRecorder()
	srv.Router().ServeHTTP(meRec2, meReq2)
	if meRec2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", meRec2.Code)
	}
}

func TestMutationRequiresCSRF(t *testing.T) {
	st := store.NewMemoryStore()
	_ = st.CreateProject(context.Background(), &models.Project{ID: "p1", Name: "One", Slug: "one", Preset: models.PresetGoBinary, Status: "active"})
	srv := newTestServer(t, st)
	cookie, _ := attachSession(t, srv, "u1")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/deployments", strings.NewReader(`{"commit_sha":"manual-trigger"}`))
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF token, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutEnvRejectsReservedPrefix(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "p1", Name: "One", Slug: "one", Preset: models.PresetLaravel, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleOwner, ScopeType: "global"})
	srv := newTestServer(t, st)
	cookie, csrf := attachSession(t, srv, "u1")
	for key, want := range map[string]int{"ARVEDEPLOY_DATABASE": http.StatusBadRequest, "ARV_LARAVEL_QUEUE": http.StatusOK} {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/p1/env/"+key, strings.NewReader(`{"value":"0"}`))
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: got %d, want %d (%s)", key, rec.Code, want, rec.Body.String())
		}
	}
}
