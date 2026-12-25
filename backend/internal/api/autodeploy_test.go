package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/store"
)

func TestProjectAutoDeployToggle(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "active")
	srv := newTestServer(t, st)
	cookie, csrf := attachSession(t, srv, "u1")
	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/auto-deploy", strings.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec.Code
	}
	enabled := func() bool {
		p, err := st.GetProject(ctx, "p1")
		if err != nil {
			t.Fatal(err)
		}
		return p.AutoDeploy
	}

	if !enabled() {
		t.Fatal("a new project must auto deploy")
	}
	if code := post(`{}`); code != http.StatusBadRequest {
		t.Fatalf("missing enabled: got %d", code)
	}
	if code := post(`{"enabled":false}`); code != http.StatusOK || enabled() {
		t.Fatalf("disable: code %d, on %v", code, enabled())
	}
	// A settings save with a stale copy must not switch it back on.
	p, err := st.GetProject(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	p.AutoDeploy = true
	if err := st.UpdateProject(ctx, p); err != nil || enabled() {
		t.Fatalf("UpdateProject changed auto deploy: %v", err)
	}
	if code := post(`{"enabled":true}`); code != http.StatusOK || !enabled() {
		t.Fatalf("enable: code %d, on %v", code, enabled())
	}
}
