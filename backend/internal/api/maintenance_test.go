package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

type failingSwitcher struct {
	fakeSwitcher
	fail bool
}

func (f *failingSwitcher) Switch(context.Context, *models.Project, *models.Release) error {
	if f.fail {
		f.fail = false
		return errors.New("nginx -t failed")
	}
	return nil
}

func TestProjectMaintenanceToggle(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "active")
	if err := st.CreateRelease(ctx, &models.Release{ID: "r1", ProjectID: "p1", Port: 41000}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetActiveRelease(ctx, "p1", "r1"); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, st)
	sw := &failingSwitcher{}
	srv.Switcher = sw
	cookie, csrf := attachSession(t, srv, "u1")
	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/maintenance", strings.NewReader(body))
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
		return p.Maintenance
	}

	if code := post(`{}`); code != http.StatusBadRequest {
		t.Fatalf("missing enabled: got %d", code)
	}
	sw.fail = true
	if code := post(`{"enabled":true}`); code != http.StatusInternalServerError || enabled() {
		t.Fatalf("failed nginx switch must keep the old mode: code %d, on %v", code, enabled())
	}
	if code := post(`{"enabled":true}`); code != http.StatusOK || !enabled() {
		t.Fatalf("enable: code %d, on %v", code, enabled())
	}
	if code := post(`{"enabled":false}`); code != http.StatusOK || enabled() {
		t.Fatalf("disable: code %d, on %v", code, enabled())
	}
}
