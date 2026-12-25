package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/github"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// fakeGitHub serves the github.com login endpoints and the REST API used by
// sign-in, app installation, repository listing, and branch listing.
type fakeGitHub struct {
	*httptest.Server
	mu          sync.Mutex
	devicePolls int
	userID      int64
	userLogin   string
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{userID: 4242, userLogin: "octo"}
	mux := http.NewServeMux()
	mux.HandleFunc("/login/device/code", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"device_code":"dev-secret","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
	})
	mux.HandleFunc("/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code") != "" {
			if r.Form.Get("code") != "good-code" {
				_, _ = w.Write([]byte(`{"error":"bad_verification_code"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"ghu_webtoken_aaaaaaaaaaaa"}`))
			return
		}
		if r.Form.Get("device_code") != "dev-secret" {
			_, _ = w.Write([]byte(`{"error":"incorrect_device_code"}`))
			return
		}
		f.mu.Lock()
		f.devicePolls++
		n := f.devicePolls
		f.mu.Unlock()
		if n == 1 {
			_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"ghu_devicetoken_aaaaaaaaa"}`))
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghu_") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"id": f.userID, "login": f.userLogin})
	})
	mux.HandleFunc("/app/installations/77", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":77,"account":{"login":"acme","type":"Organization"}}`))
	})
	mux.HandleFunc("/app/installations", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"id":77,"account":{"login":"acme","type":"Organization"}}]`))
	})
	mux.HandleFunc("/app/installations/77/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_installtoken_aaaaaaaa", "expires_at": time.Now().Add(time.Hour)})
	})
	mux.HandleFunc("/installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghs_installtoken_aaaaaaaa" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"repositories":[{"full_name":"acme/web","private":true,"default_branch":"main"}]}`))
	})
	mux.HandleFunc("/repos/acme/web/branches", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghs_installtoken_aaaaaaaa" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[{"name":"main","protected":true},{"name":"dev"}]`))
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func withGitHub(t *testing.T, srv *Server, f *fakeGitHub) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	srv.GitHub = github.New(f.URL)
	srv.GitHubApp = &github.App{ID: 1, Slug: "arvedeploy-test", PrivateKey: key, Client: github.New(f.URL)}
	srv.GitHubLogin = &github.Login{BaseURL: f.URL, ClientID: "Iv1.test", ClientSecret: "secret"}
	srv.Cfg.PublicURL = "https://panel.example.com"
	srv.Cfg.GitHubAllowedLogins = []string{"octo"}
}

func doJSON(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie, csrf string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func sessionCookieFrom(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName && c.Value != "" {
			return c
		}
	}
	return nil
}

func TestAuthProvidersReflectConfiguration(t *testing.T) {
	srv := newTestServer(t, store.NewMemoryStore())
	rec := doJSON(t, srv.Router(), http.MethodGet, "/api/v1/auth/providers", nil, nil, "")
	if !strings.Contains(rec.Body.String(), `"device":false`) || !strings.Contains(rec.Body.String(), `"web":false`) {
		t.Fatalf("expected github login disabled: %s", rec.Body.String())
	}
	withGitHub(t, srv, newFakeGitHub(t))
	rec = doJSON(t, srv.Router(), http.MethodGet, "/api/v1/auth/providers", nil, nil, "")
	if !strings.Contains(rec.Body.String(), `"device":true`) || !strings.Contains(rec.Body.String(), `"web":true`) {
		t.Fatalf("expected github login enabled: %s", rec.Body.String())
	}
}

func TestGitHubDeviceLoginCreatesOwnerAndSession(t *testing.T) {
	st := store.NewMemoryStore()
	srv := newTestServer(t, st)
	withGitHub(t, srv, newFakeGitHub(t))
	h := srv.Router()

	start := doJSON(t, h, http.MethodPost, "/api/v1/auth/github/device", nil, nil, "")
	if start.Code != http.StatusOK {
		t.Fatalf("device start: %d %s", start.Code, start.Body.String())
	}
	if strings.Contains(start.Body.String(), "dev-secret") {
		t.Fatal("device_code must never be returned to the browser")
	}
	var started struct {
		LoginID  string `json:"login_id"`
		UserCode string `json:"user_code"`
	}
	_ = json.Unmarshal(start.Body.Bytes(), &started)
	if started.UserCode != "ABCD-1234" || len(started.LoginID) != 64 {
		t.Fatalf("unexpected start response: %s", start.Body.String())
	}

	pending := doJSON(t, h, http.MethodPost, "/api/v1/auth/github/device/poll", map[string]string{"login_id": started.LoginID}, nil, "")
	if pending.Code != http.StatusAccepted || !strings.Contains(pending.Body.String(), `"pending"`) {
		t.Fatalf("expected pending, got %d %s", pending.Code, pending.Body.String())
	}
	done := doJSON(t, h, http.MethodPost, "/api/v1/auth/github/device/poll", map[string]string{"login_id": started.LoginID}, nil, "")
	if done.Code != http.StatusOK || !strings.Contains(done.Body.String(), `"authorized"`) {
		t.Fatalf("expected authorized, got %d %s", done.Code, done.Body.String())
	}
	cookie := sessionCookieFrom(done)
	if cookie == nil {
		t.Fatal("no session cookie set")
	}
	user, err := st.GetUserByGitHubID(context.Background(), 4242)
	if err != nil || user.GitHubLogin != "octo" {
		t.Fatalf("user not created: %+v %v", user, err)
	}
	ms, _ := st.ListMemberships(context.Background(), user.ID)
	if len(ms) != 1 || ms[0].Role != models.RoleOwner || ms[0].ScopeType != "global" {
		t.Fatalf("unexpected memberships: %+v", ms)
	}
	me := doJSON(t, h, http.MethodGet, "/api/v1/me", nil, cookie, "")
	if me.Code != http.StatusOK {
		t.Fatalf("session not usable: %d", me.Code)
	}
	// The login id is single-use.
	again := doJSON(t, h, http.MethodPost, "/api/v1/auth/github/device/poll", map[string]string{"login_id": started.LoginID}, nil, "")
	if again.Code != http.StatusGone {
		t.Fatalf("expected login id to be consumed, got %d", again.Code)
	}
}

func TestGitHubLoginRejectsAccountsNotAllowed(t *testing.T) {
	st := store.NewMemoryStore()
	srv := newTestServer(t, st)
	f := newFakeGitHub(t)
	withGitHub(t, srv, f)
	f.userLogin = "mallory"
	f.userID = 666
	h := srv.Router()
	start := doJSON(t, h, http.MethodPost, "/api/v1/auth/github/device", nil, nil, "")
	var started struct {
		LoginID string `json:"login_id"`
	}
	_ = json.Unmarshal(start.Body.Bytes(), &started)
	_ = doJSON(t, h, http.MethodPost, "/api/v1/auth/github/device/poll", map[string]string{"login_id": started.LoginID}, nil, "")
	rec := doJSON(t, h, http.MethodPost, "/api/v1/auth/github/device/poll", map[string]string{"login_id": started.LoginID}, nil, "")
	if rec.Code != http.StatusForbidden || sessionCookieFrom(rec) != nil {
		t.Fatalf("expected 403 without session, got %d %s", rec.Code, rec.Body.String())
	}
	if n, _ := st.CountUsers(context.Background()); n != 0 {
		t.Fatalf("no user may be created, got %d", n)
	}
}

func TestGitHubWebLoginRequiresMatchingStateCookie(t *testing.T) {
	st := store.NewMemoryStore()
	srv := newTestServer(t, st)
	withGitHub(t, srv, newFakeGitHub(t))
	h := srv.Router()

	rec := doJSON(t, h, http.MethodGet, "/api/v1/auth/github/login", nil, nil, "")
	if rec.Code != http.StatusFound {
		t.Fatalf("expected redirect, got %d %s", rec.Code, rec.Body.String())
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	state := loc.Query().Get("state")
	if state == "" || loc.Query().Get("redirect_uri") != "https://panel.example.com/api/v1/auth/github/callback" {
		t.Fatalf("unexpected authorize url: %s", loc)
	}
	var stateCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == oauthStateCookie {
			stateCookie = c
		}
	}
	if stateCookie == nil || stateCookie.Value != state || !stateCookie.HttpOnly {
		t.Fatal("state cookie missing or not bound to state")
	}

	// Without the browser's state cookie (login CSRF), the callback fails.
	csrfAttempt := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?code=good-code&state="+state, nil)
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, csrfAttempt)
	if !strings.Contains(csrfRec.Header().Get("Location"), "login_error=invalid_state") || sessionCookieFrom(csrfRec) != nil {
		t.Fatalf("callback without state cookie must fail, got %s", csrfRec.Header().Get("Location"))
	}

	// The state was not consumed by the rejected attempt only if cookie checks
	// happen first; start a fresh login to test the success path.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/auth/github/login", nil, nil, "")
	loc, _ = url.Parse(rec.Header().Get("Location"))
	state = loc.Query().Get("state")
	cb := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?code=good-code&state="+state, nil)
	cb.AddCookie(&http.Cookie{Name: oauthStateCookie, Value: state})
	cbRec := httptest.NewRecorder()
	h.ServeHTTP(cbRec, cb)
	if cbRec.Header().Get("Location") != "/" || sessionCookieFrom(cbRec) == nil {
		t.Fatalf("expected successful login redirect, got %d %s", cbRec.Code, cbRec.Header().Get("Location"))
	}

	// Replaying the same state fails.
	replay := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?code=good-code&state="+state, nil)
	replay.AddCookie(&http.Cookie{Name: oauthStateCookie, Value: state})
	replayRec := httptest.NewRecorder()
	h.ServeHTTP(replayRec, replay)
	if !strings.Contains(replayRec.Header().Get("Location"), "invalid_state") {
		t.Fatalf("state replay must fail, got %s", replayRec.Header().Get("Location"))
	}
}

func TestGitHubAppInstallSetupReposAndBranches(t *testing.T) {
	st := store.NewMemoryStore()
	seedGitHubOwner(t, st, models.RoleOwner)
	srv := newTestServer(t, st)
	withGitHub(t, srv, newFakeGitHub(t))
	h := srv.Router()
	cookie, csrf := attachSession(t, srv, "u1")

	install := doJSON(t, h, http.MethodPost, "/api/v1/github/app/install", nil, cookie, csrf)
	if install.Code != http.StatusOK {
		t.Fatalf("install: %d %s", install.Code, install.Body.String())
	}
	var body struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(install.Body.Bytes(), &body)
	u, _ := url.Parse(body.URL)
	state := u.Query().Get("state")
	if !strings.HasPrefix(body.URL, "https://github.com/apps/arvedeploy-test/installations/new") || state == "" {
		t.Fatalf("unexpected install url %s", body.URL)
	}

	// Another user cannot complete this user's installation.
	seedOther := &models.Membership{ID: "m-other", UserID: "u2", Role: models.RoleOwner, ScopeType: "global"}
	_ = st.AddMembership(context.Background(), seedOther)
	otherCookie, _ := attachSession(t, srv, "u2")
	wrong := doJSON(t, h, http.MethodGet, "/api/v1/github/app/setup?installation_id=77&setup_action=install&state="+state, nil, otherCookie, "")
	if !strings.Contains(wrong.Header().Get("Location"), "invalid_state") {
		t.Fatalf("other user must not complete installation: %s", wrong.Header().Get("Location"))
	}

	// The state was consumed by the failed attempt; start again.
	install = doJSON(t, h, http.MethodPost, "/api/v1/github/app/install", nil, cookie, csrf)
	_ = json.Unmarshal(install.Body.Bytes(), &body)
	u, _ = url.Parse(body.URL)
	state = u.Query().Get("state")
	setup := doJSON(t, h, http.MethodGet, "/api/v1/github/app/setup?installation_id=77&setup_action=install&state="+state, nil, cookie, "")
	if setup.Header().Get("Location") != "/?github_install=ok" {
		t.Fatalf("setup failed: %d %s", setup.Code, setup.Header().Get("Location"))
	}
	inst, err := st.GetGitHubInstallation(context.Background(), 77)
	if err != nil || inst.AccountLogin != "acme" || inst.CreatedBy != "u1" {
		t.Fatalf("installation not stored: %+v %v", inst, err)
	}

	repos := doJSON(t, h, http.MethodGet, "/api/v1/github/repos", nil, cookie, "")
	if repos.Code != http.StatusOK || !strings.Contains(repos.Body.String(), `"installation_id":77`) || !strings.Contains(repos.Body.String(), "acme/web") {
		t.Fatalf("repos: %d %s", repos.Code, repos.Body.String())
	}
	if strings.Contains(repos.Body.String(), "ghs_") {
		t.Fatal("installation token leaked in response")
	}
	branches := doJSON(t, h, http.MethodGet, "/api/v1/github/branches?repo=acme/web", nil, cookie, "")
	if branches.Code != http.StatusOK || !strings.Contains(branches.Body.String(), `"dev"`) {
		t.Fatalf("branches: %d %s", branches.Code, branches.Body.String())
	}

	// Creating a project resolves the installation from the repo owner.
	srv.Cfg.AppsDomain = "apps.example.com"
	create := doJSON(t, h, http.MethodPost, "/api/v1/projects", map[string]any{
		"name": "Web", "slug": "web", "repo_full_name": "acme/web", "branch": "main", "preset": "react-static",
	}, cookie, csrf)
	if create.Code != http.StatusCreated || !strings.Contains(create.Body.String(), `"github_installation_id":77`) {
		t.Fatalf("create project: %d %s", create.Code, create.Body.String())
	}
	var proj models.Project
	_ = json.Unmarshal(create.Body.Bytes(), &proj)
	domains, _ := st.ListDomains(context.Background(), proj.ID)
	if len(domains) != 1 || domains[0].Hostname != "web.apps.example.com" {
		t.Fatalf("apps domain not assigned: %+v", domains)
	}
	if proj.HealthCheckPath != "/" {
		t.Fatalf("static projects default to / health check, got %s", proj.HealthCheckPath)
	}

	// An unlinked installation id is rejected.
	bad := doJSON(t, h, http.MethodPost, "/api/v1/projects", map[string]any{
		"name": "X", "slug": "x", "repo_full_name": "acme/web", "branch": "main", "preset": "react-static", "github_installation_id": 999,
	}, cookie, csrf)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected unlinked installation to be rejected, got %d", bad.Code)
	}
}

func TestGitHubAppEndpointsRequireServerManage(t *testing.T) {
	st := store.NewMemoryStore()
	seedGitHubOwner(t, st, models.RoleViewer)
	srv := newTestServer(t, st)
	withGitHub(t, srv, newFakeGitHub(t))
	cookie, csrf := attachSession(t, srv, "u1")
	rec := doJSON(t, srv.Router(), http.MethodPost, "/api/v1/github/app/install", nil, cookie, csrf)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer must not install the app, got %d", rec.Code)
	}
	rec = doJSON(t, srv.Router(), http.MethodPost, "/api/v1/github/app/sync", nil, cookie, csrf)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer must not sync installations, got %d", rec.Code)
	}
}

func TestGitHubAppSyncLinksExistingInstallations(t *testing.T) {
	st := store.NewMemoryStore()
	seedGitHubOwner(t, st, models.RoleOwner)
	srv := newTestServer(t, st)
	withGitHub(t, srv, newFakeGitHub(t))
	cookie, csrf := attachSession(t, srv, "u1")
	rec := doJSON(t, srv.Router(), http.MethodPost, "/api/v1/github/app/sync", nil, cookie, csrf)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"account_login":"acme"`) {
		t.Fatalf("sync: %d %s", rec.Code, rec.Body.String())
	}
}

func webhookRequest(t *testing.T, h http.Handler, event, delivery string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", signWebhook("test-secret", body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", event)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestWebhookDeploysEveryMatchingProjectAndSupersedes(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	for _, p := range []models.Project{
		{ID: "p-web", Slug: "web", RepoFullName: "acme/mono", Branch: "main", Preset: models.PresetReactStatic, Status: "active", GitHubInstallationID: 77},
		{ID: "p-api", Slug: "api", RepoFullName: "acme/mono", Branch: "main", Preset: models.PresetGoBinary, Status: "active", GitHubInstallationID: 77},
		{ID: "p-other", Slug: "other", RepoFullName: "acme/mono", Branch: "main", Preset: models.PresetGoBinary, Status: "active", GitHubInstallationID: 99},
		{ID: "p-paused", Slug: "paused", RepoFullName: "acme/mono", Branch: "main", Preset: models.PresetGoBinary, Status: "paused"},
	} {
		p := p
		if err := st.CreateProject(ctx, &p); err != nil {
			t.Fatal(err)
		}
	}
	srv := newTestServer(t, st)
	h := srv.Router()

	push := func(sha string) []byte {
		return []byte(`{"ref":"refs/heads/main","after":"` + sha + `","repository":{"full_name":"acme/mono"},"installation":{"id":77}}`)
	}
	rec := webhookRequest(t, h, "push", "d1", push(strings.Repeat("a", 40)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("push: %d %s", rec.Code, rec.Body.String())
	}
	var res struct {
		Deployments []models.Deployment `json:"deployments"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	got := map[string]bool{}
	for _, d := range res.Deployments {
		got[d.ProjectID] = true
	}
	if len(res.Deployments) != 2 || !got["p-web"] || !got["p-api"] {
		t.Fatalf("expected web+api deployments only, got %+v", res.Deployments)
	}

	// A second push before the worker ran supersedes the first deployment.
	rec = webhookRequest(t, h, "push", "d2", push(strings.Repeat("b", 40)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("second push: %d", rec.Code)
	}
	deps, _ := st.ListDeployments(ctx, "p-web")
	statuses := map[models.DeploymentStatus]int{}
	for _, d := range deps {
		statuses[d.Status]++
	}
	if statuses[models.StatusSuperseded] != 1 || statuses[models.StatusQueued] != 1 {
		t.Fatalf("expected one superseded and one queued, got %+v", statuses)
	}

	// Redelivery of d2 is deduplicated.
	rec = webhookRequest(t, h, "push", "d2", push(strings.Repeat("b", 40)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "duplicate_ignored") {
		t.Fatalf("redelivery: %d %s", rec.Code, rec.Body.String())
	}

	// A project with auto deploy off is skipped; the others still deploy.
	if err := st.SetProjectAutoDeploy(ctx, "p-web", false); err != nil {
		t.Fatal(err)
	}
	rec = webhookRequest(t, h, "push", "d3", push(strings.Repeat("c", 40)))
	if after, _ := st.ListDeployments(ctx, "p-web"); rec.Code != http.StatusAccepted || len(after) != len(deps) {
		t.Fatalf("auto deploy off: %d, p-web deployments %d", rec.Code, len(after))
	}
	// With every project off the push is ignored, not an error on GitHub.
	if err := st.SetProjectAutoDeploy(ctx, "p-api", false); err != nil {
		t.Fatal(err)
	}
	rec = webhookRequest(t, h, "push", "d4", push(strings.Repeat("d", 40)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "auto deploy is off") {
		t.Fatalf("all off: %d %s", rec.Code, rec.Body.String())
	}
}

func TestWebhookInstallationDeletedUnlinks(t *testing.T) {
	st := store.NewMemoryStore()
	_ = st.SaveGitHubInstallation(context.Background(), &models.GitHubInstallation{ID: 77, AccountLogin: "acme"})
	srv := newTestServer(t, st)
	rec := webhookRequest(t, srv.Router(), "installation", "d-inst", []byte(`{"action":"deleted","installation":{"id":77,"account":{"login":"acme"}}}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("installation event: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := st.GetGitHubInstallation(context.Background(), 77); err == nil {
		t.Fatal("installation should be unlinked")
	}
}

func TestMeReturnsSessionCSRFToken(t *testing.T) {
	st := store.NewMemoryStore()
	_ = st.CreateUser(context.Background(), &models.User{ID: "u1", Email: "a@example.com", Status: "active"})
	srv := newTestServer(t, st)
	cookie, csrf := attachSession(t, srv, "u1")
	rec := doJSON(t, srv.Router(), http.MethodGet, "/api/v1/me", nil, cookie, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"csrf_token":"`+csrf+`"`) {
		t.Fatalf("me: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("me must not be readable cross-origin")
	}
}

func TestQueueLimits(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	seedGitHubOwner(t, st, models.RoleOwner)
	for _, id := range []string{"p1", "p2"} {
		_ = st.CreateProject(ctx, &models.Project{ID: id, Slug: id, RepoFullName: "acme/" + id, Branch: "main", Preset: models.PresetReactStatic, Status: "active"})
	}
	srv := newTestServer(t, st)
	srv.Cfg.MaxQueuedPerProject = 2
	srv.Cfg.MaxQueuedJobs = 3
	h := srv.Router()
	cookie, csrf := attachSession(t, srv, "u1")
	trigger := func(p string) int {
		return doJSON(t, h, http.MethodPost, "/api/v1/projects/"+p+"/deployments", map[string]string{"commit_sha": "manual-trigger"}, cookie, csrf).Code
	}
	if c1, c2 := trigger("p1"), trigger("p1"); c1 != http.StatusAccepted || c2 != http.StatusAccepted {
		t.Fatalf("first two triggers: %d %d", c1, c2)
	}
	if c := trigger("p1"); c != http.StatusTooManyRequests {
		t.Fatalf("per-project limit: got %d", c)
	}
	if c := trigger("p2"); c != http.StatusAccepted {
		t.Fatalf("other project still allowed: got %d", c)
	}
	if c := trigger("p2"); c != http.StatusTooManyRequests {
		t.Fatalf("global limit: got %d", c)
	}
	push := []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("c", 40) + `","repository":{"full_name":"acme/p2"}}`)
	if rec := webhookRequest(t, h, "push", "dq", push); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("webhook with full queue: %d %s", rec.Code, rec.Body.String())
	}
}
