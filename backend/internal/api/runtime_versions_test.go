package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

func TestUpdateProjectRuntimeVersions(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "proj_v1", Name: "Web", Slug: "web", Preset: models.PresetNextJSNode, Status: "active", Branch: "main"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "owner", Role: models.RoleOwner, ScopeType: "global"})
	srv := newTestServer(t, st)
	cookie, csrf := attachSession(t, srv, "owner")
	patch := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/projects/proj_v1", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	if rec := patch(`{"node_version":"v18","go_version":"go1.22.3","php_version":"1.4.0"}`); rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	p, _ := st.GetProject(ctx, "proj_v1")
	if p.NodeVersion != "18" || p.GoVersion != "1.22.3" || p.PHPVersion != "1.4.0" {
		t.Fatalf("versions not stored: %+v", p)
	}
	// Absent fields are kept; "" switches back to automatic.
	if rec := patch(`{"node_version":""}`); rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	p, _ = st.GetProject(ctx, "proj_v1")
	if p.NodeVersion != "" || p.GoVersion != "1.22.3" {
		t.Fatalf("unexpected versions: %+v", p)
	}
	for _, bad := range []string{
		`{"node_version":"lts"}`, `{"node_version":"14"}`, `{"go_version":"2.0"}`,
		`{"php_version":"8.3"}`, `{"go_version":"1.22; rm -rf /"}`,
	} {
		if rec := patch(bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d", bad, rec.Code)
		}
	}
}
