package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
	"github.com/arvedeploy/arvedeploy/internal/toolchain"
)

type deleteFixture struct {
	srv   *Server
	st    *store.MemoryStore
	sw    *fakeSwitcher
	mu    sync.Mutex
	calls []string
	auth  map[string][2]string
}

// newDeleteFixture seeds "proj_old1", an old project whose only deploy
// failed (no active release), and "proj_keep", which must stay untouched.
func newDeleteFixture(t *testing.T) *deleteFixture {
	t.Helper()
	st := store.NewMemoryStore()
	ctx := context.Background()
	now := time.Now().UTC()
	_ = st.CreateProject(ctx, &models.Project{ID: "proj_old1", Name: "Toko Lama", Slug: "toko-lama", Preset: models.PresetGoBinary, Status: "active"})
	_ = st.CreateProject(ctx, &models.Project{ID: "proj_keep", Name: "Keep", Slug: "keep", Preset: models.PresetGoBinary, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "owner", Role: models.RoleOwner, ScopeType: "global"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m2", UserID: "admin", Role: models.RoleAdmin, ScopeType: "global"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m3", UserID: "powner", Role: models.RoleOwner, ScopeType: "project", ScopeID: "proj_old1"})
	for _, id := range []string{"proj_old1", "proj_keep"} {
		_ = st.CreateDomain(ctx, &models.Domain{ID: "d-" + id, ProjectID: id, Hostname: strings.TrimPrefix(id, "proj_") + ".example.com", TLSStatus: "pending", VerificationStatus: "verified", CreatedAt: now})
		_ = st.CreateDeployment(ctx, &models.Deployment{ID: "dep-" + id, ProjectID: id, CommitSHA: "abc", Status: models.StatusFailed, TriggerType: "manual", StartedAt: now})
	}

	srv := newTestServer(t, st)
	sw := &fakeSwitcher{}
	srv.Switcher = sw
	f := &deleteFixture{srv: srv, st: st, sw: sw}
	srv.Toolchains = &toolchain.Manager{Run: func(_ context.Context, args ...string) ([]byte, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, strings.Join(args, " "))
		return nil, nil
	}}
	// Files a failed deploy leaves behind: staging and a log.
	for _, id := range []string{"proj_old1", "proj_keep"} {
		dir := filepath.Join(srv.Cfg.ReleasesDir, id, "staging", "abc")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "build.log"), []byte("failed"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *deleteFixture) del(t *testing.T, user, project, body string) *httptest.ResponseRecorder {
	t.Helper()
	if f.auth == nil {
		f.auth = map[string][2]string{}
	}
	a, ok := f.auth[user]
	if !ok {
		c, csrf := attachSession(t, f.srv, user)
		a = [2]string{c.Value, csrf}
		f.auth[user] = a
	}
	cookie, csrf := &http.Cookie{Name: sessionCookieName, Value: a[0]}, a[1]
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/"+project, strings.NewReader(body))
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.srv.Router().ServeHTTP(rec, req)
	return rec
}

func (f *deleteFixture) exists(t *testing.T, id string) bool {
	t.Helper()
	_, err := f.st.GetProject(context.Background(), id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func TestOwnerDeletesFailedProject(t *testing.T) {
	f := newDeleteFixture(t)
	ctx := context.Background()
	rec := f.del(t, "owner", "proj_old1", `{"confirm_name":" Toko Lama "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if f.exists(t, "proj_old1") {
		t.Fatal("project still exists")
	}
	if d, _ := f.st.ListDomains(ctx, "proj_old1"); len(d) != 0 {
		t.Fatalf("domains left: %v", d)
	}
	if deps, _ := f.st.ListDeployments(ctx, "proj_old1"); len(deps) != 0 {
		t.Fatalf("deployments left: %v", deps)
	}
	if len(f.sw.removed) != 1 || f.sw.removed[0] != "old1.example.com" {
		t.Fatalf("nginx sites removed = %v", f.sw.removed)
	}
	if _, err := os.Stat(filepath.Join(f.srv.Cfg.ReleasesDir, "proj_old1")); !os.IsNotExist(err) {
		t.Fatalf("project files left: %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("no data option, but helper calls = %v", f.calls)
	}
	// The other project is untouched.
	if !f.exists(t, "proj_keep") {
		t.Fatal("other project deleted")
	}
	if _, err := os.Stat(filepath.Join(f.srv.Cfg.ReleasesDir, "proj_keep", "staging", "abc", "build.log")); err != nil {
		t.Fatalf("other project's files: %v", err)
	}
	logs, _ := f.st.ListAuditLogs(ctx, 10)
	if len(logs) == 0 || logs[0].Action != "project.delete" || logs[0].ResourceID != "proj_old1" ||
		!strings.Contains(logs[0].MetadataJSON, `"name":"Toko Lama"`) || !strings.Contains(logs[0].MetadataJSON, `"delete_data":false`) {
		t.Fatalf("audit = %+v", logs)
	}
	// A second delete finds nothing.
	if rec := f.del(t, "owner", "proj_old1", `{"confirm_name":"Toko Lama"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete = %d", rec.Code)
	}
}

func TestDeleteProjectNeedsOwnerAndName(t *testing.T) {
	f := newDeleteFixture(t)
	for _, user := range []string{"admin", "powner"} {
		if rec := f.del(t, user, "proj_old1", `{"confirm_name":"Toko Lama"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("%s delete = %d, want 403", user, rec.Code)
		}
	}
	for _, body := range []string{`{"confirm_name":"toko lama"}`, `{"confirm_name":""}`, `{}`, `not json`} {
		if rec := f.del(t, "owner", "proj_old1", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s = %d, want 400", body, rec.Code)
		}
	}
	// Without a session cookie the request is refused before anything else.
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/proj_old1", strings.NewReader(`{"confirm_name":"Toko Lama"}`))
	rec := httptest.NewRecorder()
	f.srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous delete = %d, want 401", rec.Code)
	}
	if !f.exists(t, "proj_old1") || len(f.sw.removed) != 0 {
		t.Fatal("a refused delete must change nothing")
	}
}

func TestDeleteProjectRefusedWhileDeploying(t *testing.T) {
	f := newDeleteFixture(t)
	_ = f.st.CreateDeployment(context.Background(), &models.Deployment{ID: "dep-run", ProjectID: "proj_old1", CommitSHA: "def", Status: models.StatusQueued, TriggerType: "manual", StartedAt: time.Now().UTC()})
	rec := f.del(t, "owner", "proj_old1", `{"confirm_name":"Toko Lama"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete during deploy = %d %s", rec.Code, rec.Body.String())
	}
	if !f.exists(t, "proj_old1") || len(f.sw.removed) != 0 {
		t.Fatal("a refused delete must change nothing")
	}
	if _, err := os.Stat(filepath.Join(f.srv.Cfg.ReleasesDir, "proj_old1")); err != nil {
		t.Fatalf("files removed: %v", err)
	}
}

func TestDeleteProjectWithData(t *testing.T) {
	f := newDeleteFixture(t)
	ctx := context.Background()
	ct, err := crypto.EncryptAESGCM(f.srv.MasterKey, []byte("arv_"+dbName("proj_old1")))
	if err != nil {
		t.Fatal(err)
	}
	_ = f.st.UpsertEnvVar(ctx, &models.EnvVar{ID: "e1", ProjectID: "proj_old1", Key: "DB_DATABASE", Scope: "runtime", Ciphertext: ct, UpdatedAt: time.Now().UTC()})

	rec := f.del(t, "owner", "proj_old1", `{"confirm_name":"Toko Lama","delete_data":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if len(f.calls) != 1 || f.calls[0] != "drop old1" {
		t.Fatalf("helper calls = %v, want the project's database dropped", f.calls)
	}
	logs, _ := f.st.ListAuditLogs(ctx, 10)
	if len(logs) == 0 || !strings.Contains(logs[0].MetadataJSON, `"delete_data":true`) {
		t.Fatalf("audit = %+v", logs)
	}
}

func TestDeleteProjectWithDataMariaDBStopped(t *testing.T) {
	f := newDeleteFixture(t)
	ctx := context.Background()
	ct, _ := crypto.EncryptAESGCM(f.srv.MasterKey, []byte("arv_"+dbName("proj_old1")))
	_ = f.st.UpsertEnvVar(ctx, &models.EnvVar{ID: "e1", ProjectID: "proj_old1", Key: "DB_DATABASE", Scope: "runtime", Ciphertext: ct, UpdatedAt: time.Now().UTC()})
	f.srv.Toolchains = &toolchain.Manager{Run: func(context.Context, ...string) ([]byte, error) {
		return []byte("arvedeploy-db: MariaDB is not running"), errors.New("exit 1")
	}}
	rec := f.del(t, "owner", "proj_old1", `{"confirm_name":"Toko Lama","delete_data":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "MariaDB is not running") {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if f.exists(t, "proj_old1") {
		t.Fatal("project still exists")
	}
}

func TestDeleteProjectClosesItsTerminal(t *testing.T) {
	f := newTerminalFixture(t)
	f.srv.Switcher = &fakeSwitcher{}
	cookie, csrf := newSession(t, f.srv, "owner")
	conn, _, err := f.dial(t, cookie, "p1", f.origin())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	send(t, conn, "echo ready\n")
	readUntil(t, conn, "ready")

	req, _ := http.NewRequest(http.MethodDelete, f.http.URL+"/api/v1/projects/p1", strings.NewReader(`{"confirm_name":"Api"}`))
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d", resp.StatusCode)
	}
	_, msg := readUntil(t, conn, "")
	if msg == nil || msg["reason"] != "project_deleted" {
		t.Fatalf("terminal message = %v", msg)
	}
}

func TestDeleteProjectWithPostgresData(t *testing.T) {
	f := newDeleteFixture(t)
	ctx := context.Background()
	dsn := "postgres://arv_old1:x@127.0.0.1:5432/arv_old1?sslmode=disable"
	ct, _ := crypto.EncryptAESGCM(f.srv.MasterKey, []byte(dsn))
	_ = f.st.UpsertEnvVar(ctx, &models.EnvVar{ID: "e1", ProjectID: "proj_old1", Key: "DATABASE_URL", Scope: "runtime", Ciphertext: ct, UpdatedAt: time.Now().UTC()})
	// Without the box ticked, the database stays.
	if rec := f.del(t, "owner", "proj_old1", `{"confirm_name":"Toko Lama"}`); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if len(f.calls) != 0 {
		t.Fatalf("helper calls = %v", f.calls)
	}

	f = newDeleteFixture(t)
	_ = f.st.UpsertEnvVar(ctx, &models.EnvVar{ID: "e1", ProjectID: "proj_old1", Key: "DATABASE_URL", Scope: "runtime", Ciphertext: ct, UpdatedAt: time.Now().UTC()})
	if rec := f.del(t, "owner", "proj_old1", `{"confirm_name":"Toko Lama","delete_data":true}`); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if len(f.calls) != 1 || f.calls[0] != "pg-drop old1" {
		t.Fatalf("helper calls = %v, want the PostgreSQL database dropped", f.calls)
	}
}

func TestDeleteProjectKeepsUsersOwnDatabase(t *testing.T) {
	f := newDeleteFixture(t)
	ctx := context.Background()
	ct, _ := crypto.EncryptAESGCM(f.srv.MasterKey, []byte("postgres://me:pw@db.example.com/shop"))
	_ = f.st.UpsertEnvVar(ctx, &models.EnvVar{ID: "e1", ProjectID: "proj_old1", Key: "DATABASE_URL", Scope: "runtime", Ciphertext: ct, UpdatedAt: time.Now().UTC()})
	if rec := f.del(t, "owner", "proj_old1", `{"confirm_name":"Toko Lama","delete_data":true}`); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if len(f.calls) != 0 {
		t.Fatalf("a database ARVEDEPLOY did not create must never be dropped: %v", f.calls)
	}
}
