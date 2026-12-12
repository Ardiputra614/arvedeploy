package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

type fakeSwitcher struct {
	switched int
	removed  []string
}

func (f *fakeSwitcher) Switch(context.Context, *models.Project, *models.Release) error {
	f.switched++
	return nil
}
func (f *fakeSwitcher) Revert(context.Context, *models.Project, *models.Release) error { return nil }
func (f *fakeSwitcher) RemoveDomain(_ context.Context, _ *models.Project, hostname string) error {
	f.removed = append(f.removed, hostname)
	return nil
}

type fakeIssuer struct {
	host    string
	expires time.Time
	err     error
}

func (f *fakeIssuer) Issue(_ context.Context, hostname string) (time.Time, error) {
	f.host = hostname
	return f.expires, f.err
}

func seedProjectAndDomain(t *testing.T, st *store.MemoryStore, tlsStatus string) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateProject(ctx, &models.Project{ID: "p1", Name: "One", Slug: "one", Preset: models.PresetGoBinary, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleOwner, ScopeType: "global"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateDomain(ctx, &models.Domain{ID: "d1", ProjectID: "p1", Hostname: "app.example.com", TLSStatus: tlsStatus, VerificationStatus: "verified"}); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteDomainRemovesSiteAndRow(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	srv := newTestServer(t, st)
	sw := &fakeSwitcher{}
	srv.Switcher = sw
	cookie, csrf := attachSession(t, srv, "u1")

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/p1/domains/d1", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	domains, _ := st.ListDomains(context.Background(), "p1")
	if len(domains) != 0 {
		t.Fatalf("expected domain to be deleted, got %+v", domains)
	}
	if len(sw.removed) != 1 || sw.removed[0] != "app.example.com" {
		t.Fatalf("expected nginx site removal for app.example.com, got %+v", sw.removed)
	}
}

func TestDeleteDomainRejectsForeignDomain(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	srv := newTestServer(t, st)
	cookie, csrf := attachSession(t, srv, "u1")

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/p1/domains/missing", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestIssueTLSPersistsCertificateState(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	ctx := context.Background()
	if err := st.CreateRelease(ctx, &models.Release{ID: "r1", ProjectID: "p1", IsActive: true, Port: 30001, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, st)
	sw := &fakeSwitcher{}
	srv.Switcher = sw
	srv.Cfg.SSLMode = "auto"
	expiry := time.Now().UTC().Add(90 * 24 * time.Hour)
	issuer := &fakeIssuer{expires: expiry}
	srv.CertIssuer = issuer
	cookie, csrf := attachSession(t, srv, "u1")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/domains/d1/tls", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if issuer.host != "app.example.com" {
		t.Fatalf("expected issuer to be called for app.example.com, got %q", issuer.host)
	}
	if sw.switched < 2 {
		t.Fatalf("expected nginx to be prepared and reloaded, got %d switches", sw.switched)
	}
	domains, _ := st.ListDomains(ctx, "p1")
	if len(domains) != 1 || domains[0].TLSStatus != "active" {
		t.Fatalf("expected TLS status active, got %+v", domains)
	}
	if domains[0].ExpiresAt == nil {
		t.Fatal("expected certificate expiry to be persisted")
	}
}

func TestIssueTLSFailureMarksDomainFailed(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	ctx := context.Background()
	if err := st.CreateRelease(ctx, &models.Release{ID: "r1", ProjectID: "p1", IsActive: true, Port: 30001, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, st)
	srv.Switcher = &fakeSwitcher{}
	srv.Cfg.SSLMode = "auto"
	srv.CertIssuer = &fakeIssuer{err: errors.New("dns challenge failed")}
	cookie, csrf := attachSession(t, srv, "u1")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/domains/d1/tls", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d: %s", rec.Code, rec.Body.String())
	}
	domains, _ := st.ListDomains(ctx, "p1")
	if len(domains) != 1 || domains[0].TLSStatus != "failed" {
		t.Fatalf("expected TLS status failed, got %+v", domains)
	}
}

func TestIssueTLSWithoutIssuerIsNotImplemented(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	srv := newTestServer(t, st)
	cookie, csrf := attachSession(t, srv, "u1")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/domains/d1/tls", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestListReleasesRequiresProjectRead(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "active")
	ctx := context.Background()
	if err := st.CreateRelease(ctx, &models.Release{ID: "r1", ProjectID: "p1", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, st)
	cookie, _ := attachSession(t, srv, "u1")

	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/releases", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"release_id"`) && !strings.Contains(rec.Body.String(), `"r1"`) {
		t.Fatalf("expected release list, got %s", rec.Body.String())
	}
}

func TestAuditEndpointRequiresAuditPermission(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "viewer", Role: models.RoleViewer, ScopeType: "global"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m2", UserID: "owner", Role: models.RoleOwner, ScopeType: "global"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m3", UserID: "admin", Role: models.RoleAdmin, ScopeType: "global"})
	if err := st.RecordAudit(ctx, &models.AuditLog{ID: "a1", ActorID: "owner", Action: "test", ResourceType: "server", ResourceID: "x", MetadataJSON: "{}", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, st)

	viewerCookie, _ := attachSession(t, srv, "viewer")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit", nil)
	req.AddCookie(viewerCookie)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected viewer to be forbidden, got %d: %s", rec.Code, rec.Body.String())
	}

	adminCookie, _ := attachSession(t, srv, "admin")
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit", nil)
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected global admin to be forbidden from audit, got %d: %s", rec.Code, rec.Body.String())
	}

	ownerCookie, _ := attachSession(t, srv, "owner")
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit?limit=10", nil)
	req.AddCookie(ownerCookie)
	rec = httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected owner to read audit, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"a1"`) {
		t.Fatalf("expected audit log a1, got %s", rec.Body.String())
	}
}

func TestDeploymentStreamIsLiveAndClosesOnTerminal(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	if err := st.CreateProject(ctx, &models.Project{ID: "p1", Name: "One", Slug: "one", Preset: models.PresetReactStatic, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleViewer, ScopeType: "project", ScopeID: "p1"}); err != nil {
		t.Fatal(err)
	}
	dep := &models.Deployment{ID: "dep1", ProjectID: "p1", CommitSHA: strings.Repeat("a", 40), Status: models.StatusStarting, StartedAt: time.Now().UTC()}
	if err := st.CreateDeployment(ctx, dep); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendDeploymentLog(ctx, &models.DeploymentLog{DeploymentID: "dep1", Level: "info", Message: "first", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}

	srv := newTestServer(t, st)
	cookie, _ := attachSession(t, srv, "u1")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/deployments/dep1/stream", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		srv.Router().ServeHTTP(rec, req)
		close(done)
	}()

	// Give the handler time to send the initial backlog, then append a live log
	// and finish the deployment. The stream must pick up both.
	time.Sleep(100 * time.Millisecond)
	if err := st.AppendDeploymentLog(ctx, &models.DeploymentLog{DeploymentID: "dep1", Level: "info", Message: "live", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	dep.Status = models.StatusSuccess
	if err := st.UpdateDeployment(ctx, dep); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not close after the deployment reached a terminal state")
	}
	body := rec.Body.String()
	if !strings.Contains(body, "first") || !strings.Contains(body, "live") {
		t.Fatalf("expected backlog and live logs, got %s", body)
	}
	if !strings.Contains(body, "event: done") {
		t.Fatalf("expected terminal done event, got %s", body)
	}
}

// ctxCheckingIssuer reports whether the request context was already cancelled
// when certbot would have run.
type ctxCheckingIssuer struct {
	expires   time.Time
	cancelled bool
}

func (f *ctxCheckingIssuer) Issue(ctx context.Context, _ string) (time.Time, error) {
	f.cancelled = ctx.Err() != nil
	if _, ok := ctx.Deadline(); !ok {
		return time.Time{}, errors.New("issuance has no deadline")
	}
	return f.expires, nil
}

func TestIssueTLSKeepsRunningWhenBrowserLeaves(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	ctx := context.Background()
	if err := st.CreateRelease(ctx, &models.Release{ID: "r1", ProjectID: "p1", IsActive: true, Port: 30001, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, st)
	srv.Switcher = &fakeSwitcher{}
	srv.Cfg.SSLMode = "auto"
	issuer := &ctxCheckingIssuer{expires: time.Now().UTC().Add(90 * 24 * time.Hour)}
	srv.CertIssuer = issuer
	cookie, csrf := attachSession(t, srv, "u1")

	// The tab was closed (or the proxy timed out) before certbot started.
	reqCtx, cancel := context.WithCancel(ctx)
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/domains/d1/tls", nil).WithContext(reqCtx)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if issuer.cancelled {
		t.Fatal("certbot would have been killed because the browser went away")
	}
	domains, _ := st.ListDomains(ctx, "p1")
	if len(domains) != 1 || domains[0].TLSStatus != "active" || domains[0].LastCheckedAt == nil {
		t.Fatalf("expected an active, checked domain, got %+v", domains)
	}
}

// blockingIssuer holds certbot "running" until release is closed.
type blockingIssuer struct {
	started chan struct{}
	release chan struct{}
}

func (f *blockingIssuer) Issue(_ context.Context, _ string) (time.Time, error) {
	close(f.started)
	<-f.release
	return time.Now().Add(90 * 24 * time.Hour), nil
}

func TestIssueTLSReportsProgressAndRejectsSecondRequest(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "pending")
	ctx := context.Background()
	if err := st.CreateRelease(ctx, &models.Release{ID: "r1", ProjectID: "p1", IsActive: true, Port: 30001, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, st)
	srv.Switcher = &fakeSwitcher{}
	srv.Cfg.SSLMode = "auto"
	issuer := &blockingIssuer{started: make(chan struct{}), release: make(chan struct{})}
	srv.CertIssuer = issuer
	cookie, csrf := attachSession(t, srv, "u1")

	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/domains/d1/tls", nil)
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	list := func() string {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/domains", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec.Body.String()
	}

	first := make(chan *httptest.ResponseRecorder)
	go func() { first <- post() }()
	<-issuer.started

	if body := list(); !strings.Contains(body, `"issuing":true`) {
		t.Fatalf("expected the domain to be reported as issuing, got %s", body)
	}
	if rec := post(); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for a second request, got %d: %s", rec.Code, rec.Body.String())
	}

	close(issuer.release)
	if rec := <-first; rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if body := list(); strings.Contains(body, `"issuing"`) {
		t.Fatalf("expected issuing to clear after the request, got %s", body)
	}
}
