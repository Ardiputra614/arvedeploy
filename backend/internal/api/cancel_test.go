package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

func postCancel(t *testing.T, srv *Server, user, depID string) *httptest.ResponseRecorder {
	t.Helper()
	cookie, csrf := attachSession(t, srv, user)
	return postCancelAs(srv, cookie, csrf, depID)
}

func postCancelAs(srv *Server, cookie *http.Cookie, csrf, depID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/deployments/"+depID+"/cancel", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	return rec
}

func TestCancelQueuedDeployment(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleOwner, ScopeType: "global"})
	_ = st.CreateDeployment(ctx, &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: "manual-trigger", Status: models.StatusQueued, StartedAt: time.Now().UTC()})
	_ = st.EnqueueJob(ctx, &models.Job{ID: "job-1", ProjectID: "p1", DeploymentID: "dep-1", Status: "pending", CreatedAt: time.Now().UTC()})
	srv := newTestServer(t, st)

	cookie, csrf := attachSession(t, srv, "u1")
	rec := postCancelAs(srv, cookie, csrf, "dep-1")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["status"] != string(store.CancelDone) {
		t.Fatalf("status = %q, want %q", body["status"], store.CancelDone)
	}
	dep, _ := st.GetDeployment(ctx, "dep-1")
	if dep.Status != models.StatusCancelled {
		t.Fatalf("expected CANCELLED, got %s", dep.Status)
	}
	if _, err := st.AcquireNextJob(ctx, "w1"); err == nil {
		t.Fatal("the cancelled deployment's job must not run")
	}

	if rec := postCancelAs(srv, cookie, csrf, "dep-1"); rec.Code != http.StatusConflict {
		t.Fatalf("stopping a finished deployment should return 409, got %d", rec.Code)
	}
}

func TestCancelRunningDeploymentRequestsStop(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleOwner, ScopeType: "global"})
	_ = st.CreateDeployment(ctx, &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: "manual-trigger", Status: models.StatusQueued, StartedAt: time.Now().UTC()})
	_ = st.EnqueueJob(ctx, &models.Job{ID: "job-1", ProjectID: "p1", DeploymentID: "dep-1", Status: "pending", CreatedAt: time.Now().UTC()})
	if _, err := st.AcquireNextJob(ctx, "worker-primary"); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, st)

	rec := postCancel(t, srv, "u1", "dep-1")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["status"] != string(store.CancelRequested) {
		t.Fatalf("status = %q, want %q", body["status"], store.CancelRequested)
	}
	if ok, _ := st.DeploymentCancelRequested(ctx, "dep-1"); !ok {
		t.Fatal("the worker should see the stop request")
	}
}

func TestCancelDeploymentHiddenFromOtherProjects(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m2", UserID: "u2", Role: models.RoleOwner, ScopeType: "project", ScopeID: "other"})
	_ = st.CreateDeployment(ctx, &models.Deployment{ID: "dep-1", ProjectID: "p1", Status: models.StatusQueued, StartedAt: time.Now().UTC()})
	srv := newTestServer(t, st)

	if rec := postCancel(t, srv, "u2", "dep-1"); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for another project's deployment, got %d", rec.Code)
	}
	dep, _ := st.GetDeployment(ctx, "dep-1")
	if dep.Status != models.StatusQueued {
		t.Fatalf("deployment must be untouched, got %s", dep.Status)
	}
}
