package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/acme"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

type recordingRunner struct {
	calls [][]string
}

func (r *recordingRunner) Run(_ context.Context, name string, args ...string) error {
	r.calls = append(r.calls, append([]string{name}, args...))
	return nil
}

var testSessionSeq int

// newSession signs userID in with a fresh session each call.
func newSession(t *testing.T, srv *Server, userID string) (*http.Cookie, string) {
	t.Helper()
	testSessionSeq++
	token := fmt.Sprintf("session-%s-%d", userID, testSessionSeq)
	if err := srv.Sessions.Put(context.Background(), token, Session{
		UserID: userID, CSRFToken: "csrf-token", ExpiresAt: time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookieName, Value: token}, "csrf-token"
}

func settingsRequest(t *testing.T, srv *Server, userID, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	cookie, csrf := newSession(t, srv, userID)
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, "/api/v1/settings/https", nil)
	} else {
		req = httptest.NewRequest(method, "/api/v1/settings/https", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	return rec
}

func decodeSettings(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestOwnerSavesACMEEmailFromDashboard(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	srv := newTestServer(t, st)

	rec := settingsRequest(t, srv, "u1", http.MethodGet, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := decodeSettings(t, rec); got["email_set"] != false || got["can_edit"] != true {
		t.Fatalf("unexpected initial settings: %v", got)
	}

	rec = settingsRequest(t, srv, "u1", http.MethodPut, `{"acme_email":" owner@example.com "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	got := decodeSettings(t, rec)
	if got["email_set"] != true || got["source"] != "dashboard" || got["acme_email"] != "owner@example.com" {
		t.Fatalf("unexpected saved settings: %v", got)
	}
	email, err := srv.ACMEEmail(context.Background())
	if err != nil || email != "owner@example.com" {
		t.Fatalf("expected saved email in effect, got %q, %v", email, err)
	}
}

func TestACMEEmailRejectsInvalidAddress(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	srv := newTestServer(t, st)
	for _, body := range []string{`{"acme_email":"not-an-email"}`, `{"acme_email":"a'b@example.com"}`, `{"acme_email":"x@example.com","other":1}`} {
		if rec := settingsRequest(t, srv, "u1", http.MethodPut, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d: %s", body, rec.Code, rec.Body.String())
		}
	}
	if _, err := st.GetSetting(context.Background(), store.SettingACMEEmail); err == nil {
		t.Fatal("an invalid email must not be saved")
	}
}

func TestACMEEmailFromEnvWinsAndCannotBeChanged(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	srv := newTestServer(t, st)
	srv.Cfg.ACMEEmail = "env@example.com"

	if rec := settingsRequest(t, srv, "u1", http.MethodPut, `{"acme_email":"owner@example.com"}`); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	got := decodeSettings(t, settingsRequest(t, srv, "u1", http.MethodGet, ""))
	if got["source"] != "env" || got["acme_email"] != "env@example.com" || got["can_edit"] != false {
		t.Fatalf("unexpected settings: %v", got)
	}
}

func TestOnlyServerManagersChangeACMEEmail(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	ctx := context.Background()
	if err := st.SetSetting(ctx, store.SettingACMEEmail, "owner@example.com", "u1"); err != nil {
		t.Fatal(err)
	}
	for _, role := range []models.RoleName{models.RoleAdmin, models.RoleDeveloper} {
		userID := "u-" + string(role)
		if err := st.AddMembership(ctx, &models.Membership{ID: "m-" + userID, UserID: userID, Role: role, ScopeType: "global"}); err != nil {
			t.Fatal(err)
		}
	}
	srv := newTestServer(t, st)
	for _, userID := range []string{"u-admin", "u-developer"} {
		if rec := settingsRequest(t, srv, userID, http.MethodPut, `{"acme_email":"x@example.com"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403, got %d: %s", userID, rec.Code, rec.Body.String())
		}
		got := decodeSettings(t, settingsRequest(t, srv, userID, http.MethodGet, ""))
		if got["email_set"] != true {
			t.Fatalf("%s: expected email_set, got %v", userID, got)
		}
		if _, shown := got["acme_email"]; shown {
			t.Fatalf("%s: the address must only be shown to server managers: %v", userID, got)
		}
	}
	if v, _ := st.GetSetting(ctx, store.SettingACMEEmail); v != "owner@example.com" {
		t.Fatalf("email changed by a non-manager: %q", v)
	}
}

func issueTLS(t *testing.T, srv *Server) *httptest.ResponseRecorder {
	t.Helper()
	cookie, csrf := newSession(t, srv, "u1")
	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/domains/d1/tls", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	return rec
}

func TestIssueTLSUsesEmailSavedInDashboard(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "failed")
	ctx := context.Background()
	if err := st.CreateRelease(ctx, &models.Release{ID: "r1", ProjectID: "p1", IsActive: true, Port: 30001, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, st)
	sw := &fakeSwitcher{}
	srv.Switcher = sw
	srv.Cfg.SSLMode = "auto"
	runner := &recordingRunner{}
	srv.CertIssuer = &acme.Issuer{EmailFunc: srv.ACMEEmail, CertRoot: t.TempDir(), Runner: runner}

	// Without an email: point to the settings and leave everything as it was.
	rec := issueTLS(t, srv)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Settings") {
		t.Fatalf("expected 409 pointing to Settings, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(runner.calls) != 0 || sw.switched != 0 {
		t.Fatalf("nothing may run without an email: certbot %v, switches %d", runner.calls, sw.switched)
	}
	if domains, _ := st.ListDomains(ctx, "p1"); domains[0].TLSStatus != "failed" {
		t.Fatalf("domain status must not change, got %q", domains[0].TLSStatus)
	}

	// Saving the email from the dashboard is enough; no restart.
	if rec := settingsRequest(t, srv, "u1", http.MethodPut, `{"acme_email":"owner@example.com"}`); rec.Code != http.StatusOK {
		t.Fatalf("save email: %d %s", rec.Code, rec.Body.String())
	}
	rec = issueTLS(t, srv)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(runner.calls) != 1 || !strings.Contains(strings.Join(runner.calls[0], " "), "-m owner@example.com") {
		t.Fatalf("expected certbot with the saved email, got %v", runner.calls)
	}
}

// A certificate the service user cannot reach must not be reported as active
// HTTPS, because nginx would keep serving the site over HTTP only.
func TestIssueTLSReportsUnreadableCertificate(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	ctx := context.Background()
	if err := st.CreateRelease(ctx, &models.Release{ID: "r1", ProjectID: "p1", IsActive: true, Port: 30001, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, st)
	srv.Switcher = &fakeSwitcher{}
	srv.Cfg.SSLMode = "auto"
	root := t.TempDir()
	if err := os.Chmod(root, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	srv.Cfg.CertRoot = root
	srv.CertIssuer = &fakeIssuer{}

	rec := issueTLS(t, srv)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "setfacl") {
		t.Fatalf("expected 500 explaining the permission fix, got %d: %s", rec.Code, rec.Body.String())
	}
	if domains, _ := st.ListDomains(ctx, "p1"); domains[0].TLSStatus != "failed" {
		t.Fatalf("expected failed, got %q", domains[0].TLSStatus)
	}
}
