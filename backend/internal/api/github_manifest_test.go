package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/github"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

func testPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func TestGitHubManifestFlow(t *testing.T) {
	pemKey := testPEM(t)
	conversions := 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app-manifests/good-code/conversions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("conversion must not send credentials")
		}
		conversions++
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 4242, "slug": "arvedeploy-abc123", "name": "arvedeploy-abc123",
			"client_id": "Iv23liTESTCLIENT", "client_secret": strings.Repeat("c", 40),
			"webhook_secret": strings.Repeat("w", 40), "pem": pemKey,
			"owner": map[string]any{"id": 93167946, "login": "Ardiputra614", "type": "User"},
		})
	}))
	defer gh.Close()

	st := store.NewMemoryStore()
	seedGitHubOwner(t, st, models.RoleOwner)
	srv := newTestServer(t, st)
	srv.GitHub = github.New(gh.URL)
	var applied []byte
	srv.ApplyGitHubApp = func(_ context.Context, input []byte) error {
		applied = input
		return nil
	}
	cookie, csrf := attachSession(t, srv, "u1")

	// Start: the origin of the panel comes from the same-origin request.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/github/app/manifest", strings.NewReader(`{}`))
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	req.Header.Set("Origin", "http://203.0.113.7:24085")
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	var start struct{ URL, Manifest string }
	if err := json.Unmarshal(rec.Body.Bytes(), &start); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(start.URL)
	if err != nil || u.Host != "github.com" || u.Path != "/settings/apps/new" {
		t.Fatalf("unexpected form url %q", start.URL)
	}
	state := u.Query().Get("state")
	var m github.AppManifest
	if err := json.Unmarshal([]byte(start.Manifest), &m); err != nil {
		t.Fatal(err)
	}
	if m.HookAttributes.URL != "http://203.0.113.7:24085/api/v1/webhooks/github" ||
		m.RedirectURL != "http://203.0.113.7:24085/api/v1/github/app/manifest/callback" ||
		m.Public || m.DefaultPermissions["contents"] != "read" || m.DefaultEvents[0] != "push" {
		t.Fatalf("unexpected manifest %+v", m)
	}

	callback := func(q string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/github/app/manifest/callback?"+q, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, r)
		return w
	}

	// A forged state is rejected before GitHub is contacted.
	if w := callback("code=good-code&state=" + strings.Repeat("f", 64)); !strings.Contains(w.Header().Get("Location"), "invalid_state") {
		t.Fatalf("forged state: %s", w.Header().Get("Location"))
	}
	if conversions != 0 {
		t.Fatal("conversion called for a forged state")
	}

	w := callback("code=good-code&state=" + state)
	if loc := w.Header().Get("Location"); loc != "/?github_install=app_created" {
		t.Fatalf("callback: %d %s", w.Code, loc)
	}
	got := string(applied)
	for _, want := range []string{
		"APP_ID=4242\n", "APP_SLUG=arvedeploy-abc123\n", "CLIENT_ID=Iv23liTESTCLIENT\n",
		"PUBLIC_URL=http://203.0.113.7:24085\n", "ALLOW_LOGIN=Ardiputra614:93167946\n",
		"PEM_B64=" + base64.StdEncoding.EncodeToString([]byte(pemKey)) + "\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("helper input missing %q:\n%s", want, got)
		}
	}

	// The state is single use.
	if w := callback("code=good-code&state=" + state); !strings.Contains(w.Header().Get("Location"), "invalid_state") {
		t.Fatalf("reused state: %s", w.Header().Get("Location"))
	}
	audits, _ := st.ListAuditLogs(context.Background(), 20)
	for _, a := range audits {
		if strings.Contains(a.MetadataJSON, strings.Repeat("c", 40)) || strings.Contains(a.MetadataJSON, "PRIVATE KEY") {
			t.Fatal("audit log leaked a secret")
		}
	}
}

func TestGitHubManifestRejectsBadOriginAndNonOwner(t *testing.T) {
	st := store.NewMemoryStore()
	seedGitHubOwner(t, st, models.RoleOwner)
	srv := newTestServer(t, st)
	cookie, csrf := attachSession(t, srv, "u1")
	for _, origin := range []string{"", "null", "javascript:alert(1)", "http://evil.example/path", "http://a'b.example"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/github/app/manifest", nil)
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("origin %q: expected 400, got %d", origin, rec.Code)
		}
	}

	viewer := store.NewMemoryStore()
	seedGitHubOwner(t, viewer, models.RoleViewer)
	srv2 := newTestServer(t, viewer)
	cookie2, csrf2 := attachSession(t, srv2, "u1")
	req := httptest.NewRequest(http.MethodPost, "/api/v1/github/app/manifest", nil)
	req.AddCookie(cookie2)
	req.Header.Set("X-CSRF-Token", csrf2)
	req.Header.Set("Origin", "http://203.0.113.7:24085")
	rec := httptest.NewRecorder()
	srv2.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer: expected 403, got %d", rec.Code)
	}
}

func TestWebhookAcceptsAppWebhookSecret(t *testing.T) {
	st := store.NewMemoryStore()
	srv := newTestServer(t, st)
	srv.Cfg.GitHubAppWebhookSecret = "app-secret-from-github"
	body := `{"zen":"hi"}`
	for secret, want := range map[string]int{
		"test-secret":            http.StatusOK,
		"app-secret-from-github": http.StatusOK,
		"wrong":                  http.StatusUnauthorized,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/github", strings.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", signWebhook(secret, []byte(body)))
		req.Header.Set("X-GitHub-Delivery", "d-"+secret)
		req.Header.Set("X-GitHub-Event", "ping")
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("secret %q: expected %d, got %d", secret, want, rec.Code)
		}
	}
}
