package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

// seedDeletable fills a store with one project to delete ("p1") and one to
// keep ("p2"), each with a domain, release, deployment, env var, job and a
// project-scoped membership.
func seedDeletable(t *testing.T, ctx context.Context, s Store, create func(id string)) {
	t.Helper()
	now := time.Now().UTC()
	must(t, s.CreateUser(ctx, &models.User{ID: "u1", Email: "u1@example.com", PasswordHash: "x", Status: "active", CreatedAt: now}))
	for _, id := range []string{"p1", "p2"} {
		create(id)
		must(t, s.CreateDomain(ctx, &models.Domain{ID: "d-" + id, ProjectID: id, Hostname: id + ".example.com", TLSStatus: "pending", VerificationStatus: "verified", CreatedAt: now}))
		must(t, s.CreateRelease(ctx, &models.Release{ID: "rel-" + id, ProjectID: id, ManifestJSON: "{}", HealthStatus: "healthy", ArtifactPath: "/tmp/x", Port: 31000, IsActive: true, CreatedAt: now}))
		must(t, s.CreateDeployment(ctx, &models.Deployment{ID: "dep-" + id, ProjectID: id, CommitSHA: "abc", Status: models.StatusSuccess, TriggerType: "manual", ReleaseID: "rel-" + id, StartedAt: now}))
		must(t, s.UpsertEnvVar(ctx, &models.EnvVar{ID: "env-" + id, ProjectID: id, Key: "A", Scope: "runtime", Ciphertext: []byte("x"), UpdatedAt: now}))
		must(t, s.EnqueueJob(ctx, &models.Job{ID: "job-" + id, ProjectID: id, DeploymentID: "dep-" + id, Status: "completed", MaxAttempts: 1, CreatedAt: now, UpdatedAt: now}))
		must(t, s.AddMembership(ctx, &models.Membership{ID: "m-" + id, UserID: "u1", Role: models.RoleDeveloper, ScopeType: "project", ScopeID: id}))
	}
	must(t, s.AddMembership(ctx, &models.Membership{ID: "m-global", UserID: "u1", Role: models.RoleViewer, ScopeType: "global"}))
	must(t, s.RecordAudit(ctx, &models.AuditLog{ID: "aud-1", ActorID: "u1", Action: "project.create", ResourceType: "project", ResourceID: "p1", MetadataJSON: "{}", CreatedAt: now}))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func checkDeleted(t *testing.T, ctx context.Context, s Store) {
	t.Helper()
	must(t, s.DeleteProject(ctx, "p1"))
	if _, err := s.GetProject(ctx, "p1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("project still there: %v", err)
	}
	if err := s.DeleteProject(ctx, "p1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
	if d, _ := s.ListDomains(ctx, "p1"); len(d) != 0 {
		t.Fatalf("domains left: %v", d)
	}
	if r, _ := s.ListReleases(ctx, "p1"); len(r) != 0 {
		t.Fatalf("releases left: %v", r)
	}
	if d, _ := s.ListDeployments(ctx, "p1"); len(d) != 0 {
		t.Fatalf("deployments left: %v", d)
	}
	if e, _ := s.ListEnvVars(ctx, "p1"); len(e) != 0 {
		t.Fatalf("env left: %v", e)
	}
	ms, _ := s.ListMemberships(ctx, "u1")
	if len(ms) != 2 {
		t.Fatalf("memberships = %+v, want the global one and p2's", ms)
	}
	for _, m := range ms {
		if m.ScopeID == "p1" {
			t.Fatalf("membership for p1 left: %+v", m)
		}
	}
	// The other project is untouched and the audit trail is kept.
	if _, err := s.GetProject(ctx, "p2"); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.ListDomains(ctx, "p2"); len(d) != 1 {
		t.Fatalf("p2 domains = %v", d)
	}
	if d, _ := s.ListDeployments(ctx, "p2"); len(d) != 1 {
		t.Fatalf("p2 deployments = %v", d)
	}
	logs, _ := s.ListAuditLogs(ctx, 10)
	if len(logs) != 1 {
		t.Fatalf("audit logs = %v", logs)
	}
}

func TestMemoryDeleteProject(t *testing.T) {
	s := NewMemoryStore()
	ctx := context.Background()
	seedDeletable(t, ctx, s, func(id string) {
		must(t, s.CreateProject(ctx, &models.Project{ID: id, Name: id, Slug: id, Preset: models.PresetGoBinary, Status: "active"}))
	})
	checkDeleted(t, ctx, s)
	if j, err := s.AcquireNextJob(ctx, "w"); err == nil && j != nil && j.ProjectID == "p1" {
		t.Fatalf("job for p1 left: %+v", j)
	}
}

func TestPostgresDeleteProject(t *testing.T) {
	s, ctx, _ := newTestStore(t)
	applyMigrations(t, ctx, s.pool, 1, 0)
	seedDeletable(t, ctx, s, func(id string) { seedProject(t, ctx, s, id, id) })
	checkDeleted(t, ctx, s)
}
