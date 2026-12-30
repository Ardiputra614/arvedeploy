package store

import (
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func TestPostgresGitHubBuild(t *testing.T) {
	s, ctx, _ := newTestStore(t)
	applyMigrations(t, ctx, s.pool, 1, 0)
	applyMigrations(t, ctx, s.pool, 15, 15) // the installer re-runs it
	proj := seedProject(t, ctx, s, "proj_gh", "web-gh")
	if got, err := s.GetProject(ctx, proj.ID); err != nil || got.BuildMode != models.BuildModeServer {
		t.Fatalf("an existing project must keep building on the server: %+v %v", got, err)
	}
	if err := s.SetProjectBuildMode(ctx, proj.ID, "elsewhere"); err == nil {
		t.Fatal("unknown mode accepted")
	}
	if err := s.SetProjectBuildMode(ctx, proj.ID, models.BuildModeGitHub); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateProject(ctx, proj); err != nil { // a stale copy
		t.Fatal(err)
	}
	if list, err := s.ListProjects(ctx); err != nil || len(list) != 1 || list[0].BuildMode != models.BuildModeGitHub {
		t.Fatalf("list: %+v %v", list, err)
	}

	add := func(id string, started time.Time) {
		if err := s.CreateDeployment(ctx, &models.Deployment{
			ID: id, ProjectID: proj.ID, CommitSHA: "c", Status: models.StatusQueued,
			Phase: models.PhaseGitHubBuild, StartedAt: started,
		}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	add("claimed", now.Add(-2*time.Hour))
	add("ended", now.Add(-2*time.Hour))
	add("old", now.Add(-2*time.Hour))
	add("fresh", now)
	if ok, err := s.ClaimWaitingBuild(ctx, "claimed", "d1"); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if ok, _ := s.ClaimWaitingBuild(ctx, "claimed", "d2"); ok {
		t.Fatal("claimed twice")
	}
	if ok, err := s.EndWaitingBuild(ctx, "ended", models.StatusSuperseded, "newer"); err != nil || !ok {
		t.Fatalf("end: %v %v", ok, err)
	}
	if ok, _ := s.ClaimWaitingBuild(ctx, "ended", "d"); ok {
		t.Fatal("claimed an ended deployment")
	}
	gone, err := s.ExpireWaitingBuilds(ctx, now.Add(-time.Hour), "too late")
	if err != nil || len(gone) != 1 || gone[0].ID != "old" || gone[0].ProjectID != proj.ID {
		t.Fatalf("expire: %+v %v", gone, err)
	}
	for id, want := range map[string]models.DeploymentStatus{
		"claimed": models.StatusQueued, "ended": models.StatusSuperseded, "old": models.StatusFailed, "fresh": models.StatusQueued,
	} {
		if d, err := s.GetDeployment(ctx, id); err != nil || d.Status != want {
			t.Errorf("%s: %+v %v", id, d, err)
		}
	}
	if d, _ := s.GetDeployment(ctx, "claimed"); d.Phase != models.PhasePrepare || d.ArtifactDigest != "d1" {
		t.Errorf("claimed: %+v", d)
	}
}
