package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

func TestLatestDeploymentsOnlyShowsReadableProjects(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	now := time.Now().UTC()
	for _, id := range []string{"p1", "p2"} {
		_ = st.CreateProject(ctx, &models.Project{ID: id, Name: id, Slug: id, Preset: models.PresetReactStatic, Status: "active", Branch: "main"})
	}
	_ = st.CreateDeployment(ctx, &models.Deployment{ID: "d1", ProjectID: "p1", Status: models.StatusSuccess, StartedAt: now.Add(-time.Minute)})
	_ = st.CreateDeployment(ctx, &models.Deployment{ID: "d2", ProjectID: "p1", Status: models.StatusStarting, Phase: models.PhaseBuild, StartedAt: now})
	_ = st.CreateDeployment(ctx, &models.Deployment{ID: "d3", ProjectID: "p2", Status: models.StatusQueued, StartedAt: now})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "dev", Role: models.RoleDeveloper, ScopeType: "project", ScopeID: "p1"})
	srv := newTestServer(t, st)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/deployments/latest", nil)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("without session: %d", rec.Code)
	}

	cookie, _ := attachSession(t, srv, "dev")
	req = httptest.NewRequest(http.MethodGet, "/api/v1/deployments/latest", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("latest: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Deployments []models.Deployment `json:"deployments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Deployments) != 1 || out.Deployments[0].ID != "d2" || out.Deployments[0].Phase != models.PhaseBuild {
		t.Fatalf("got %+v", out.Deployments)
	}
}

func TestWebhookRecordsCommitTitle(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "p1", Name: "Web", Slug: "web", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic, Status: "active"})
	srv := newTestServer(t, st)
	sha := strings.Repeat("ab", 20)
	body := []byte(`{"ref":"refs/heads/main","after":"` + sha + `","head_commit":{"id":"` + sha + `","message":"Fix login\u0007 page\n\nlonger body"},"repository":{"full_name":"acme/web"}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", signWebhook("test-secret", body))
	req.Header.Set("X-GitHub-Delivery", "deliv-msg")
	req.Header.Set("X-GitHub-Event", "push")
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("webhook: %d %s", rec.Code, rec.Body.String())
	}
	deps, _ := st.ListDeployments(ctx, "p1")
	if len(deps) != 1 || deps[0].CommitMessage != "Fix login page" {
		t.Fatalf("deployments = %+v", deps)
	}
}

func TestCommitTitle(t *testing.T) {
	long := strings.Repeat("é", 200)
	for in, want := range map[string]string{
		"":                       "",
		"  Add docs  \nbody":     "Add docs",
		"a\tb\rc\u2028d":         "abcd",
		long:                     strings.Repeat("é", 119) + "…",
		"Merge pull request #2 ": "Merge pull request #2",
	} {
		if got := commitTitle(in); got != want {
			t.Errorf("commitTitle(%q) = %q, want %q", in, got, want)
		}
	}
}
